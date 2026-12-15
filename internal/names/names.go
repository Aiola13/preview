// Package names fabrique des labels DNS valides à partir des noms de projet et de branche.
package names

import (
	"crypto/sha1"
	"encoding/hex"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

const MaxLabel = 63

// Label nettoie s : minuscules, lettres sans accents, chiffres et tirets,
// sans tiret au début ni à la fin, 63 caractères au plus.
func Label(s string) string {
	s, _, _ = transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), s)
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return trim(b.String(), MaxLabel)
}

// Host renvoie le label <projet>-<branche>. Sans branche, le nom du projet seul.
func Host(project, branch string) string {
	p, br := Label(project), Label(branch)
	switch {
	case p == "" && br == "":
		return "preview"
	case br == "":
		return p
	case p == "":
		return br
	}
	return trim(p+"-"+br, MaxLabel)
}

// WithSuffix ajoute un suffixe court tiré de key, en tronquant le label
// pour rester sous 63 caractères. n est le nombre de caractères hexadécimaux.
func WithSuffix(label, key string, n int) string {
	sum := sha1.Sum([]byte(key))
	suf := hex.EncodeToString(sum[:])[:n]
	return trim(label, MaxLabel-len(suf)-1) + "-" + suf
}

func trim(s string, max int) string {
	if len(s) > max {
		s = s[:max]
	}
	return strings.Trim(s, "-")
}
