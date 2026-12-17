package tunnel

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"preview/internal/runner"
)

func TestCheckLocal(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:4500", "http://127.0.0.1:4500/"} {
		if err := checkLocal(ok); err != nil {
			t.Errorf("%s refusée : %v", ok, err)
		}
	}
	for _, bad := range []string{"http://10.77.0.1:80", "http://localhost:4000", "https://127.0.0.1:4500", "http://127.0.0.1",
		"http://127.0.0.1:4000/api", "http://u@127.0.0.1:4500", "unix:///run/user/1001/preview.sock", "http://0.0.0.0:4500"} {
		if checkLocal(bad) == nil {
			t.Errorf("%s acceptée", bad)
		}
	}
}

func TestParseQuick(t *testing.T) {
	f := filepath.Join(t.TempDir(), "log")
	os.WriteFile(f, []byte("INF Requesting new quick Tunnel on trycloudflare.com...\nINF |  https://tall-ocean-blue-river.trycloudflare.com  |\n"), 0o600)
	if u, ok := parseQuick(f); ok || u == "" {
		t.Fatalf("avant la connexion : %q %v", u, ok)
	}
	fh, _ := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0)
	fh.WriteString("INF Registered tunnel connection connIndex=0 location=cdg01 protocol=quic\n")
	fh.Close()
	if u, ok := parseQuick(f); !ok || u != "https://tall-ocean-blue-river.trycloudflare.com" {
		t.Fatalf("adresse lue : %q %v", u, ok)
	}
}

// fakeUnits simule systemd : chaque Start écrit un journal de cloudflared
// avec une nouvelle adresse.
type fakeUnits struct {
	starts, stops int
	log           func(n int) string
	running       bool
}

func (f *fakeUnits) Start(_ context.Context, s runner.Spec) error {
	f.starts++
	f.running = true
	return os.WriteFile(s.LogPath, []byte(f.log(f.starts)), 0o600)
}
func (f *fakeUnits) Stop(context.Context, string) { f.stops++; f.running = false }
func (f *fakeUnits) State(context.Context, string) (runner.State, error) {
	if f.running {
		return runner.State{Active: "active", Sub: "running"}, nil
	}
	return runner.State{Active: "inactive"}, nil
}

func quickLog(n int) string {
	return fmt.Sprintf("INF |  https://essai-%d.trycloudflare.com  |\nINF Registered tunnel connection\n", n)
}

// Un nom jamais publié : on ferme et on rouvre un tunnel, avec une nouvelle adresse.
func TestQuickRetry(t *testing.T) {
	u := &fakeUnits{log: quickLog}
	var retries []int
	q := &Quick{Units: u, Binary: "/bin/true", Dir: t.TempDir(), Wait: 50 * time.Millisecond, Poll: 10 * time.Millisecond,
		Probe:   func(_ context.Context, pub string) bool { return pub == "https://essai-2.trycloudflare.com" },
		OnRetry: func(_ string, n int, _ error) { retries = append(retries, n) }}
	pub, err := q.Open(context.Background(), "x", "http://127.0.0.1:4500", time.Now().Add(time.Hour))
	if err != nil || pub != "https://essai-2.trycloudflare.com" {
		t.Fatalf("%q %v", pub, err)
	}
	if u.starts != 2 || len(retries) != 1 {
		t.Fatalf("starts=%d retries=%v", u.starts, retries)
	}

	// Un succès isolé ne suffit pas : il en faut Confirm de suite.
	u = &fakeUnits{log: quickLog}
	n := 0
	q.Units, q.OnRetry, q.Wait = u, nil, time.Second
	q.Probe = func(context.Context, string) bool { n++; return n != 2 } // oui, non, oui, oui, oui
	if _, err := q.Open(context.Background(), "x", "http://127.0.0.1:4500", time.Now().Add(time.Hour)); err != nil || n != 5 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	q.Wait = 50 * time.Millisecond

	// Jamais joignable : trois essais, puis une erreur qui cite les adresses.
	u = &fakeUnits{log: quickLog}
	q.Units, q.Probe, q.OnRetry = u, func(context.Context, string) bool { return false }, nil
	_, err = q.Open(context.Background(), "x", "http://127.0.0.1:4500", time.Now().Add(time.Hour))
	if err == nil || u.starts != 3 || !strings.Contains(err.Error(), "essai-3.trycloudflare.com pas publiée") {
		t.Fatalf("starts=%d err=%v", u.starts, err)
	}
	if u.running {
		t.Fatal("tunnel laissé ouvert après l'échec")
	}
}

// TestQuickReal ouvre un vrai Quick Tunnel vers un petit serveur local, le
// joint par Internet, puis le ferme. Seulement avec PREVIEW_TUNNEL_TEST=1.
func TestQuickReal(t *testing.T) {
	if os.Getenv("PREVIEW_TUNNEL_TEST") != "1" {
		t.Skip("PREVIEW_TUNNEL_TEST=1 pour ouvrir un vrai tunnel")
	}
	bin, err := exec.LookPath("cloudflared")
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("bonjour du test")) }))
	q := &Quick{Units: runner.Runner{}, Binary: bin, Dir: t.TempDir()}
	ctx := context.Background()
	id := "test-" + time.Now().Format("150405.000")[:6] + strings.ReplaceAll(time.Now().Format(".000"), ".", "")
	start := time.Now()
	pub, err := q.Open(ctx, id, "http://"+l.Addr().String(), time.Now().Add(10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close(ctx, id)
	t.Logf("adresse : %s, joignable après %s", pub, time.Since(start).Round(time.Second))
	// Open ne rend le lien qu'une fois joignable : une seule requête suffit,
	// par un DNS public qui n'a jamais vu ce nom (comme un visiteur).
	res := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, "8.8.8.8:53")
	}}
	c := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{DialContext: (&net.Dialer{Resolver: res}).DialContext}}
	var body string
	for i := 0; i < 5 && !strings.Contains(body, "bonjour"); i++ {
		if i > 0 {
			time.Sleep(3 * time.Second)
		}
		r, err := c.Get(pub)
		if err != nil {
			t.Logf("essai %d : %v", i+1, err)
			continue
		}
		b := make([]byte, 100)
		n, _ := r.Body.Read(b)
		body = string(b[:n])
		r.Body.Close()
		t.Logf("essai %d : HTTP %d", i+1, r.StatusCode)
	}
	if !strings.Contains(body, "bonjour du test") {
		data, _ := os.ReadFile(q.LogPath(id))
		t.Logf("journal de cloudflared :\n%s", data)
		t.Fatalf("réponse par Internet : %q", body)
	}
	if err := q.Close(ctx, id); err != nil {
		t.Fatal(err)
	}
	if q.Alive(ctx, id) {
		t.Fatal("tunnel encore vivant après Close")
	}
}
