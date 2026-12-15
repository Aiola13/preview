package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"preview/internal/api"
	"preview/internal/store"
)

// L'interface ne sert que des captures rangées dans le dossier de leur vérification.
func TestCheckShot(t *testing.T) {
	root := t.TempDir()
	d := &Daemon{checksDir: root}
	p := &store.Preview{Label: "site-main"}
	id := "20261215-221001.000"
	dir := filepath.Join(root, p.Label, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(root, "secret.png")
	os.WriteFile(secret, []byte("x"), 0o600)
	os.WriteFile(filepath.Join(dir, "ordinateur.png"), []byte("png"), 0o600)
	os.Symlink(secret, filepath.Join(dir, "lien.png"))
	rep := api.CheckReport{Pages: []*api.CheckPage{
		{Path: "/", Viewport: "ordinateur", Screenshot: filepath.Join(dir, "ordinateur.png"),
			Errors: []*api.CheckMsg{{Kind: "console", Text: "boum"}}},
		{Path: "/", Viewport: "mobile", Screenshot: secret},
		{Path: "/", Viewport: "mobile", Screenshot: filepath.Join(dir, "lien.png")},
		{Path: "/", Viewport: "mobile", Screenshot: filepath.Join(dir, "..", id, "..", "..", "secret.png")},
	}}
	raw, _ := json.Marshal(rep)
	os.WriteFile(filepath.Join(dir, "report.json"), raw, 0o600)

	if f, err := d.checkShot(p, id, 0); err != nil || f != filepath.Join(dir, "ordinateur.png") {
		t.Fatalf("capture valide refusée : %q %v", f, err)
	}
	for page := 1; page <= 4; page++ {
		if f, err := d.checkShot(p, id, page); err == nil {
			t.Errorf("page %d : %q servi alors qu'il est hors du dossier ou absent", page, f)
		}
	}
	for _, bad := range []string{"../site-main/" + id, "..", "20261215-221001.000/..", ""} {
		if _, err := d.checkShot(p, bad, 0); err == nil {
			t.Errorf("identifiant %q accepté", bad)
		}
	}
	s := d.lastCheck(p)
	if s == nil || s.ID != id || s.Errors != 1 || len(s.Items) != 1 || len(s.Shots) != 4 {
		t.Fatalf("résumé inattendu : %+v", s)
	}
}
