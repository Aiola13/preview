package sandbox

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Exec verrouille le réseau, abandonne toutes les capacités, puis remplace le
// process par argv. Ne revient qu'en cas d'erreur : rien n'est lancé.
func Exec(argv []string) error {
	if len(argv) == 0 {
		return errors.New("sandbox : aucune commande")
	}
	// Capacités et exec sont propres à un thread : tout se fait sur celui-ci.
	runtime.LockOSThread()
	resolv, _ := os.ReadFile("/etc/resolv.conf")
	if err := lockRoutes(dnsExceptions(string(resolv))); err != nil {
		return fmt.Errorf("sandbox : routes : %w", err)
	}
	if err := dropCaps(); err != nil {
		return fmt.Errorf("sandbox : capacités : %w", err)
	}
	path := argv[0]
	if !strings.Contains(path, "/") {
		for _, dir := range strings.Split(os.Getenv("PATH"), ":") {
			if f := dir + "/" + path; isExec(f) {
				path = f
				break
			}
		}
	}
	return syscall.Exec(path, argv, os.Environ())
}

func isExec(f string) bool {
	st, err := os.Stat(f)
	return err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0
}

type route struct {
	family  int
	dst     netip.Prefix
	table   int
	typ     int
	gateway []byte
	oif     uint32
}

// lockRoutes supprime les routes qui mènent dans un préfixe bloqué, ajoute
// une route injoignable par préfixe, puis rouvre les serveurs DNS exceptés
// par la passerelle par défaut.
func lockRoutes(dns []netip.Addr) error {
	routes, err := dumpRoutes()
	if err != nil {
		return err
	}
	var def4 *route
	for i, r := range routes {
		if r.table != unix.RT_TABLE_MAIN {
			continue
		}
		if r.dst.Bits() == 0 {
			if r.family == unix.AF_INET && def4 == nil {
				def4 = &routes[i]
			}
			continue
		}
		if _, ok := blockedBy(r.dst); ok {
			if err := sendRoute(unix.RTM_DELROUTE, 0, r.family, r.dst, r.typ, nil, 0); err != nil {
				return fmt.Errorf("suppression de %s : %w", r.dst, err)
			}
		}
	}
	for _, b := range Blocked {
		fam := unix.AF_INET6
		if b.Addr().Is4() {
			fam = unix.AF_INET
		}
		if err := sendRoute(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, fam, b, unix.RTN_UNREACHABLE, nil, 0); err != nil {
			return fmt.Errorf("blocage de %s : %w", b, err)
		}
	}
	for _, a := range dns {
		if def4 == nil {
			return errors.New("pas de route par défaut pour le DNS")
		}
		if err := sendRoute(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, unix.AF_INET, netip.PrefixFrom(a, 32),
			unix.RTN_UNICAST, def4.gateway, def4.oif); err != nil {
			return fmt.Errorf("DNS %s : %w", a, err)
		}
	}
	return nil
}

func dumpRoutes() ([]route, error) {
	var out []route
	for _, fam := range []int{unix.AF_INET, unix.AF_INET6} {
		data, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, fam)
		if err != nil {
			return nil, err
		}
		msgs, err := syscall.ParseNetlinkMessage(data)
		if err != nil {
			return nil, err
		}
		for _, m := range msgs {
			if m.Header.Type != syscall.RTM_NEWROUTE || len(m.Data) < unix.SizeofRtMsg {
				continue
			}
			rt := m.Data[:unix.SizeofRtMsg]
			r := route{family: int(rt[0]), table: int(rt[4]), typ: int(rt[7])}
			bits := int(rt[1])
			attrs, err := syscall.ParseNetlinkRouteAttr(&m)
			if err != nil {
				return nil, err
			}
			var dst []byte
			for _, a := range attrs {
				switch a.Attr.Type {
				case unix.RTA_DST:
					dst = a.Value
				case unix.RTA_GATEWAY:
					r.gateway = a.Value
				case unix.RTA_OIF:
					if len(a.Value) >= 4 {
						r.oif = binary.NativeEndian.Uint32(a.Value)
					}
				case unix.RTA_TABLE:
					if len(a.Value) >= 4 {
						r.table = int(binary.NativeEndian.Uint32(a.Value))
					}
				}
			}
			addr := netip.IPv4Unspecified()
			if fam == unix.AF_INET6 {
				addr = netip.IPv6Unspecified()
			}
			if dst != nil {
				if a, ok := netip.AddrFromSlice(dst); ok {
					addr = a
				}
			}
			r.dst = netip.PrefixFrom(addr, bits)
			out = append(out, r)
		}
	}
	return out, nil
}

