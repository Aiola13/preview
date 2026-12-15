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

## Projets artifact

- Paquets : `deploy/install.sh podman` (Podman sans root, aucun groupe ajouté à `dev`).
- `preview up` et `preview reload` compilent dans `podman run --cgroups=split`,
  au sein de l'unité `preview_build-<id>.service` : `memory` et `timeout`
  s'appliquent au conteneur, et l'arrêt de l'unité le tue.
- Le worktree est monté à son propre chemin, le `.git` partagé d'un git worktree
  en lecture seule. Caches par projet dans `~/.cache/preview/<projet>/`.
- `image` doit être un nom complet (`docker.io/library/rust:1`).
- Chaque `output` doit rester dans le worktree, liens symboliques compris, et
  être un fichier ordinaire. Les fichiers sont copiés dans
  `~/.local/state/preview/builds/<id>/<build>/`. On garde les 5 derniers builds
  réussis et le dernier échec.
- Le VPS est arm64 : pour un autre système, compile en croisé dans `build`
  (par exemple `GOOS=linux GOARCH=amd64`).
