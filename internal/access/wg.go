package access

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strings"

	"golang.org/x/crypto/curve25519"
)

// newKeyPair crée une paire de clés WireGuard en mémoire. La clé privée
// n'est jamais écrite sur disque ni dans un journal : elle part dans le
// fichier client, rendu une seule fois.
func newKeyPair() (priv, pub string, err error) {
	var k [32]byte
	if _, err := rand.Read(k[:]); err != nil {
		return "", "", err
	}
	k[0] &= 248
	k[31] = (k[31] & 127) | 64
	p, err := curve25519.X25519(k[:], curve25519.Basepoint)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(k[:]), base64.StdEncoding.EncodeToString(p), nil
}

func newPSK() (string, error) {
	var k [32]byte
	if _, err := rand.Read(k[:]); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k[:]), nil
}

func publicOf(priv string) (string, error) {
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(priv))
	if err != nil || len(k) != 32 {
		return "", errors.New("clé privée du serveur illisible")
	}
	p, err := curve25519.X25519(k, curve25519.Basepoint)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(p), nil
}

func validKey(s string) bool {
	k, err := base64.StdEncoding.DecodeString(s)
	return err == nil && len(k) == 32
}

// wgConf est wg0.conf découpé : l'en-tête ([Interface], géré à la main ou
// par install.sh) et les blocs de pairs, entre « # BEGIN peer <nom> » et
// « # END peer <nom> ».
type wgConf struct {
	header string
	peers  []importedPeer
}

type importedPeer struct {
	name, pub, psk, ip string
}

func parseWGConf(text string) (*wgConf, error) {
	lines := strings.Split(text, "\n")
	c := &wgConf{}
	var head []string
	var cur *importedPeer
	inHeader := true
	for _, raw := range lines {
		l := strings.TrimSpace(raw)
		if name, ok := strings.CutPrefix(l, "# BEGIN peer "); ok {
			if cur != nil {
				return nil, fmt.Errorf("bloc %q non fermé", cur.name)
			}
			inHeader = false
			cur = &importedPeer{name: strings.TrimSpace(name)}
			continue
		}
		if name, ok := strings.CutPrefix(l, "# END peer "); ok {
			if cur == nil || strings.TrimSpace(name) != cur.name {
				return nil, fmt.Errorf("fin de bloc inattendue : %q", l)
			}
			if cur.pub == "" || cur.ip == "" {
				return nil, fmt.Errorf("pair %q incomplet", cur.name)
			}
			c.peers = append(c.peers, *cur)
			cur = nil
			continue
		}
		if cur != nil {
			k, v, ok := strings.Cut(l, "=")
			if !ok {
				continue
			}
			v = strings.TrimSpace(v)
			switch strings.TrimSpace(k) {
			case "PublicKey":
				cur.pub = v
			case "PresharedKey":
				cur.psk = v
			case "AllowedIPs":
				ip, _, err := net.ParseCIDR(v)
				if err != nil || ip.To4() == nil || strings.Contains(v, ",") || !strings.HasSuffix(v, "/32") {
					return nil, fmt.Errorf("pair %q : AllowedIPs inattendu", cur.name)
				}
				cur.ip = ip.String()
			}
			continue
		}
		if strings.EqualFold(l, "[Peer]") {
			// Un pair hors des blocs gérés serait perdu à la réécriture.
			return nil, errors.New("wg0.conf contient un [Peer] hors des blocs « # BEGIN peer » : à ranger à la main d'abord")
		}
		if inHeader {
			head = append(head, raw)
		} else if l != "" {
			return nil, fmt.Errorf("ligne inattendue entre les blocs de pairs : %q", l)
		}
	}
	if cur != nil {
		return nil, fmt.Errorf("bloc %q non fermé", cur.name)
	}
	c.header = strings.TrimRight(strings.Join(head, "\n"), "\n \t") + "\n"
	return c, nil
}

// serverPrivateKey lit la clé privée du serveur dans l'en-tête.
func (c *wgConf) serverPrivateKey() string {
	for _, l := range strings.Split(c.header, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if ok && strings.TrimSpace(k) == "PrivateKey" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// renderWGConf réécrit wg0.conf : l'en-tête inchangé, puis un bloc par pair
// actif. Un pair désactivé ou expiré n'y figure pas : il ne peut plus se
// connecter, même après un redémarrage.
func renderWGConf(header string, peers []*peerState) string {
	var b strings.Builder
	b.WriteString(header)
	for _, p := range peers {
		fmt.Fprintf(&b, "\n# BEGIN peer %s\n[Peer]\nPublicKey = %s\n", p.Name, p.PublicKey)
		if p.PresharedKey != "" {
			fmt.Fprintf(&b, "PresharedKey = %s\n", p.PresharedKey)
		}
		fmt.Fprintf(&b, "AllowedIPs = %s/32\n# END peer %s\n", p.IP, p.Name)
	}
	return b.String()
}

// clientConf est le fichier à importer dans le client WireGuard de
// l'appareil. AllowedIPs reste limité au VPS : le reste du trafic de
// l'appareil ne passe pas par le tunnel.
func clientConf(priv, ip, serverPub, psk, endpoint, serverIP string) string {
	return fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s/32\n\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nEndpoint = %s\nAllowedIPs = %s/32\nPersistentKeepalive = 25\n",
		priv, ip, serverPub, psk, endpoint, serverIP)
}
