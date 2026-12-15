# preview

Transforme un worktree Git en quelque chose de testable : une URL pour un projet
web, un fichier à télécharger pour un projet compilé.

## Construire et installer

En tant que `dev` :

    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o ~/.local/bin/preview ./cmd/preview

Puis, en root, une fois (relançable) :

    deploy/install.sh daemon      # linger pour dev, service systemd preview

Après une recompilation : `sudo systemctl restart preview`. Les previews
continuent de tourner pendant le redémarrage du daemon.

## Utilisation

Depuis le dossier d'un projet qui contient un `preview.yml` :

    preview init            # crée un preview.yml à compléter
    preview up              # setup, run, attend health, affiche l'URL
    preview reload [--setup]
    preview status | logs [-f] | ls | down | gc

`--json` partout. Code de sortie non nul en cas d'échec, avec la fin du journal
sur stderr.

## Fonctionnement

- Le daemon (`preview daemon`, service `preview.service`, utilisateur `dev`)
  écoute sur `$XDG_RUNTIME_DIR/preview.sock` et garde son état dans
  `~/.local/state/preview/preview.db`.
- Chaque preview tourne dans une unité systemd utilisateur temporaire
  `preview-<id>.service`, avec `MemoryMax`. `setup` tourne dans
  `preview_setup-<id>.service`.
- Journal d'une preview : `~/.local/state/preview/logs/<id>.log`, le précédent
  en `.log.1`.
- Ports attribués entre 4100 et 4999, stables par worktree, comme l'identifiant.
