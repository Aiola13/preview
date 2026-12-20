# preview : environnements de test pour agents IA

Outil auto-hébergé, écrit en Go, qui transforme un worktree Git en quelque chose de testable : une URL pour un projet web, un fichier à télécharger pour un projet compilé.

## Contexte

- VPS : Instance Scaleway vierge, aucune production dessus
- Nom public du VPS : celui que donne Scaleway (`<id>.pub.instances.scw.cloud`), jamais écrit dans le dépôt
- Alias SSH : `vps`
- Distribution : à lire dans `/etc/os-release`
- Domaine des previews : `AUCUN` pour l'instant (sinon `dev.TONDOMAINE.com`)
- Fournisseur DNS prévu : Scaleway Domains and DNS

Le nom en `scw.cloud` appartient à Scaleway : impossible d'y créer des enregistrements DNS, donc pas de certificat wildcard. Ne l'utilise que pour SSH.

## Accès privé : WireGuard

L'utilisateur a déjà le client WireGuard sur ses appareils. Pas de Tailscale. C'est la première chose à installer, après validation du plan.

**Serveur**

- Interface `wg0`, adresse `10.77.0.1/24`, port UDP `51820`, service `wg-quick@wg0` actif au démarrage.
- Pas de routage IP ni de NAT : le VPN sert seulement à joindre le VPS.
- Ouvre `51820/udp` dans le pare-feu local s'il est actif. S'il faut aussi l'ouvrir dans le groupe de sécurité Scaleway, dis-le à l'utilisateur : ce réglage se fait dans la console.

**Appareils**

- Demande la liste des appareils (par exemple `pc` et `telephone`). Un fichier `.conf` et une paire de clés par appareil, jamais partagés.
- Les fichiers vont dans `~/wireguard-clients/`, en mode 600, dans le dossier de l'utilisateur SSH.

```ini
[Interface]
PrivateKey = <clé privée de l'appareil>
Address = 10.77.0.2/32

[Peer]
PublicKey = <clé publique du serveur>
PresharedKey = <clé partagée>
Endpoint = <nom public ou IP du VPS>:51820
AllowedIPs = 10.77.0.1/32
PersistentKeepalive = 25
```

`AllowedIPs` reste limité à `10.77.0.1/32` : le trafic Internet normal de l'appareil ne passe pas par le VPS.

**Remise des fichiers**

- N'affiche jamais le contenu d'un `.conf`, une clé privée ou un QR code dans la conversation.
- Donne à l'utilisateur les commandes à lancer lui-même sur son ordinateur :
  - `scp vps:wireguard-clients/pc.conf .`
  - `ssh vps "qrencode -t ansiutf8 < wireguard-clients/telephone.conf"` pour le téléphone
- Attends qu'il confirme la connexion, vérifie avec `sudo wg show` qu'un échange récent apparaît, puis propose de supprimer les `.conf` du VPS.

**Ajout et retrait** : depuis la page Accès de l'interface, ou par le script d'installation (`wg-add <nom> [admin|invite]`, `wg-remove <nom>`), sans couper les autres appareils.

**Accès : rôles et service root**

- Deux rôles. Un **administrateur** joint tout le VPS par wg0. Un **invité** (un étudiant, par exemple) ne joint que le proxy (`10.77.0.1:80`), et seulement les previews qu'il a lancées lui-même : ni celles des autres, ni l'interface d'administration, ni SSH, ni un autre port. Il envoie ses projets par `git push`, jamais par SSH (voir « Previews d'étudiants »).
- Le rôle se lit dans l'adresse : `.2` à `.127` pour les administrateurs, `.128` à `.254` pour les invités. WireGuard n'accepte d'un appareil que des paquets venant de son adresse : le proxy et le pare-feu se fient à l'IP de la connexion, jamais à un en-tête. Le rôle est fixé à la création (en changer : un nouvel accès).
- Les appareils présents avant le service (`pc`, `telephone`) restent administrateurs.
- Chaque accès : nom, rôle, dernière connexion, expiration (1, 7 ou 30 jours, ou jamais). Désactiver coupe l'appareil et garde sa clé (réactivable) ; révoquer l'efface ; expiré, il est coupé tout seul.
- Le daemon reste sans root. Seul `preview-access`, un petit service root, modifie wg0, `wg0.conf` et le pare-feu de wg0. Il écoute sur `/run/preview-access/sock` (root et dev seulement, vérifié par le noyau), n'accepte que ses actions (lister, créer, renommer, désactiver, réactiver, révoquer, activer et confirmer le pare-feu) et valide chaque argument.
- Il vérifie lui-même le mot de passe de chaque changement, contre son propre hash (`/etc/preview/access-password`, root seul, tapé au clavier à l'installation) : un agent lancé avec l'utilisateur dev ne peut pas créer d'accès. 5 échecs en 15 minutes bloquent les changements 15 minutes.
- Les binaires lancés par systemd (`/usr/local/lib/preview/preview`, `/usr/local/sbin/preview-access`) appartiennent à root : dev ne peut pas remplacer le daemon pour lire le mot de passe tapé dans l'interface. La CLI de dev reste une copie dans `~/.local/bin`.
- La paire de clés d'un nouvel accès est créée en mémoire. Le fichier `.conf` et son QR code s'affichent une seule fois ; la clé privée n'est écrite ni sur disque, ni dans un journal.

**Pare-feu de wg0**

- Une table nftables à part (`inet preview_access`), qui ne filtre que le trafic entrant par wg0 : SSH par l'IP publique, WireGuard lui-même et localhost n'y passent jamais.
- Administrateurs : tout. Invités : `10.77.0.1`, TCP 80. Le reste est jeté.
- Sans pare-feu actif, aucun invité n'est créé ni gardé dans wg0.
- Posé à l'essai : un minuteur systemd, armé avant la pose et indépendant du service, retire la table et les invités au bout de 3 minutes sans confirmation. Confirmé (depuis la page Accès, par WireGuard, ce qui prouve que l'accès marche), il tient, redémarrages compris : `preview-access` démarre avant wg0.
- Désactiver ou révoquer un accès le coupe tout de suite, connexions ouvertes et sessions de l'interface comprises.

