# preview

Transforme un worktree Git en quelque chose de testable : une URL pour un projet
web, un fichier à télécharger pour un projet compilé.

## Installer

En root, depuis le dépôt (qui doit appartenir à `dev`) :

    deploy/install.sh all            # WireGuard, Podman, Go, build, config, service, check
    deploy/install.sh wg-add pc      # un fichier .conf par appareil
    deploy/install.sh check          # vérifie tout, sans rien modifier

Chaque commande est relançable sans casse : les clés WireGuard, la config et
les previews en cours ne bougent pas, et le service n'est relancé que si le
binaire ou l'unité ont changé. `deploy/install.sh` sans argument liste les
commandes. `harden` coupe LLMNR et mDNS (non lancé par défaut).

Puis, en tant que `dev`, le mot de passe de l'interface : `preview password`.

Après une modification du code : `deploy/install.sh build`.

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

## Publication (mode wireguard)

Configuration du daemon : `~/.config/preview/config.yml`.

    mode: wireguard               # local, wireguard (domain : plus tard)
    listen_ip: 10.77.0.1          # jamais 0.0.0.0
    http_port: 80
    base_domain: 10-77-0-1.nip.io
    addressing: host              # port si le réseau refuse nip.io
    allow_net: 10.77.0.0/24

- Le daemon contient un reverse proxy (WebSocket compris) sur
  `10.77.0.1:80` : `http://<id>.10-77-0-1.nip.io`. Il refuse les connexions
  hors de `allow_net`. Avec `addressing: port`, chaque preview est publiée sur
  `http://10.77.0.1:<port>`.
- Le service a `CAP_NET_BIND_SERVICE` et démarre après `wg-quick@wg0`.
- Après un changement de mode : `sudo systemctl restart preview`, puis
  `preview reload` dans chaque projet pour mettre à jour `PREVIEW_URL`.
- Le nom d'hôte d'origine est transmis : les serveurs de dev doivent
  l'autoriser. Pour Vite :

      export default { server: { allowedHosts: [process.env.PREVIEW_HOST].filter(Boolean) } }

- Les adresses sont en `http://` : le navigateur désactive les fonctions
  réservées au HTTPS. Pour les tester : `ssh -N -L 4101:localhost:4101 vps`,
  puis `http://localhost:4101`.

## Interface web

- Adresse : `http://dev.10-77-0-1.nip.io` (servie sur `127.0.0.1:4000`,
  `ui_port` dans la config du daemon, publiée par le proxy).
- Mot de passe : `preview password` (empreinte bcrypt dans
  `~/.config/preview/ui-password`, relue à chaque connexion).
- Jeton de session gardé en mémoire par la page et envoyé dans
  `Authorization` : aucun cookie. Recharger la page demande de se reconnecter.
- Host et Origin vérifiés strictement, port compris. Toute requête autre que
  GET doit porter l'Origin de l'interface.
- Actions possibles : relancer, arrêter (port et adresse restent réservés),
  télécharger un fichier de build par un lien à usage unique valable 60 s.

## Nettoyage et inactivité

Le daemon vérifie chaque minute :
- les previews dont le worktree a disparu : supprimées, port, adresse,
  process, journaux et builds libérés ;
- les previews web sans requête ni relance depuis `idle_stop` : arrêtées. Elles
  gardent leur port et leur adresse ; `preview up` ou le bouton Démarrer de
  l'interface les relancent.

Une fois par jour, il retire les images Podman sans étiquette.

## Agents

Voir [integrations/](integrations/README.md) : commande `/preview` pour Claude
Code, bloc `AGENTS.md`, T3 Code et hook de fin de tour facultatif.

## Limites CPU et mémoire

Chaque preview a ses limites, dans `preview.yml` : `memory` (1G par défaut)
et `cpu` en cœurs (2 pour un projet web, 4 pour un build ; `0.5` accepté).
Toutes les previews, builds compris, partagent en plus la tranche systemd
`preview.slice`, écrite par le daemon à son démarrage dans
`~/.config/systemd/user/`. Ses limites viennent de la config du daemon :

    cpu_total: 6          # cœurs, par défaut le nombre de cœurs moins 2
    memory_total: 24G
    tasks_total: 8192

SSH, WireGuard, le daemon et les agents restent hors de cette tranche.
`preview status`, `preview ls` et l'interface affichent l'usage CPU
(100 % = un cœur). Une preview lancée avant ce changement entre dans la
tranche à son prochain `preview reload`.

## Nettoyage des builds, images et worktrees

    preview clean                 # simulation : ce qui serait supprimé, et ce qui est gardé et pourquoi
    preview clean --grace 0       # idem, sans le délai de 7 jours sur les worktrees
    preview clean --apply         # supprime vraiment

Le daemon le fait aussi chaque jour (10 minutes après son démarrage, puis
toutes les 24 h), selon sa config :

    cleanup: report               # report : simulation dans le journal ; on : supprime ; off : rien
    cleanup_builds_days: 14
    cleanup_images_days: 30
    cleanup_worktrees_days: 7

Un worktree n'est retiré que si sa branche est fusionnée dans la branche par
défaut et s'il n'a aucune modification, aucun fichier non suivi, aucun stash
et aucun verrou (`git worktree lock` pour en protéger un). La suppression
passe par `git worktree remove` sans `--force` ; la branche reste. Les images
Podman citées par aucun `preview.yml` connu partent aussi, y compris celles
téléchargées à la main par `dev`.

## Vérifier une page : `preview check`

    preview check                       # ouvre / en 1440x900 puis en mobile 390x844
    preview check --path /login --json  # autre page, sortie pour les agents

Captures pleine page et erreurs (console, exceptions, requêtes en échec,
HTTP 400 ou plus), code de sortie 1 s'il y en a. Les captures sont dans
`~/.local/state/preview/checks/<id>/` (les 5 dernières vérifications).
Dans `preview.yml` :

    check:
      paths: [/, /login]
      ignore: [favicon.ico]           # texte contenu dans le message ou l'URL

Installation : `sudo deploy/install.sh playwright` (compris dans `all`).
Note : le serveur de dev de Vite répond 200 avec index.html pour un fichier
absent ; ces erreurs-là n'apparaissent pas comme des 404.
