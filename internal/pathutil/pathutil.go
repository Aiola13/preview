// Package pathutil vérifie qu'un chemin reste dans un dossier, liens symboliques compris.
package pathutil

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Within résout rel par rapport à root, liens symboliques compris, et refuse
// tout résultat hors de root. Le fichier doit exister.
func Within(root, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("%s : chemin absolu refusé", rel)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(filepath.Join(realRoot, rel))
	if err != nil {
		return "", fmt.Errorf("%s : %w", rel, err)
	}
	r, err := filepath.Rel(realRoot, real)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%s : sort du projet (%s)", rel, real)
	}
	return real, nil
}
