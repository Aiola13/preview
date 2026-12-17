// preview-access : service root qui gère les accès WireGuard (wg0, wg0.conf
// et le pare-feu de wg0). Le daemon preview, sans root, lui parle par
// /run/preview-access/sock ; chaque changement demandé par dev doit porter
// le mot de passe d'accès, vérifié ici.
//
//	preview-access serve [--group dev] [--endpoint nom:51820]
//	preview-access set-password            demande le mot de passe au terminal
//	preview-access list
//	preview-access add <nom> [--role admin|invite] [--expires jours]
//	                                       écrit le fichier client sur la sortie standard
//	preview-access rename <nom> <nouveau>
//	preview-access disable|enable|revoke <nom>
//	preview-access arm-firewall|confirm-firewall|firewall-off
//	preview-access rollback                lancé par le minuteur du retour arrière
//
// Les chemins se changent par options (--state-dir, --wg-conf, --password-file,
// --socket, --iface) : tests/access/lab.sh fait tourner un second service, dans
// un espace réseau isolé, sans toucher au vrai wg0.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"golang.org/x/term"

	"preview/internal/access"
)

const confirmedName = "firewall-confirmed"

// paths : où le service range son état. Les valeurs par défaut sont celles du VPS.
type paths struct {
	stateDir, passwordFile, wgConf, iface, socket, unit, wrap string
	delay                                                     time.Duration
}

func pathFlags(fs *flag.FlagSet) *paths {
	p := &paths{}
	fs.StringVar(&p.stateDir, "state-dir", "/var/lib/preview-access", "état (root, 0700)")
	fs.StringVar(&p.passwordFile, "password-file", "/etc/preview/access-password", "hash bcrypt du mot de passe d'accès")
	fs.StringVar(&p.wgConf, "wg-conf", "/etc/wireguard/wg0.conf", "configuration de l'interface")
	fs.StringVar(&p.iface, "iface", "wg0", "interface WireGuard")
	fs.StringVar(&p.socket, "socket", access.SocketPath, "socket du service")
	fs.StringVar(&p.unit, "rollback-unit", "preview-access-rollback", "unité systemd du retour arrière")
	fs.StringVar(&p.wrap, "rollback-wrap", "", "préfixe de la commande de retour arrière (labo : ip netns exec …)")
	fs.DurationVar(&p.delay, "rollback-delay", 3*time.Minute, "délai du retour arrière sans confirmation")
	return p
}

func (p *paths) state() string     { return p.stateDir + "/state.json" }
func (p *paths) confirmed() string { return p.stateDir + "/" + confirmedName }

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		usage()
	}
	if os.Geteuid() != 0 {
		die("à lancer en root")
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	p := pathFlags(fs)
	var err error
	switch cmd {
	case "serve":
		err = serve(fs, p, args)
	case "rollback":
		_ = fs.Parse(args)
		err = access.Rollback(context.Background(), access.ExecRunner, p.iface, p.state(), p.confirmed())
	case "set-password":
		stdin := fs.Bool("stdin", false, "lire le mot de passe sur l'entrée standard (scripts de test)")
		_ = fs.Parse(args)
		err = setPassword(p.passwordFile, *stdin)
	default:
		err = client(cmd, fs, p, args)
	}
	if err != nil {
		die(err.Error())
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage : preview-access serve|set-password|list|add|rename|disable|enable|revoke|arm-firewall|confirm-firewall|firewall-off|rollback")
	os.Exit(2)
}

func die(msg string) {
	fmt.Fprintln(os.Stderr, "preview-access : "+msg)
	os.Exit(1)
}

func serve(fs *flag.FlagSet, p *paths, args []string) error {
	group := fs.String("group", "dev", "groupe admis sur le socket (l'utilisateur du daemon)")
	endpoint := fs.String("endpoint", "", "nom:port du VPS dans les fichiers clients")
	serverIP := fs.String("server-ip", "10.77.0.1", "IP du VPS sur wg0")
	port := fs.Int("guest-port", 80, "seul port TCP ouvert aux invités")
	_ = fs.Parse(args)
	if *endpoint == "" {
		return errors.New("--endpoint manquant")
	}
	u, err := user.Lookup(*group)
	if err != nil {
		return err
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.stateDir, 0o700); err != nil {
		return err
	}
	// Le retour arrière relance ce binaire avec les mêmes chemins.
	rb := []string{self, "rollback", "--state-dir", p.stateDir, "--iface", p.iface}
	if p.wrap != "" {
		rb = append(strings.Fields(p.wrap), rb...)
	}
	s := &access.Server{
		StatePath: p.state(), PasswordPath: p.passwordFile, ConfirmedPath: p.confirmed(),
		WGConf: p.wgConf, Iface: p.iface, ServerIP: *serverIP, Endpoint: *endpoint, GuestPort: *port,
		RollbackCmd: rb, RollbackUnit: p.unit, RollbackDelay: p.delay, DevUID: uid, Run: access.ExecRunner,
	}
	if err := s.Load(); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := s.Start(ctx); err != nil {
		log.Printf("application de l'état : %v", err)
	}

	// Socket : dossier root:dev 0750, socket 0660. Le noyau dit qui appelle
	// (SO_PEERCRED) : seuls root et dev sont servis.
	dir := p.socket[:strings.LastIndex(p.socket, "/")]
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	if err := os.Chown(dir, 0, gid); err != nil {
		return err
	}
	_ = os.Chmod(dir, 0o750)
	_ = os.Remove(p.socket)
	old := syscall.Umask(0o117)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: p.socket, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return err
	}
	if err := os.Chown(p.socket, 0, gid); err != nil {
		return err
	}
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.Tick(ctx)
			}
		}
	}()
	log.Printf("prêt : %s (root et %s)", p.socket, *group)
	return s.Serve(ctx, l)
}