## Previews d'étudiants

Un invité (un étudiant) se sert du VPS comme serveur de test : il pousse un projet, il obtient une adresse. Il ne voit que ce qu'il a lancé ; un administrateur voit tout.

**Sa page.** `http://etudiant.10-77-0-1.nip.io`, servie par le proxy, sans mot de passe : l'invité est reconnu par l'IP de sa connexion WireGuard, que le pare-feu et AllowedIPs empêchent d'usurper. Elle montre ses previews (état, journal, lien ; relancer, reconstruire, arrêter, supprimer), ses dépôts, ses limites et la marche à suivre. Une adresse sans accès actif est refusée. Mêmes défenses que l'interface : nom d'hôte exact, `Origin` exact sur toute action, en-tête `X-Preview-UI` exigé, CSP stricte.

**Envoi par git.** `git push http://etudiant.10-77-0-1.nip.io/git/<projet>.git <branche>`, dans WireGuard, sans identifiant : le dépôt appartient à l'accès qui pousse.

- Seulement le protocole « smart » de git (`info/refs`, `git-upload-pack`, `git-receive-pack`, avec leur `Content-Type` exact) : aucun fichier du dépôt n'est servi directement. Le nom du projet est validé (`[a-z0-9-]`, 40 caractères) ; aucun chemin ne mène au dépôt d'un autre.
- Dépôts nus dans `<état>/students/<accès>/repos/`, créés au premier push, sans modèle et sans hook (`core.hooksPath=/dev/null`) : rien de ce que pousse l'étudiant ne s'exécute hors conteneur. Objets vérifiés (`fsckObjects`), taille limitée avant et pendant le push, 10 dépôts au plus.
- Chaque branche poussée devient une preview, reconstruite à chaque push au commit reçu ; une branche supprimée supprime sa preview. Adresse : `<accès>-<projet>` pour `main` ou `master`, `<accès>-<projet>-<branche>` sinon.

**Son preview.yml.** Format réduit, lu strictement (une clé inconnue est une erreur) :

```yaml
image: node:22                  # parmi les images autorisées par l'administrateur
setup: npm install              # facultatif
build: npm run build            # facultatif
run: node server.js             # obligatoire ; écoute sur 0.0.0.0, port $PORT
health: /                       # facultatif
env:                            # facultatif ; ni PORT, ni PATH, ni HOME, ni PREVIEW_*
  MESSAGE: bonjour
```

Mémoire, CPU, réseau, durée : jamais dans le projet, toujours dans la configuration du daemon.

**Exécution.** Comme une version partagée (voir « Partage public ») : version figée au commit, setup, build et application dans un conteneur Podman sans privilège, réseau verrouillé (ni `10.77.0.1`, ni le VPS, ni les métadonnées ; Internet oui, pour les dépendances), publié sur `127.0.0.1`. Le code d'un étudiant ne tourne jamais hors d'un conteneur.

**Limites** (`~/.config/preview/config.yml`, valeurs par défaut) :

```yaml
student_images: [docker.io/library/node:22, docker.io/library/python:3.13]
student_apps: 3              # previews par accès
student_memory: 1G           # par preview
student_cpu: 1               # cœurs par preview
student_repo_mb: 100         # par dépôt
student_idle_stop: 2h        # arrêt sans visite
student_cpu_total: 4         # tous les étudiants ensemble (preview-etudiants.slice)
student_memory_total: 12G
```

**Cycle de vie.**

- Au-delà de la limite de previews, la branche est gardée dans le dépôt mais pas lancée ; la page le dit.
- Sans visite pendant `student_idle_stop`, la preview s'arrête ; l'étudiant la relance de sa page.
- Accès désactivé ou expiré : ses previews s'arrêtent, ses dépôts restent. Réactivé, il les relance de sa page.
- Accès révoqué : dépôts, previews, conteneurs et données effacés aussitôt.
- Un administrateur voit toutes les previews d'étudiants sur la page Accès, les ouvre, les arrête ou les supprime.

## Deux modes d'adresses

- **Mode `wireguard`, par défaut** : aucun domaine requis. Le daemon contient un petit reverse proxy HTTP, WebSocket compris, qui écoute sur `10.77.0.1:80`. Les sous-domaines passent par nip.io, un DNS public qui renvoie l'IP contenue dans le nom : `monapp-login.10-77-0-1.nip.io` donne `10.77.0.1`. Caddy n'est pas installé.
- **Mode `domain`** : une fois un domaine configuré, sous-domaines `*.dev.TONDOMAINE.com` en HTTPS, servis par Caddy.

Le mode se choisit dans la configuration du daemon. Le code qui publie une adresse passe par une interface Go unique, pour changer de mode sans toucher au reste. `PREVIEW_URL` contient toujours l'adresse complète.

Points à traiter en mode `wireguard` :

