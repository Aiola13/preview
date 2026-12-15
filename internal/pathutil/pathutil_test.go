package pathutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWithin(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(root, "target/release"), 0o755))
	must(os.WriteFile(filepath.Join(root, "target/release/app"), []byte("x"), 0o644))
	must(os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o644))
	must(os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "lien")))
	must(os.Symlink(outside, filepath.Join(root, "dossier")))
	must(os.Symlink("target/release/app", filepath.Join(root, "interne")))

	ok := []string{"target/release/app", "interne", "./target/../target/release/app"}
	for _, p := range ok {
		if _, err := Within(root, p); err != nil {
			t.Errorf("%s refusé : %v", p, err)
		}
	}
	bad := []string{"lien", "dossier/secret", "../" + filepath.Base(outside) + "/secret", "/etc/passwd", "absent"}
	for _, p := range bad {
		if got, err := Within(root, p); err == nil {
			t.Errorf("%s accepté : %s", p, got)
		}
	}
}
