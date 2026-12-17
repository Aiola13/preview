package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"preview/internal/runner"
)

// TestProcess lance `preview gateway` dans une unité systemd, comme le
// daemon, et vérifie l'écoute, le refus, l'expiration puis l'arrêt par
// systemd. Seulement avec PREVIEW_GATEWAY_TEST=1.
func TestProcess(t *testing.T) {
	if os.Getenv("PREVIEW_GATEWAY_TEST") != "1" {
		t.Skip("PREVIEW_GATEWAY_TEST=1 pour lancer la vraie passerelle")
	}
	ctx := context.Background()
	dir := t.TempDir()
	bin := filepath.Join(dir, "preview")
	build := exec.Command("go", "build", "-o", bin, "preview/cmd/preview")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v : %s", err, out)
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "appli") }))
	defer app.Close()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	listen := l.Addr().String()
	l.Close()
	hash, _ := Hash("k7m4-x9qp-2hrt")
	until := time.Now().Add(20 * time.Second)
	cfg := Config{Listen: listen, Target: app.URL, PasswordHash: hash, Secret: Secret(), Until: until, Visits: filepath.Join(dir, "visits.jsonl")}
	data, _ := json.Marshal(cfg)
	conf := filepath.Join(dir, "gateway.json")
	if err := os.WriteFile(conf, data, 0o600); err != nil {
		t.Fatal(err)
	}
	unit := "preview_gateway-test.service"
	r := runner.Runner{}
	defer r.Stop(ctx, unit)
	// systemd coupe la passerelle un peu après l'expiration, même sans daemon.
	if err := r.Start(ctx, runner.Spec{Unit: unit, Desc: "test passerelle", Dir: dir, Argv: []string{bin, "gateway", "--config", conf},
		Memory: "128M", CPU: 0.5, LogPath: filepath.Join(dir, "gateway.log"), Timeout: time.Until(until) + 10*time.Second}); err != nil {
		t.Fatal(err)
	}
	base := "http://" + listen
	var resp *http.Response
	for i := 0; i < 50; i++ {
		if resp, _ = http.Get(base + "/__preview/health"); resp != nil {
			resp.Body.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if resp == nil || resp.StatusCode != 204 {
		log, _ := os.ReadFile(filepath.Join(dir, "gateway.log"))
		t.Fatalf("passerelle muette : %v\n%s", resp, log)
	}
	// N'écoute que sur 127.0.0.1.
	out, _ := exec.Command("ss", "-Hltn", "sport = :"+strings.Split(listen, ":")[1]).Output()
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f := strings.Fields(line); len(f) < 4 || f[3] != listen {
			t.Errorf("écoute : %s", line)
		}
	}
	if r, _ := http.Get(base + "/"); r.StatusCode != 401 {
		t.Errorf("sans mot de passe : %d", r.StatusCode)
	}
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	lr, err := cl.PostForm(base+"/__preview/login", url.Values{"password": {"k7m4-x9qp-2hrt"}})
	if err != nil || lr.StatusCode != 303 {
		t.Fatalf("connexion : %v %v", lr, err)
	}
	ck := ""
	for _, c := range lr.Cookies() {
		ck = c.Name + "=" + c.Value
	}
	req, _ := http.NewRequest("GET", base+"/", nil)
	req.Header.Set("Cookie", ck)
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != 200 {
		t.Fatalf("avec le mot de passe : %v %v", r, err)
	}
	time.Sleep(time.Until(until) + time.Second)
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != 410 {
		t.Fatalf("après expiration : %v %v", r, err)
	}
	time.Sleep(11 * time.Second)
	if st, _ := r.State(ctx, unit); st.Running() {
		t.Fatalf("toujours lancée après RuntimeMaxSec : %s", st.Describe())
	}
	if _, err := http.Get(base + "/"); err == nil {
		t.Fatal("répond encore après l'arrêt")
	}
}
