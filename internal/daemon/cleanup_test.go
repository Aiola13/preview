package daemon

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v : %v : %s", args, err, out)
	}
}

// TestWorktreeVerdict : seul un worktree fusionné, propre et ancien peut partir.
func TestWorktreeVerdict(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	os.MkdirAll(repo, 0o755)
	run(t, repo, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("node_modules/\n"), 0o644)
	run(t, repo, "add", "-A")
	run(t, repo, "commit", "-qm", "init")
	wt := func(name string) string {
		p := filepath.Join(root, name)
		run(t, repo, "worktree", "add", "-q", "-b", name, p)
		return p
	}
	wt("fusionnee")
	ignored := wt("ignores")
	os.MkdirAll(filepath.Join(ignored, "node_modules"), 0o755)
	os.WriteFile(filepath.Join(ignored, "node_modules", "x.js"), []byte("x"), 0o644)
	dirty := wt("modifiee")
	os.WriteFile(filepath.Join(dirty, ".gitignore"), []byte("autre\n"), 0o644)
	untracked := wt("nonsuivi")
	os.WriteFile(filepath.Join(untracked, "nouveau.txt"), []byte("x"), 0o644)
	ahead := wt("enavance")
	os.WriteFile(filepath.Join(ahead, "a.txt"), []byte("x"), 0o644)
	run(t, ahead, "add", "-A")
	run(t, ahead, "commit", "-qm", "travail")
	locked := wt("verrou")
	run(t, repo, "worktree", "lock", locked)
	stashed := wt("stash")
	os.WriteFile(filepath.Join(stashed, ".gitignore"), []byte("s\n"), 0o644)
	run(t, stashed, "stash")
	detached := filepath.Join(root, "detache")
	run(t, repo, "worktree", "add", "-q", "--detach", detached)

	wts, err := listWorktrees(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour)
	want := map[string]string{ // nom -> "" si supprimable, sinon un bout de la raison
		"repo": "principal", "fusionnee": "", "ignores": "", "modifiee": "non commitées",
		"nonsuivi": "non commitées", "enavance": "pas fusionnée", "verrou": "verrouillé",
		"stash": "stash", "detache": "détaché",
	}
	for _, e := range wts {
		name := filepath.Base(e.path)
		_, keep := worktreeVerdict(ctx, repo, e, nil, time.Minute, later)
		exp, ok := want[name]
		if !ok {
			t.Fatalf("worktree inattendu %s", e.path)
		}
		if exp == "" && keep != "" {
			t.Errorf("%s gardé : %s", name, keep)
		}
		if exp != "" && !strings.Contains(keep, exp) {
			t.Errorf("%s : raison %q, attendu %q", name, keep, exp)
		}
		delete(want, name)
	}
	if len(want) > 0 {
		t.Errorf("worktrees non vus : %v", want)
	}
	// Délai : un worktree fusionné mais récent est gardé.
	for _, e := range wts {
		if filepath.Base(e.path) == "fusionnee" {
			if _, keep := worktreeVerdict(ctx, repo, e, nil, 7*day, time.Now()); !strings.Contains(keep, "délai") {
				t.Errorf("fusionnée récente : %q", keep)
			}
		}
	}
}
