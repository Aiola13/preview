package names

import (
	"strings"
	"testing"
)

func TestHost(t *testing.T) {
	cases := []struct{ project, branch, want string }{
		{"monapp", "login", "monapp-login"},
		{"MonApp", "feature/Login_Page", "monapp-feature-login-page"},
		{"café", "été--2026", "cafe-ete-2026"},
		{"monapp", "", "monapp"},
		{"", "", "preview"},
		{"--x--", "///", "x"},
	}
	for _, c := range cases {
		if got := Host(c.project, c.branch); got != c.want {
			t.Errorf("Host(%q, %q) = %q, attendu %q", c.project, c.branch, got, c.want)
		}
	}
}

func TestMaxLength(t *testing.T) {
	long := strings.Repeat("abcdefghij", 10)
	for _, got := range []string{Host(long, long), WithSuffix(Host(long, long), "/x", 6), Host("a", strings.Repeat("-b", 40))} {
		if len(got) > MaxLabel || strings.HasPrefix(got, "-") || strings.HasSuffix(got, "-") {
			t.Errorf("label invalide : %q (%d)", got, len(got))
		}
	}
}

func TestWithSuffixStable(t *testing.T) {
	a, b := WithSuffix("monapp-main", "/home/dev/a", 4), WithSuffix("monapp-main", "/home/dev/a", 4)
	c := WithSuffix("monapp-main", "/home/dev/b", 4)
	if a != b || a == c || !strings.HasPrefix(a, "monapp-main-") || len(a) != len("monapp-main-")+4 {
		t.Errorf("suffixes : %q %q %q", a, b, c)
	}
}
