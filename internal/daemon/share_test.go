package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseFor(t *testing.T) {
	for in, want := range map[string]time.Duration{"24h": 24 * time.Hour, "30m": 30 * time.Minute, "3d": 72 * time.Hour, "7d": 168 * time.Hour, "5m": 5 * time.Minute} {
		if got, err := parseFor(in); err != nil || got != want {
			t.Errorf("%s : %v %v", in, got, err)
		}
	}
	for _, in := range []string{"1m", "8d", "200h", "demain", "-1h", ""} {
		if _, err := parseFor(in); err == nil {
			t.Errorf("%q accepté", in)
		}
	}
}

func TestReadVisits(t *testing.T) {
	f := filepath.Join(t.TempDir(), "visits.jsonl")
	lines := []string{
		`{"at":"2026-12-17T10:00:00Z","ip":"203.0.113.7","event":"refus","path":"/"}`,
		`{"at":"2026-12-17T10:00:01Z","ip":"203.0.113.7","event":"refus","path":"/__preview/login"}`,
		`{"at":"2026-12-17T10:00:02Z","ip":"203.0.113.7","event":"login","path":"/__preview/login"}`,
		`illisible`,
		`{"at":"2026-12-17T10:00:03Z","ip":"203.0.113.7","event":"page","path":"/a"}`,
		`{"at":"2026-12-17T10:00:04Z","ip":"198.51.100.1","event":"bloqué","path":"/__preview/login"}`,
		`{"at":"2026-12-17T10:00:05Z","ip":"203.0.113.7","event":"page","path":"/b"}`,
	}
	if err := os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, pages, refused := readVisits(f, 2)
	if pages != 2 || refused != 2 || len(v) != 2 || v[0].Path != "/b" || v[1].Path != "/a" {
		t.Fatalf("pages=%d refus=%d %+v %+v", pages, refused, v[0], v[1])
	}
	if v, p, r := readVisits(filepath.Join(t.TempDir(), "absent"), 5); v != nil || p != 0 || r != 0 {
		t.Fatal("journal absent")
	}
}
