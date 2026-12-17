package access

import (
	"fmt"
	"strings"
)

// Pare-feu de wg0, en nftables, dans une table à part : il ne touche que le
// trafic entrant par wg0. SSH par l'IP publique, WireGuard lui-même et
// localhost ne passent jamais par ces règles.
//
//   - un administrateur joint tout le VPS par wg0 ;
//   - un invité ne joint que 10.77.0.1:80/tcp, le proxy, qui ne lui ouvre
//     que ce qu'il a lancé ; SSH, l'interface et les autres ports lui sont fermés ;
//   - tout autre paquet entrant par wg0 est jeté.
//
// La source est l'IP intérieure du tunnel : WireGuard n'accepte d'un pair
// que les paquets dont la source est dans son AllowedIPs (une /32), elle ne
// peut donc pas être usurpée.
const (
	nftTable       = "preview_access"
	rollbackUnit   = "preview-access-rollback"
	rollbackDelay  = 180 // secondes
	firewallPolicy = "accept"
)

func renderNft(iface, serverIP string, guestPort int, admins, guests []string) string {
	set := func(name string, ips []string) string {
		s := fmt.Sprintf("\tset %s {\n\t\ttype ipv4_addr\n", name)
		if len(ips) > 0 {
			s += "\t\telements = { " + strings.Join(ips, ", ") + " }\n"
		}
		return s + "\t}\n"
	}
	var b strings.Builder
	// Une seule transaction : la table est remplacée d'un coup, sans instant
	// où wg0 serait ouvert ou fermé à tous.
	fmt.Fprintf(&b, "table inet %s\ndelete table inet %s\n", nftTable, nftTable)
	fmt.Fprintf(&b, "table inet %s {\n", nftTable)
	b.WriteString(set("admins", admins))
	b.WriteString(set("guests", guests))
	fmt.Fprintf(&b, "\tchain input {\n\t\ttype filter hook input priority filter - 10; policy %s;\n", firewallPolicy)
	fmt.Fprintf(&b, "\t\tiifname != %q accept\n", iface)
	b.WriteString("\t\tip saddr @admins accept\n")
	fmt.Fprintf(&b, "\t\tip saddr @guests ip daddr %s tcp dport %d accept\n", serverIP, guestPort)
	b.WriteString("\t\tcounter drop\n\t}\n}\n")
	return b.String()
}
