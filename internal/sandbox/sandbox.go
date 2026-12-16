// Package sandbox verrouille le réseau d'un conteneur de partage avant d'y
// lancer l'application, exposée à Internet.
//
// Un conteneur Podman sans root (réseau pasta) ne voit pas le 127.0.0.1 du
// VPS, mais il atteint ses autres adresses : 10.77.0.1 (proxy WireGuard, donc
// l'interface et toutes les previews), 169.254.1.2 (l'hôte), 169.254.42.42
// (métadonnées Scaleway). systemd n'applique pas IPAddressDeny aux unités
// utilisateur. Sans toucher au pare-feu du VPS, on fait le tri dans l'espace
// réseau du conteneur, qui lui appartient : les routes vers les adresses
// privées et locales deviennent « injoignables », sauf le relais DNS. Puis le
// process abandonne toutes ses capacités (il ne peut plus changer ces
// routes) et exécute la commande.
package sandbox

import (
	"net/netip"
)

// Blocked : préfixes rendus injoignables dans le conteneur. Le 127.0.0.0/8 du
// conteneur reste le sien : pasta ne le relie pas à celui du VPS.
var Blocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"), // dont 10.77.0.0/24, WireGuard
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("169.254.0.0/16"), // hôte (169.254.1.2), métadonnées (169.254.42.42)
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("fc00::/7"),
}

// blockedBy renvoie le préfixe bloqué qui contient p, s'il y en a un.
func blockedBy(p netip.Prefix) (netip.Prefix, bool) {
	for _, b := range Blocked {
		if b.Addr().Is4() == p.Addr().Is4() && b.Bits() <= p.Bits() && b.Contains(p.Addr()) {
			return b, true
		}
	}
	return netip.Prefix{}, false
}

// dnsExceptions : les serveurs DNS du conteneur situés dans un préfixe bloqué
// (le relais de pasta, 169.254.1.1), à garder joignables.
func dnsExceptions(resolvConf string) []netip.Addr {
	var out []netip.Addr
	for _, line := range splitLines(resolvConf) {
		f := fields(line)
		if len(f) >= 2 && f[0] == "nameserver" {
			if a, err := netip.ParseAddr(f[1]); err == nil && a.Is4() {
				if _, ok := blockedBy(netip.PrefixFrom(a, 32)); ok {
					out = append(out, a)
				}
			}
		}
	}
	return out
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out
}

func fields(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r == ' ' || r == '\t' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