func setPassword(path string, stdin bool) error {
	if stdin {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return err
		}
		return access.SetPassword(path, strings.TrimRight(line, "\r\n"))
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("à lancer dans un terminal : le mot de passe ne passe jamais par un argument")
	}
	fmt.Fprint(os.Stderr, "Mot de passe d'accès (8 caractères au moins) : ")
	a, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return err
	}
	fmt.Fprint(os.Stderr, "Encore une fois : ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return err
	}
	if string(a) != string(b) {
		return errors.New("les deux saisies diffèrent")
	}
	if err := access.SetPassword(path, string(a)); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "mot de passe d'accès enregistré ("+path+", root seul)")
	return nil
}

var socket = access.SocketPath

func call(req access.Request) (*access.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	return access.Call(ctx, socket, req)
}

func idOf(name string) (string, error) {
	r, err := call(access.Request{Action: "list"})
	if err != nil {
		return "", err
	}
	for _, p := range r.Peers {
		if p.Name == name {
			return p.ID, nil
		}
	}
	return "", fmt.Errorf("accès inconnu : %s", name)
}

// parseAfter lit les options placées après les arguments positionnels.
func parseAfter(fs *flag.FlagSet, args []string, n int) ([]string, error) {
	var pos []string
	for len(args) > 0 && len(pos) < n && !strings.HasPrefix(args[0], "-") {
		pos, args = append(pos, args[0]), args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return append(pos, fs.Args()...), nil
}

func client(cmd string, fs *flag.FlagSet, p *paths, args []string) error {
	role := fs.String("role", access.RoleAdmin, "admin ou invite")
	days := fs.Int("expires", 0, "expiration en jours (0 : jamais)")
	args, err := parseAfter(fs, args, 2)
	if err != nil {
		return err
	}
	socket = p.socket
	switch cmd {
	case "list":
		r, err := call(access.Request{Action: "list"})
		if err != nil {
			return err
		}
		printList(r)
		return nil
	case "add":
		if len(args) != 1 {
			return errors.New("usage : add <nom> [--role admin|invite] [--expires jours]")
		}
		name := args[0]
		r, err := call(access.Request{Action: "create", Name: name, Role: *role, ExpiresDays: *days})
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "accès %s créé : %s, %s\n", r.Peer.Name, r.Peer.Role, r.Peer.IP)
		fmt.Print(r.Conf)
		return nil
	case "rename":
		if len(args) != 2 {
			return errors.New("usage : rename <nom> <nouveau>")
		}
		id, err := idOf(args[0])
		if err != nil {
			return err
		}
		_, err = call(access.Request{Action: "rename", ID: id, Name: args[1]})
		return err
	case "disable", "enable", "revoke":
		if len(args) != 1 {
			return fmt.Errorf("usage : %s <nom>", cmd)
		}
		id, err := idOf(args[0])
		if err != nil {
			return err
		}
		_, err = call(access.Request{Action: cmd, ID: id})
		return err
	case "arm-firewall", "confirm-firewall", "firewall-off":
		r, err := call(access.Request{Action: cmd})
		if err != nil {
			return err
		}
		printFirewall(r.Firewall)
		return nil
	}
	usage()
	return nil
}

func printFirewall(f *access.Firewall) {
	if f == nil {
		return
	}
	msg := "pare-feu de wg0 : " + f.State
	if f.RollbackAt != nil {
		msg += ", retour arrière à " + f.RollbackAt.Local().Format("15:04:05") + " sans confirmation"
	}
	fmt.Println(msg)
}

func printList(r *access.Response) {
	printFirewall(r.Firewall)
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NOM\tRÔLE\tIP\tÉTAT\tDERNIÈRE CONNEXION\tEXPIRATION")
	for _, p := range r.Peers {
		hs, exp := "jamais", "jamais"
		if p.LastHandshake != nil {
			hs = "il y a " + time.Since(*p.LastHandshake).Round(time.Second).String()
		}
		if p.Expires != nil {
			exp = p.Expires.Local().Format("02/01 15:04")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Name, p.Role, p.IP, p.Status, hs, exp)
	}
	w.Flush()
}