func attr(typ uint16, val []byte) []byte {
	l := unix.SizeofRtAttr + len(val)
	b := make([]byte, (l+3)&^3)
	binary.NativeEndian.PutUint16(b[0:], uint16(l))
	binary.NativeEndian.PutUint16(b[2:], typ)
	copy(b[4:], val)
	return b
}

// sendRoute envoie un RTM_NEWROUTE ou RTM_DELROUTE dans la table principale
// et attend l'accusé de réception du noyau.
func sendRoute(msgType uint16, flags int, family int, dst netip.Prefix, typ int, gw []byte, oif uint32) error {
	rt := make([]byte, unix.SizeofRtMsg)
	rt[0] = byte(family)
	rt[1] = byte(dst.Bits())
	rt[4] = unix.RT_TABLE_MAIN
	rt[5] = unix.RTPROT_STATIC
	rt[6] = unix.RT_SCOPE_UNIVERSE
	rt[7] = byte(typ)
	body := append(rt, attr(unix.RTA_DST, dst.Addr().AsSlice())...)
	if gw != nil {
		body = append(body, attr(unix.RTA_GATEWAY, gw)...)
	}
	if oif != 0 {
		v := make([]byte, 4)
		binary.NativeEndian.PutUint32(v, oif)
		body = append(body, attr(unix.RTA_OIF, v)...)
	}
	msg := make([]byte, unix.NLMSG_HDRLEN, unix.NLMSG_HDRLEN+len(body))
	binary.NativeEndian.PutUint32(msg[0:], uint32(unix.NLMSG_HDRLEN+len(body)))
	binary.NativeEndian.PutUint16(msg[4:], msgType)
	binary.NativeEndian.PutUint16(msg[6:], uint16(unix.NLM_F_REQUEST|unix.NLM_F_ACK|flags))
	binary.NativeEndian.PutUint32(msg[8:], 1)
	msg = append(msg, body...)

	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	n, _, err := unix.Recvfrom(fd, buf, 0)
	if err != nil {
		return err
	}
	msgs, err := syscall.ParseNetlinkMessage(buf[:n])
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if m.Header.Type == unix.NLMSG_ERROR && len(m.Data) >= 4 {
			if code := int32(binary.NativeEndian.Uint32(m.Data[:4])); code != 0 {
				return syscall.Errno(-code)
			}
			return nil
		}
	}
	return errors.New("pas d'accusé de réception du noyau")
}

// dropCaps vide toutes les capacités du thread (effectives, permises,
// héritables, ambiantes et limite) et interdit d'en regagner par exec.
func dropCaps() error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	_ = unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0)
	for c := 0; c <= 63; c++ {
		if err := unix.Prctl(unix.PR_CAPBSET_DROP, uintptr(c), 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
			return fmt.Errorf("limite %d : %w", c, err)
		}
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capset(&hdr, &data[0]); err != nil {
		return err
	}
	// Vérifie au lieu de supposer.
	st, err := os.ReadFile("/proc/thread-self/status")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(st), "\n") {
		for _, k := range []string{"CapEff:", "CapPrm:", "CapBnd:", "CapAmb:"} {
			if strings.HasPrefix(line, k) && strings.Trim(strings.TrimSpace(line[len(k):]), "0") != "" {
				return fmt.Errorf("%s encore %s", k, strings.TrimSpace(line[len(k):]))
			}
		}
	}
	return nil
}