- Le service doit pouvoir écouter sur le port 80 sans root (`AmbientCapabilities=CAP_NET_BIND_SERVICE`) et démarrer après `wg-quick@wg0`.
- Certaines box bloquent les noms publics qui pointent vers une IP privée. Teste la résolution depuis l'appareil de l'utilisateur. Si elle échoue, publie chaque preview sur `http://10.77.0.1:<port>`.
- Les adresses sont en `http://`. Le trafic est chiffré par WireGuard, mais le navigateur désactive les fonctions réservées au HTTPS (service workers, caméra, presse-papiers). Pour les tester : `ssh -N -L 4101:localhost:4101 vps`, puis `http://localhost:4101`.
- Les serveurs de dev comme Vite refusent les hôtes inconnus : autorise le nom de la preview.

## Règles de travail

1. Commence par un état des lieux du VPS en lecture seule : distribution, CPU, RAM, disque, ports ouverts, services déjà installés, pare-feu. Présente le résultat et le plan avant toute modification.
2. Ne ferme jamais l'accès SSH public tant que l'accès par WireGuard n'a pas été testé depuis une deuxième session.
3. Demande confirmation avant de modifier le pare-feu, la configuration SSH ou un service existant.
4. Si les ports 80 ou 443 sont déjà utilisés (Dokploy, Traefik, nginx), arrête-toi et signale-le.
5. N'écris aucun secret dans le dépôt. En mode `domain`, le jeton DNS va dans un fichier d'environnement lisible uniquement par Caddy.
6. Tu travailles probablement directement sur le VPS, par une session SSH. Teste tout sur `localhost` avant d'exposer quoi que ce soit. Un commit par étape.
7. Regroupe ce qui demande `sudo` dans le script d'installation, et montre-le avant de le lancer. Le reste tourne avec l'utilisateur `dev`.

## Hors périmètre

- Discuter avec les agents ou relire les diffs : T3 Code ou Herdr.
- Déployer en production : Dokploy, sur un autre serveur.
- Détecter automatiquement toutes les stacks : c'est `preview.yml` qui décrit le projet.

## Architecture

Un seul binaire, `preview`, avec deux rôles :

- `preview daemon` : service systemd, lancé par un utilisateur `dev` sans sudo.
- `preview <commande>` : CLI qui parle au daemon par socket Unix.

Et un second binaire, `preview-access` : le service root des accès WireGuard (voir « Accès : rôles et service root »).

Le daemon est la source de vérité. Son état est stocké dans SQLite, avec un pilote sans cgo pour garder un binaire statique.

**Process.** Chaque preview tourne dans une unité systemd utilisateur temporaire (`systemd-run --user`), avec une limite de mémoire. Les previews survivent ainsi à un redémarrage du daemon, et l'arrêt tue aussi les process enfants. Active `loginctl enable-linger` pour l'utilisateur `dev`.

**Limites CPU.** Chaque unité a aussi une limite CPU (`cpu` dans `preview.yml`, en cœurs : 2 par défaut pour un projet web, 4 pour un build). Toutes les unités des previews, conteneurs de build compris, sont regroupées dans une tranche systemd utilisateur `preview.slice`, limitée ensemble à 6 cœurs sur 8, 24 Go de mémoire et 8192 process (`cpu_total`, `memory_total`, `tasks_total` dans la config du daemon). SSH, WireGuard, le daemon et les agents restent hors de cette tranche : ils répondent même quand toutes les previews saturent leur part.

**Installation.** Une ligne, sur Debian ou Ubuntu : `curl -fsSL https://raw.githubusercontent.com/Aiola13/preview/main/install.sh | sudo bash`. Le script d'amorçage (`install.sh` à la racine, tout dans une fonction) télécharge la dernière version publiée sur GitHub, vérifie sa somme SHA-256, la pose dans `/usr/local/share/preview` (commande `preview-install`) et lance `deploy/install.sh setup`. setup montre le plan et demande confirmation, installe tout, demande les deux mots de passe, crée le premier appareil (QR code dans le terminal, attente de sa connexion), pose le pare-feu de wg0 à l'essai, puis vérifie. Relancée, la même commande met à jour sans rien redemander. L'adresse publique donnée aux appareils est devinée (IP de la route par défaut), forcée par `PREVIEW_ENDPOINT`, et gardée dans `/etc/preview/endpoint` : aucune valeur propre à une machine dans le dépôt. Les versions sont publiées par le workflow `release` à chaque tag `v*` : binaires arm64 et amd64 compilés par `deploy/release.sh`, `SHA256SUMS`, attestation de provenance GitHub. Depuis les sources, `deploy/install.sh` compile sur place.

**Conteneurs.** Les builds `artifact` utilisent Podman sans root. N'ajoute pas l'utilisateur `dev` au groupe `docker` : cela équivaut à un accès root.

**Proxy (mode `domain`).** Caddy écoute sur 80 et 443, uniquement sur `10.77.0.1`. Il lui faut le module DNS du fournisseur pour le certificat `*.dev.TONDOMAINE.com`. Le daemon gère les routes par l'API d'administration de Caddy, sur localhost, et les renvoie toutes à son démarrage.

**DNS (mode `domain`).** `dev.TONDOMAINE.com` et `*.dev.TONDOMAINE.com` pointent vers `10.77.0.1`, une fois pour toutes.

## Le fichier preview.yml

À la racine de chaque projet. L'agent l'écrit s'il n'existe pas.

```yaml
# Projet web
name: monapp
type: web
setup: pnpm install
run: pnpm dev --host 127.0.0.1 --port $PORT
health: /
env_file: .env
memory: 2G
cpu: 2
idle_stop: 2h
```

```yaml
# Projet compilé
name: moncli
type: artifact
image: docker.io/library/rust:1
build: cargo build --release
output:
  - target/release/moncli
memory: 4G
cpu: 4
timeout: 20m
```

