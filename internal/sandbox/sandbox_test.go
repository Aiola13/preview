package sandbox

import (
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBlockedBy(t *testing.T) {
	for _, s := range []string{"10.77.0.1/32", "10.77.0.0/24", "169.254.42.42/32", "169.254.1.2/32", "192.168.1.0/24", "fd00::1/128"} {
		if _, ok := blockedBy(netip.MustParsePrefix(s)); !ok {
			t.Errorf("%s non bloqué", s)
		}
	}
	for _, s := range []string{"0.0.0.0/0", "1.1.1.1/32", "51.159.69.156/32", "62.210.0.1/32", "127.0.0.1/32", "::/0", "2001:bc8::/32", "8.0.0.0/7"} {
		if _, ok := blockedBy(netip.MustParsePrefix(s)); ok {
			t.Errorf("%s bloqué", s)
		}
	}
}

func TestDNSExceptions(t *testing.T) {
	got := dnsExceptions("search x\nnameserver 169.254.1.1\nnameserver\t51.159.69.156\nnameserver 2001:bc8:408:1::12\n")
	if len(got) != 1 || got[0].String() != "169.254.1.1" {
		t.Fatalf("%v", got)
	}
}

// TestPodman lance le vrai verrou dans un conteneur sans root, puis vérifie
// depuis l'intérieur ce qui reste joignable. Seulement avec PREVIEW_SANDBOX_TEST=1 :
// il faut Podman et l'image busybox.
func TestPodman(t *testing.T) {
	if os.Getenv("PREVIEW_SANDBOX_TEST") != "1" {
		t.Skip("PREVIEW_SANDBOX_TEST=1 pour tester dans Podman")
	}
	bin := filepath.Join(t.TempDir(), "preview")
	build := exec.Command("go", "build", "-o", bin, "preview/cmd/preview")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v : %s", err, out)
	}
	script := `
check() { if timeout 4 nc -z -w 3 $1 $2 2>/dev/null; then echo "JOIGNABLE $1:$2"; else echo "bloqué $1:$2"; fi; }
check 10.77.0.1 80; check 169.254.1.2 22; check 169.254.42.42 80; check 1.1.1.1 80
nslookup -timeout=3 example.com >/dev/null 2>&1 && echo "dns ok" || echo "dns ko"
ip route del unreachable 10.0.0.0/8 2>/dev/null && echo "ROUTE RETIRÉE" || echo "route gardée"
grep -E '^Cap(Eff|Bnd)' /proc/self/status`
	out, err := exec.Command("podman", "run", "--rm", "--cap-drop=all", "--cap-add=NET_ADMIN,SETPCAP", "--security-opt=no-new-privileges",
		"--volume", bin+":/.preview/preview:ro", "--entrypoint", "/.preview/preview",
		"docker.io/library/busybox:1.37", "sandbox", "--", "/bin/sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("%v : %s", err, out)
	}
	s := string(out)
	t.Log(s)
	for _, want := range []string{"bloqué 10.77.0.1:80", "bloqué 169.254.1.2:22", "bloqué 169.254.42.42:80",
		"JOIGNABLE 1.1.1.1:80", "dns ok", "route gardée", "CapEff:\t0000000000000000", "CapBnd:\t0000000000000000"} {
		if !strings.Contains(s, want) {
			t.Errorf("attendu %q", want)
		}
	}
}
