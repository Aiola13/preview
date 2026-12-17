package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestStore(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	p := &Preview{Path: "/w/a", Project: "app", Branch: "main", Label: "app-main", Port: 4100, Type: "web", Desired: "running", State: "running"}
	if err := s.Save(p); err != nil {
		t.Fatal(err)
	}
	// Le label et le port ne changent pas lors d'une mise à jour.
	p2 := *p
	p2.Label, p2.Port, p2.Branch = "autre", 4200, "login"
	if err := s.Save(&p2); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get("/w/a")
	if err != nil || got.Label != "app-main" || got.Port != 4100 || got.Branch != "login" {
		t.Fatalf("Get : %+v %v", got, err)
	}
	if taken, _ := s.LabelTaken("app-main", "/w/b"); !taken {
		t.Error("label app-main devrait être pris")
	}
	if taken, _ := s.LabelTaken("app-main", "/w/a"); taken {
		t.Error("son propre label ne compte pas")
	}
	// Deux worktrees ne peuvent pas partager un port.
	if err := s.Save(&Preview{Path: "/w/b", Project: "app", Branch: "b", Label: "app-b", Port: 4100, Type: "web"}); err == nil {
		t.Error("port en double accepté")
	}
	// Plusieurs artifacts sans port.
	for _, path := range []string{"/w/c", "/w/d"} {
		if err := s.Save(&Preview{Path: path, Project: "cli", Branch: path, Label: "cli" + filepath.Base(path), Type: "artifact"}); err != nil {
			t.Fatal(err)
		}
	}
	used, _ := s.PortsUsed()
	if len(used) != 1 || !used[4100] {
		t.Errorf("ports : %v", used)
	}
	if err := s.Delete("/w/a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get("/w/a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("après Delete : %v", err)
	}
	list, _ := s.List()
	if len(list) != 2 {
		t.Errorf("List : %d lignes", len(list))
	}
}

func TestBuilds(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	base := time.Now()
	for i, st := range []string{"ok", "failed", "ok"} {
		b := &Build{ID: fmt.Sprintf("b%d", i), Path: "/w/a", Label: "a", Commit: "abc", Status: st, StartedAt: base.Add(time.Duration(i) * time.Second),
			Files: []BuildFile{{Name: "app", Size: 3, SHA256: "x"}}, Size: 3}
		if err := s.AddBuild(b); err != nil {
			t.Fatal(err)
		}
	}
	bs, err := s.Builds("/w/a")
	if err != nil || len(bs) != 3 || bs[0].ID != "b2" || bs[0].Files[0].Name != "app" {
		t.Fatalf("Builds : %v %+v", err, bs)
	}
	_ = s.DeleteBuild("b2")
	_ = s.DeleteBuilds("/w/a")
	if bs, _ := s.Builds("/w/a"); len(bs) != 0 {
		t.Errorf("reste %d builds", len(bs))
	}
}

func TestShares(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	sh := &Share{Label: "app-main", Path: "/w", State: "preparing", AppPort: 4600, GwPort: 4601, Until: until}
	if err := st.SaveShare(sh); err != nil {
		t.Fatal(err)
	}
	sh.State, sh.URL, sh.Dirty = "open", "https://a.trycloudflare.com", true
	if err := st.SaveShare(sh); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetShare("app-main")
	if err != nil || got.State != "open" || !got.Dirty || !got.Until.Equal(until) || got.GwPort != 4601 {
		t.Fatalf("%+v %v", got, err)
	}
	used, _ := st.PortsUsed()
	if !used[4600] || !used[4601] {
		t.Fatalf("ports du partage libres : %v", used)
	}
	if err := st.DeleteShare("app-main"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetShare("app-main"); err != ErrNotFound {
		t.Fatal(err)
	}
}