Variables fournies aux commandes : `PORT`, `PREVIEW_URL`, `PREVIEW_HOST`, `PREVIEW_ID`.

`PREVIEW_ID` est unique par worktree. Les projets peuvent s'en servir pour nommer leur base de données et éviter que deux branches partagent les mêmes tables.

Un projet web peut ajouter une section `share`, la seule version que `preview share` ouvre au public :

```yaml
share:
  image: docker.io/library/node:22
  setup: pnpm install --frozen-lockfile && node scripts/seed.js
  build: pnpm build
  run: node build/index.js          # écoute sur 0.0.0.0:$PORT dans le conteneur
  health: /
  env:
    DATABASE_URL: file:$PREVIEW_DATA_DIR/test.db
  env_file: .env.share              # facultatif, jamais .env ni le env_file de dev
  memory: 1G
  cpu: 1
  timeout: 20m                      # setup + build
```

Variables fournies au partage : `PORT` (8080, dans le conteneur), `PREVIEW_ID` (`<id>-share`), `PREVIEW_DATA_DIR`, `PREVIEW_SHARE=1`, `NODE_ENV=production`, et `PREVIEW_URL`, `PREVIEW_HOST` une fois le lien public connu.

## Commandes

| Commande | Effet |
|---|---|
| `preview init` | Crée un `preview.yml` à compléter |
| `preview up` | Installe, lance ou compile, puis affiche l'URL |
| `preview reload` | Relance le serveur ou recompile, sans refaire `setup` sauf avec `--setup` |
| `preview status` | État de la preview courante |
| `preview logs [-f]` | Logs de la preview courante |
| `preview ls` | Toutes les previews |
| `preview down` | Arrête et libère le port et la route |
| `preview gc` | Nettoie les previews dont le worktree a disparu |
| `preview check [--path /x]` | Ouvre la preview web dans Chromium (ordinateur et mobile) : deux captures, erreurs console et réseau |
| `preview clean [--apply]` | Liste les vieux builds, images, caches et worktrees fusionnés à supprimer ; ne supprime qu'avec `--apply` |
| `preview share [--for 24h] [--password x]` | Partage public de la version figée : affiche le mot de passe (une seule fois), attend le lien, puis l'affiche. Déjà partagé : montre le partage en cours. `--status` montre sans rien ouvrir |
| `preview unshare [--all]` | Coupe le partage (ou tous) et efface version figée, données de test et journaux |

Règles communes :

- La preview est déduite du dossier courant.
- `--json` est disponible partout.
- Le code de sortie est différent de zéro en cas d'échec, avec les dernières lignes de log sur stderr, pour que l'agent puisse corriger seul.
- `up` et `reload` attendent le résultat : réponse HTTP sur `health` pour `web`, fin de compilation pour `artifact`.

## Adresses

| | Mode `wireguard` | Mode `domain` |
|---|---|---|
| Interface | `http://dev.10-77-0-1.nip.io` | `https://dev.TONDOMAINE.com` |
| Preview web | `http://<projet>-<branche>.10-77-0-1.nip.io` | `https://<projet>-<branche>.dev.TONDOMAINE.com` |

Builds : depuis l'interface, avec la date, le commit et la taille

Nettoie les noms pour obtenir un label DNS valide de 63 caractères au plus, avec un suffixe court en cas de collision. L'adresse et le port d'un worktree restent stables d'un redémarrage à l'autre.

## Interface web

Servie par le daemon sur localhost, publiée selon le mode choisi, et embarquée dans le binaire. Pas de framework JavaScript.

- Accueil trié : à traiter (échec, erreurs relevées par `preview check`), en cours, arrêtées. Chaque ligne : projet, branche, état écrit en toutes lettres, miniature de la dernière vérification, une seule action principale.
- Détail : l'erreur utile en haut avec un bouton copier, logs en direct avec recherche et pause, builds à télécharger, captures ordinateur et mobile, QR code de l'adresse, menu pour le reste (relancer, arrêter, vérifier, copier, supprimer).
- Recherche Ctrl+K. États dessinés : chargement, vide, échec du chargement, daemon injoignable.
- Thèmes clair et sombre, une seule couleur d'accent, couleur d'état toujours accompagnée d'un texte. Contraste WCAG AA, utilisable au clavier, cibles de 44 px sur téléphone.
- Chaque clic donne un retour immédiat. Seule la suppression demande confirmation ; elle fait comme `preview down` et ne touche pas au worktree.
- La copie marche en http. Les captures se chargent par l'API authentifiée, jamais par une URL publique.
- Connexion gardée 30 jours sur l'appareil. Page « Sessions ouvertes » (menu) : navigateur, IP WireGuard, dernière activité, expiration ; déconnexion d'une session à distance, ou de toutes les autres. Une session déconnectée perd aussitôt ses flux en cours (journal en direct).
- Page « Accès WireGuard » (menu) : appareils, rôle, état, adresse, dernière connexion, expiration ; créer, renommer, désactiver, réactiver, révoquer. Chaque changement demande le mot de passe d'accès, jamais gardé. L'appareil de la page ne peut pas se couper lui-même. État du pare-feu de wg0, avec son activation à l'essai et sa confirmation.
- Shell : panneau repliable en bas de l'accueil et du détail (voir « Shell »).
- `tests/ui/ui.mjs` teste chaque état dans Chromium, ordinateur et mobile, avec une API simulée.
- `tests/ui/session.mjs` sert l'interface derrière le vrai proxy, avec une preview hostile ouverte dans le même navigateur : fetch, formulaire, image, script, WebSocket vers l'API, tous refusés côté serveur, cookie jamais transmis à la preview ; la session survit à la fermeture du navigateur et au redémarrage du daemon.

## Shell

Un terminal dans l'interface, réservé aux administrateurs : celui de l'utilisateur dev, sans sudo.

- **Panneau.** Replié, une barre « Shell » en bas de l'accueil et du détail d'une preview, avec le nombre d'onglets ; Ctrl+` l'ouvre et le replie. Ouvert, un tiroir en bas de l'écran (agrandissable) sur ordinateur, tout l'écran visible sur téléphone, clavier compris.
- **Onglets.** Un onglet est une session tmux. Le bouton « + » en ouvre un dans le dossier personnel ou dans le worktree d'une preview connue ; le menu d'une preview propose « Ouvrir un shell ici ». Aucun autre chemin n'est accepté. 12 onglets au plus. Fermer un onglet (confirmé) arrête ce qui y tourne ; `exit` le ferme aussi.
- **Téléphone.** Une rangée de touches : Ctrl (pour la touche suivante), Échap, Tab, les quatre flèches, et Maj+PgPréc/PgSuiv pour remonter dans l'historique de tmux.
- **Persistance.** Le serveur tmux tourne dans sa propre unité systemd de dev (`preview-shell.service`), lancée par le daemon, hors de son cgroup, de son `/tmp` privé et de son environnement. Fermer le navigateur détache ; redémarrer le daemon aussi. On retrouve le même bash, son écran et son état.
- **xterm.js** (licence MIT) est embarqué dans le binaire, en version fixée (`deploy/xterm/`, mise à jour par `deploy/xterm/update.sh`), chargé à la première ouverture.
- **Connexion.** Ouvrir le terminal demande un ticket à usage unique, valable 30 s, obtenu par l'API (cookie de session et en-tête `X-Preview-UI`, ou jeton) et lié à l'onglet, à l'IP de l'appareil et à sa session. Le WebSocket vérifie en plus l'`Origin` exact et le cookie de la même session. Une session fermée (déconnexion à distance, accès désactivé ou révoqué) coupe le terminal aussitôt ; l'onglet continue.
- **Journaux.** Rien de ce qui passe dans le terminal n'est écrit par le daemon, par systemd ou par tmux : seules l'ouverture et la fermeture d'un onglet sont journalisées. L'historique de bash (`~/.bash_history`) reste celui de dev.
- **Limite.** Ce shell a les droits de dev, comme les agents : tout process de dev peut lire un onglet (`tmux capture-pane`). N'y tape aucun secret.
- **CSP.** La page d'accueil porte un nonce tiré à chaque chargement : xterm.js crée ses balises `<style>`, qui ne passent que si elles le portent. Il pose aussi des couleurs par l'attribut `style` (`style-src-attr 'unsafe-inline'`, qui n'exécute rien). Les scripts restent limités à `'self'`.
- Installation : `sudo deploy/install.sh shell` (tmux seul).

## Partage public

`preview share` ouvre une version figée d'une preview à des personnes hors du VPN, pour une durée limitée et derrière un mot de passe. `preview unshare` coupe l'accès.

**Tunnel.** Un Quick Tunnel `cloudflared` par partage : une adresse `https://<mots>.trycloudflare.com`, sans compte. Le tunnel se connecte vers Cloudflare : aucun port public n'est ouvert sur le VPS. Le code passe par une interface Go unique (`internal/tunnel`), pour passer plus tard à un tunnel nommé sur un domaine à soi.

- Le tunnel ne vise qu'une adresse `http://127.0.0.1:<port>` : la passerelle du partage, jamais l'interface, le daemon ou une autre preview.
- Chaque tunnel tourne dans sa propre unité systemd, dans `preview.slice`, avec `RuntimeMaxSec` : systemd le coupe à l'expiration même si le daemon est arrêté.
- cloudflared vient du dépôt apt de Cloudflare (clé vérifiée par son empreinte), sans service global ni mise à jour automatique.
- Cloudflare met de quelques secondes à plusieurs minutes à publier un nouveau nom, et parfois ne le publie pas. Le lien n'est donné qu'une fois joignable trois fois de suite, vérifié par une IP de Cloudflare sans DNS : demandé trop tôt, un DNS garderait en cache « nom inconnu ». Sans publication en 4 minutes, le tunnel est fermé et un autre ouvert, avec une nouvelle adresse, jusqu'à trois fois. En attendant, le partage est « en préparation ». Quick Tunnel n'a pas de garantie de disponibilité, et son adresse change à chaque lancement.
- Cloudflare chiffre jusqu'à ses serveurs puis déchiffre : il voit le trafic des partages.

**Version figée.** Un partage ne montre jamais le worktree en cours d'édition ni le serveur de dev.

- `git worktree add --detach --lock` au dernier commit, dans le dossier du partage. Les modifications non commitées ne sont pas partagées, et preview le signale.
- Sans section `share`, le partage est refusé. `share.run` est refusé s'il reprend `run`, ou s'il lance un serveur de dev : `vite` (sauf `vite build` et `vite preview`), `next dev`, `npm run dev`, `nodemon`, `--watch`, `--reload`, `manage.py runserver`, `flask --debug`, `ng serve`, `NODE_ENV=development`…
- setup et build, puis run, tournent dans un conteneur Podman sans root, depuis `share.image`. L'application est publiée sur `127.0.0.1:<port>` seulement.
- Données : `PREVIEW_DATA_DIR` est un dossier vide, créé pour ce partage et effacé avec lui. La base de test s'y crée (SQLite, fichiers) ou se remplit au setup. Jamais la base de dev.
- Variables : `share.env` et `share.env_file`, jamais `.env`, `.env.local`, `.env.development` ni le `env_file` de dev, même par lien symbolique. Elles passent par un fichier, jamais par la ligne de commande.

**Passerelle.** Le tunnel n'atteint qu'elle : `preview gateway`, un process par partage, dans sa propre unité systemd (`RuntimeMaxSec` à l'expiration), qui écoute sur `127.0.0.1:<port>`.

- Une seule cible, la version partagée sur `http://127.0.0.1:<port>`, fixée dans sa configuration : le `Host` demandé ne change rien. L'interface, l'API du daemon et les autres previews ne sont jamais joignables par ce chemin.
- Mot de passe généré par défaut (`k7m4-x9qp-2hrt`, environ 59 bits), gardé en bcrypt. Page de connexion sans script, puis un cookie `__Host-` signé (HMAC, clé propre au partage), `Secure`, `HttpOnly`, valable jusqu'à l'expiration. Ce cookie est retiré avant de transmettre à l'application, qui ne peut pas le poser.
- Essais limités : 5 ratés par IP en 15 minutes bloquent cette IP 15 minutes ; 50 ratés en une heure, toutes IP confondues, bloquent toute connexion. L'IP vient de `CF-Connecting-IP`, puisque seul cloudflared joint la passerelle.
- Expiration vérifiée par la passerelle elle-même (410 « Lien expiré »), même après un redémarrage, puis systemd l'arrête.
- Journal des visites (date, IP, page, connexions et refus) en JSON lines, dans le dossier du partage.

**Cycle de vie.**

- Un partage par preview. Durée par défaut 24 h, de 5 minutes à 7 jours. Le mot de passe s'affiche une seule fois : pour en changer, `preview unshare` puis `preview share`.
- La compilation et l'ouverture du tunnel avancent en même temps ; l'application démarre ensuite, avec son adresse publique dans `PREVIEW_URL`.
- Expiration tenue trois fois : `RuntimeMaxSec` sur l'application, la passerelle et le tunnel (même daemon arrêté) ; la passerelle refuse elle-même l'accès ; le daemon efface le partage expiré (chaque minute, et à son démarrage).
- Après un redémarrage du VPS, un partage non expiré repart tout seul, sans recompiler, avec un nouveau lien Quick Tunnel : `url_changed` le signale, dans la CLI et l'interface.
- La suppression d'une preview (`gc`, interface) coupe son partage. `preview gc` arrête les unités de partage orphelines.

**Interface.**

- Bouton « Partager » dans le détail d'une preview web : durée (1 h, 4 h, 24 h, 3 jours, 7 jours), mot de passe généré et modifiable. Un refus du daemon (pas de section `share`, serveur de dev) s'affiche dans le dialogue.
- Panneau « Partage public » en tête du détail : étape en cours, puis lien à copier, QR code (visible aussi sur mobile, pour le montrer à quelqu'un), « Copier lien et mot de passe », expiration et temps restant, version partagée, pages vues, essais refusés, dernières visites, « Arrêter le partage ». Nouveau lien après un redémarrage du VPS : signalé.
- Le mot de passe n'est connu que de l'onglet qui a créé le partage (en mémoire, comme le jeton) ; le daemon ne garde que son empreinte bcrypt.
- Bandeau en haut de l'accueil et du détail tant qu'un partage est actif : temps restant, dernière visite et IP, refus, et « Tout arrêter », sans confirmation (un partage ne contient que des données de test).
- Routes : `GET /api/shares`, `POST /api/previews/{id}/share`, `POST /api/previews/{id}/unshare`, `POST /api/shares/stop-all`, avec les mêmes règles que les autres actions (jeton, `Origin`, previews connues).

**Isolement réseau.** Un conteneur sans root ne voit pas le `127.0.0.1` du VPS, mais il atteint ses autres adresses : `10.77.0.1` (le proxy, donc l'interface et toutes les previews), `169.254.1.2` (le VPS) et `169.254.42.42` (les métadonnées Scaleway). Et systemd n'applique pas `IPAddressDeny` aux unités d'un utilisateur. Sans toucher au pare-feu du VPS, `preview sandbox` fait le tri dans le réseau du conteneur, qui lui appartient :

- les routes vers les adresses privées et locales (`10/8`, `172.16/12`, `192.168/16`, `169.254/16`, `100.64/10`, `fc00::/7`…) deviennent injoignables, sauf le relais DNS ;
- puis le process abandonne toutes ses capacités (il ne peut plus changer ces routes) et lance la commande, sans aucune capacité.

Reste joignable : Internet, pour installer les dépendances et appeler des API publiques. Le test `PREVIEW_SANDBOX_TEST=1` le vérifie depuis un vrai conteneur.

## Sécurité

- Rien n'écoute sur l'IP publique, sauf SSH et WireGuard. Le groupe de sécurité Scaleway bloque aussi les autres ports entrants. Vérifie-le depuis l'extérieur du VPS.
- Les previews écoutent sur `127.0.0.1` uniquement.
- L'interface demande un mot de passe, même derrière WireGuard. Seule exception : la page d'un invité (voir « Previews d'étudiants »), qui le reconnaît par l'IP de son accès WireGuard et ne montre que ce qui est à lui.
- Les previews partagent le site de l'interface et exécutent du code écrit par des agents. Une page de preview ne doit pas pouvoir piloter l'interface ni lire son API :
  - `Origin` exact, port compris, sur toute action et tout WebSocket ;
  - en-tête `X-Preview-UI` exigé sur toute requête authentifiée par cookie : une balise, un formulaire ou un `fetch` en `no-cors` ne peuvent pas le poser, et un `fetch` d'une autre origine qui le pose est bloqué par le navigateur (CORS jamais accordé). `Sec-Fetch-Site` est vérifié en plus quand le navigateur l'envoie, ce qu'il ne fait pas en http.
- **Connexion persistante.** Cookie `preview_session` de 30 jours : HttpOnly, SameSite=Strict, `Path=/`, sans attribut `Domain`, donc limité au nom d'hôte de l'interface.
  - Le daemon ne garde que son SHA-256, dans SQLite : la session survit à la fermeture du navigateur et au redémarrage du daemon.
  - Il est lié à l'IP WireGuard de l'appareil qui l'a obtenu. Présenté depuis une autre IP, il est refusé et la session est fermée.
  - Cette IP est celle de la connexion reçue par le proxy, qui sert l'interface dans le même process. Elle n'est jamais lue dans un en-tête : le proxy jette `X-Forwarded-*` et `Forwarded` venus du client.
  - Le proxy retire ce cookie de toute requête vers une preview.
  - Un cookie ne distingue pas les ports : si l'interface est servie par IP et port (`addressing: port`), pas de cookie. Elle demande alors son propre nom d'hôte, et chaque onglet se connecte par un jeton gardé en mémoire.
  - Le listener local (`127.0.0.1:<ui_port>`, pour la CLI et les tests) ne connaît pas l'IP de l'appareil : jeton seulement, cookie ignoré.
- Un invité WireGuard ne joint ni l'interface, ni SSH, ni une preview qu'il n'a pas lancée (pare-feu de wg0 et proxy, voir « Accès »). Une session de l'interface tombe dès que l'accès qui tient son IP est désactivé, révoqué ou remplacé.
- L'interface n'accepte aucune commande libre : seulement les actions prévues, sur des previews connues. Seule exception : le shell (voir « Shell »), réservé aux administrateurs, qui tourne avec l'utilisateur dev, sans sudo. Une page de preview ne peut ni l'ouvrir ni s'y attacher.
- Le code d'un invité ne s'exécute que dans un conteneur verrouillé : ni hook git, ni build, ni application hors conteneur.
- `output` ne peut pas désigner un fichier hors du worktree, y compris par lien symbolique.
- Aucun secret de production sur ce VPS.

## Vérification dans un navigateur

`preview check` ouvre l'adresse publiée d'une preview web avec Playwright, en 1440×900 puis en 390×844 (mobile, écran tactile, densité ×2). Il enregistre une capture pleine page pour chaque taille et relève les erreurs console, les exceptions JavaScript, les requêtes en échec et les réponses HTTP 400 ou plus. Code de sortie non nul s'il y a une erreur.

- Chromium vient du paquet Debian `chromium-headless-shell` (mises à jour de sécurité par apt), installé par le script d'installation ; Playwright est installé en tant que `dev`, en version fixée.
- La vérification tourne dans sa propre unité (1 Go, 1 cœur, 2 minutes au plus, dans `preview.slice`), avec le bac à sable de Chromium actif. Chromium résout lui-même le nom de la preview vers `10.77.0.1`.
- Dans `preview.yml` : `check.paths` (pages à ouvrir, `/` par défaut) et `check.ignore` (textes d'erreurs à ignorer).
- Les 5 dernières vérifications de chaque preview sont gardées dans `~/.local/state/preview/checks/`.
- `/preview` lance `preview check` après chaque `reload` réussi d'un projet web, regarde les captures et corrige les erreurs, dans la limite des trois essais.

## Nettoyage

Le daemon fait chaque jour le nettoyage décrit ci-dessous. Par défaut, il le simule seulement (`cleanup: report` dans sa config) : la liste va dans son journal, et `preview clean` l'affiche. Avec `cleanup: on`, il supprime vraiment.

- **Builds** : plus vieux que 14 jours, sauf le dernier build réussi de chaque worktree.
- **Images Podman** : sans étiquette, ou citées par aucun `preview.yml` connu et inutilisées par un build depuis 30 jours. Jamais `--force` : Podman refuse une image en service.
- **Caches** de compilation d'un projet qui n'a plus de preview, et captures de `preview check` au-delà des 5 dernières.
- **Worktrees** : seulement s'ils réunissent toutes ces conditions : pas le worktree principal, ni verrouillé, ni en HEAD détaché ; branche entièrement contenue dans la branche par défaut (locale ou `origin`) ; `git status` vide, fichiers non suivis compris (les fichiers ignorés sont tolérés) ; aucun stash pour la branche ; ni HEAD, ni index, ni preview touchés depuis 7 jours. Les conditions sont revérifiées juste avant la suppression, qui passe par `git worktree remove` sans `--force`. La branche est gardée.

**Ne touche jamais à du travail non commité.** Une fusion par squash n'est pas détectée : le worktree est alors gardé.

## Intégration avec les agents

- **Claude Code** : une commande personnalisée `/preview` qui lance `preview reload`, puis `preview check` pour un projet web, lit les erreurs et les captures, corrige et recommence, trois fois au maximum.
- **Autres agents** : un bloc à coller dans `AGENTS.md`, qui explique `preview up`, `preview reload` et `preview logs`.
- **T3 Code** : `preview up` comme script lancé à la création d'un worktree.
- **Optionnel** : un hook de fin de tour qui relance la compilation des projets `artifact`.

## Étapes

0. WireGuard : installation, fichiers `.conf`, connexion vérifiée depuis l'appareil de l'utilisateur.
1. CLI, daemon et type `web` en local, sans publication : URL sur `localhost`.
2. Type `artifact` avec Podman.
3. Publication en mode `wireguard`.
4. Interface web.
5. Script d'installation du VPS, relançable sans casse ; installation en une ligne depuis une version publiée.
6. `/preview`, bloc `AGENTS.md`, nettoyage automatique et arrêt des previews inactives.
7. Partage public : tunnel, version figée isolée, passerelle à mot de passe, commandes, interface, test depuis Internet.
8. Plus tard, quand un domaine existe : mode `domain` avec Caddy, et un tunnel nommé sur ce domaine à la place de Quick Tunnel.

Arrête-toi à la fin de chaque étape et montre ce qui fonctionne.

## Critères d'acceptation

- [ ] Deux branches du même projet web tournent en même temps sur deux adresses.
- [ ] Le hot reload fonctionne à travers l'adresse publiée, WebSocket compris, sur un projet Vite.
- [ ] Un projet Rust et un projet Go se compilent et se téléchargent depuis un téléphone.
- [ ] Une erreur de compilation renvoie un code non nul et un log exploitable.
- [ ] Redémarrer le daemon n'arrête pas les previews.
- [ ] Redémarrer le VPS restaure les adresses et les routes.
- [ ] Supprimer un worktree libère son port, sa route et ses process.
- [ ] Une preview qui dépasse sa limite de mémoire s'arrête sans gêner les autres.
- [ ] `preview check` relève une exception JavaScript, une erreur console, une ressource en 404 et une requête refusée, et produit une capture ordinateur et une capture mobile.
- [ ] `preview clean` simule par défaut ; avec `--apply`, il retire un worktree fusionné et propre et garde ceux qui ont des modifications non commitées, des fichiers non suivis, un stash ou un verrou.
- [ ] Une preview qui sature le CPU reste à sa limite, et des previews qui saturent toutes ensemble restent sous la limite commune : SSH, l'interface et une preview au repos répondent sans délai.
- [ ] Un scan TCP externe de l'IP publique ne montre que SSH.
- [ ] L'interface et les previews répondent avec WireGuard actif, et ne répondent plus une fois coupé.
- [ ] La connexion à l'interface survit à la fermeture du navigateur et au redémarrage du daemon ; son cookie ne vaut que depuis l'appareil qui l'a obtenu ; une page de preview ne peut ni appeler l'API ni ouvrir un WebSocket vers elle.
- [ ] Un partage, ouvert depuis Internet sans WireGuard : sans mot de passe, refus ; mauvais mot de passe, refus puis blocage après 5 essais ; avec le mot de passe, la version figée seulement. L'interface, l'API du daemon et les autres previews ne sont pas joignables par son lien, quel que soit le chemin ou l'en-tête.
- [ ] Un partage expiré refuse l'accès, même daemon arrêté ou redémarré, puis le daemon l'efface (worktree, données, ports).
- [ ] La version partagée ne joint ni `10.77.0.1`, ni le VPS, ni les métadonnées du fournisseur.
- [ ] Après un redémarrage du VPS, un partage non expiré revient avec un nouveau lien, signalé dans la CLI et l'interface.

- [ ] Un invité, connecté par l'IP publique comme un téléphone, ne joint que ses propres previews : ni celle d'un autre, ni l'interface (même avec un en-tête `X-Forwarded-For`), ni SSH, ni un autre port. Un accès révoqué est coupé tout de suite, connexion ouverte comprise.
- [ ] Sans confirmation, le pare-feu de wg0 et les invités sont retirés au bout de 3 minutes ; l'accès des administrateurs et SSH ne sont jamais coupés.
- [ ] Deux étudiants poussent chacun un projet par git : chacun joint sa preview, ni celle de l'autre, ni le dépôt de l'autre, ni l'interface. Depuis son conteneur, un étudiant ne joint ni le proxy WireGuard, ni le VPS, ni les métadonnées. Révoqué, il est coupé et tout ce qui est à lui est effacé ; les autres ne perdent rien.
- [ ] Le shell s'ouvre depuis l'accueil, dans le dossier d'une preview si demandé, et s'utilise au téléphone (Ctrl, Échap, Tab, flèches). Il survit à la fermeture du navigateur et au redémarrage du daemon (même bash, même écran). Une page de preview ne peut ni l'ouvrir, ni obtenir de ticket, ni ouvrir son WebSocket ; un invité ne le joint pas ; une session fermée le coupe tout de suite. Rien de ce qui est tapé n'apparaît dans un journal.
- [ ] dev ne crée aucun accès sans le mot de passe, ne lit ni son hash ni l'état du service, et ne peut remplacer aucun binaire lancé par systemd. Aucune clé privée d'appareil n'est écrite.

Test de bout en bout du partage, par le vrai lien Cloudflare : `tests/share/e2e.sh` (une dizaine de minutes).

Accès : `tests/access/lab.sh` (vrai WireGuard, vrai pare-feu et vrai retour arrière, dans des espaces réseau isolés, sans toucher au VPS) et `tests/access/e2e.sh` (de vrais appareils par l'IP publique, à travers le vrai pare-feu et le vrai proxy).

Shell : `tests/shell/e2e.sh` (le vrai serveur tmux, un vrai redémarrage du daemon, journaux, droits de dev), `tests/ui/shell.mjs` (le panneau dans Chromium, et une page de preview contre le vrai daemon) et `tests/ui/session.mjs` (vrai navigateur connecté, vrai tmux, preview hostile, fermeture du navigateur et redémarrage).

Étudiants : `tests/students/e2e.sh` (deux vrais invités par l'IP publique, vrai `git push`, vrais conteneurs, révocation) et `tests/ui/etudiant.mjs` (la page étudiant dans Chromium).
