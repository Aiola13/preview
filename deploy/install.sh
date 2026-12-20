#!/usr/bin/env bash
# preview : installation du VPS. Tout ce qui demande root est ici.
# Chaque commande est relançable sans casse : elle ne refait que ce qui manque
# et ne touche ni aux clés WireGuard ni aux previews en cours.
#
# Installation en une ligne (Debian ou Ubuntu, la dernière version publiée) :
#   curl -fsSL https://raw.githubusercontent.com/Aiola13/preview/main/install.sh | sudo bash
# Elle pose les fichiers dans /usr/local/share/preview, puis lance setup.
# Ensuite, ce script est aussi la commande preview-install.
#
#   sudo deploy/install.sh setup             installation guidée : all, mots de passe, premier
#                                            appareil (QR code), pare-feu de wg0 à l'essai
#   sudo deploy/install.sh all [--harden]    tout, dans l'ordre ci-dessous, puis check
#   sudo deploy/install.sh wg-setup          utilisateur dev, WireGuard (wg0, 10.77.0.1/24, 51820/udp)
#   sudo deploy/install.sh podman            Podman sans root pour les builds artifact
#   sudo deploy/install.sh go                Go pour dev, dans ~/.local/go (somme SHA-256 vérifiée) ;
#                                            inutile avec une version publiée
#   sudo deploy/install.sh build             compile en tant que dev (ou prend les binaires d'une version
#                                            publiée) ; daemon et preview-access installés en root
#                                            (/usr/local/lib/preview, /usr/local/sbin), CLI dans ~/.local/bin
#   sudo deploy/install.sh config            config du daemon par défaut, si absente
#   sudo deploy/install.sh daemon            linger pour dev et service systemd preview
#   sudo deploy/install.sh playwright        Chromium (paquet Debian) et Playwright pour preview check
#   sudo deploy/install.sh cloudflared       cloudflared (dépôt apt de Cloudflare) pour preview share
#   sudo deploy/install.sh harden            coupe LLMNR et mDNS de systemd-resolved
#   sudo deploy/install.sh check             vérifie l'installation, sans rien modifier
#   sudo deploy/install.sh access-deps       nftables (le paquet seul, son service reste désactivé)
#   sudo deploy/install.sh shell             tmux, pour le shell de l'interface
#   sudo deploy/install.sh github            gh (paquet Debian), pour pousser sur GitHub
#   sudo deploy/install.sh access            service root preview-access, mot de passe d'accès,
#                                            pare-feu de wg0 à l'essai (retiré seul après 3 min sans confirmation)
#   sudo deploy/install.sh access-confirm    confirme le pare-feu de wg0 (aussi possible depuis la page Accès)
#   sudo deploy/install.sh access-off        retire le pare-feu de wg0 et coupe les invités (urgence)
#   sudo deploy/install.sh wg-add <nom> [admin|invite]
#                                            ajoute un appareil, écrit ~/wireguard-clients/<nom>.conf
#   sudo deploy/install.sh wg-remove <nom>   révoque un appareil sans couper les autres
#   sudo deploy/install.sh wg-list           appareils connus, rôle, dernier échange
#
# Les fichiers clients vont dans le dossier de l'utilisateur SSH : $CLIENT_USER,
# par défaut celui qui a lancé sudo, sinon root.
#
# Adresse publique donnée aux appareils WireGuard : PREVIEW_ENDPOINT=<nom ou IP>
# si elle ne se devine pas (VPS derrière un NAT). Gardée dans /etc/preview/endpoint.
set -euo pipefail

WG_IF=wg0
WG_DIR=/etc/wireguard
WG_CONF=$WG_DIR/$WG_IF.conf
WG_NET=10.77.0
WG_PORT=51820
ENDPOINT_FILE=/etc/preview/endpoint
CLIENT_USER=${CLIENT_USER:-${SUDO_USER:-root}}
DEV_USER=dev
GO_VERSION=1.27.5
# Binaires lancés par systemd : à root, pour qu'un process de dev ne puisse pas
# les remplacer (et lire au passage le mot de passe tapé dans l'interface).
DAEMON_BIN=/usr/local/lib/preview/preview
ACCESS_BIN=/usr/local/sbin/preview-access
ACCESS_UNIT=/etc/systemd/system/preview-access.service
REPO=$(cd "$(dirname "$(readlink -f "$0")")/.." && pwd)
# Version publiée : binaires déjà compilés, pas de sources.
RELEASE=0
if [ -x "$REPO/bin/preview" ] && [ -x "$REPO/bin/preview-access" ] && [ ! -f "$REPO/go.mod" ]; then RELEASE=1; fi

die() { echo "erreur : $*" >&2; exit 1; }

# apt_install : installe des paquets Debian sans noyer l'écran ; le détail va
# dans /var/log/preview-install-apt.log, et s'affiche si apt échoue.
APT_LOG=/var/log/preview-install-apt.log
apt_install() {
  local pkgs="$*"
  echo "paquets : $pkgs"
  if ! { [ -n "${APT_UPDATED:-}" ] || apt-get update -q; } >>"$APT_LOG" 2>&1 ||
     ! DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends -o Dpkg::Use-Pty=0 "$@" >>"$APT_LOG" 2>&1; then
    tail -n 20 "$APT_LOG" >&2
    die "apt-get a échoué ($APT_LOG)"
  fi
  APT_UPDATED=1
}

[ "$(id -u)" -eq 0 ] || die "à lancer avec sudo"

valid_name() {
  [[ ${1:-} =~ ^[a-z0-9][a-z0-9-]{0,30}$ ]] || die "nom d'appareil invalide : '${1:-}' (a-z, 0-9, -)"
}

client_dir() {
  local home
  home=$(getent passwd "$CLIENT_USER" | cut -d: -f6)
  [ -n "$home" ] || die "utilisateur inconnu : $CLIENT_USER"
  echo "$home/wireguard-clients"
}

server_pubkey() {
  sed -n 's/^PrivateKey = //p' "$WG_CONF" | wg pubkey
}

has_peer() {
  grep -qx "# BEGIN peer $1" "$WG_CONF"
}

wg_up() {
  wg show "$WG_IF" >/dev/null 2>&1
}

dev_home() { getent passwd "$DEV_USER" | cut -d: -f6; }

# as_dev lance une commande en tant que dev, avec son environnement de session.
as_dev() {
  local uid home
  uid=$(id -u "$DEV_USER")
  home=$(dev_home)
  (cd "$home" && runuser -u "$DEV_USER" -- env HOME="$home" USER="$DEV_USER" XDG_RUNTIME_DIR="/run/user/$uid" \
    PATH="$home/.local/go/bin:$home/.local/node/bin:$home/.local/bin:/usr/local/bin:/usr/bin:/bin" "$@")
}

# endpoint : l'adresse publique du VPS, celle que les appareils WireGuard
# appellent. Dans l'ordre : PREVIEW_ENDPOINT, celle déjà choisie, celle du
# service d'accès d'une installation plus ancienne, l'IP publique de la route
# par défaut. Gardée une fois trouvée : elle ne change plus d'elle-même.
endpoint() {
  local e=${PREVIEW_ENDPOINT:-}
  if [ -z "$e" ] && [ -s "$ENDPOINT_FILE" ]; then cat "$ENDPOINT_FILE"; return; fi
  [ -n "$e" ] || e=$(sed -n 's/.* --endpoint \([^ ]*\):[0-9]* .*/\1/p' "$ACCESS_UNIT" 2>/dev/null || true)
  if [ -z "$e" ]; then
    e=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p')
    case "$e" in 10.*|192.168.*|172.1[6-9].*|172.2[0-9].*|172.3[01].*|100.6[4-9].*|100.[7-9][0-9].*|100.1[01][0-9].*|100.12[0-7].*|"")
      die "adresse publique introuvable (VPS derrière un NAT ?) : relance avec PREVIEW_ENDPOINT=<nom ou IP publique>" ;;
    esac
  fi
  [[ $e =~ ^[A-Za-z0-9.-]{1,253}$ ]] || die "adresse publique invalide : '$e'"
  if [ "$(cat "$ENDPOINT_FILE" 2>/dev/null)" != "$e" ]; then
    install -d -m 700 "$(dirname "$ENDPOINT_FILE")"
    printf '%s\n' "$e" > "$ENDPOINT_FILE"
    chmod 644 "$ENDPOINT_FILE"
  fi
  echo "$e"
}

# dev_session : le gestionnaire systemd de dev, qui tourne sans session ouverte
# (linger) : les previews (systemd-run --user) survivent à la déconnexion et
# redémarrent avec le VPS. Podman sans root et systemd-run --user ont besoin de
# /run/user/<uid> et du bus D-Bus de session, absent par défaut sur Debian.
dev_session() {
  need_dev
  local uid i
  uid=$(id -u "$DEV_USER")
  if ! dpkg-query -W -f='${Status}' dbus-user-session 2>/dev/null | grep -q "ok installed"; then
    apt_install dbus-user-session
  fi
  loginctl enable-linger "$DEV_USER"
  for i in $(seq 1 50); do
    [ -d "/run/user/$uid/systemd" ] && break
    sleep 0.2
  done
  # Démarre le socket du bus si le gestionnaire de dev tournait avant l'installation du paquet.
  runuser -u "$DEV_USER" -- env XDG_RUNTIME_DIR="/run/user/$uid" systemctl --user start dbus.socket || true
  for i in $(seq 1 50); do
    [ -S "/run/user/$uid/bus" ] && break
    sleep 0.2
  done
  [ -S "/run/user/$uid/bus" ] || die "le bus utilisateur de $DEV_USER n'est pas disponible"
}

need_dev() { id "$DEV_USER" >/dev/null 2>&1 || die "l'utilisateur $DEV_USER n'existe pas : lance d'abord wg-setup"; }

cmd_wg_setup() {
  apt_install wireguard-tools qrencode git

  # Utilisateur des previews, sans sudo ni groupe docker.
  if ! id "$DEV_USER" >/dev/null 2>&1; then
    useradd --create-home --shell /bin/bash "$DEV_USER"
    echo "utilisateur $DEV_USER créé"
  fi

  install -d -m 700 "$WG_DIR"
  if [ ! -f "$WG_CONF" ]; then
    local key
    key=$(wg genkey)
    (umask 077; cat > "$WG_CONF" <<EOF
# Géré par preview/deploy/install.sh. Pas de routage ni de NAT :
# le VPN sert seulement à joindre le VPS.
[Interface]
Address = $WG_NET.1/24
ListenPort = $WG_PORT
PrivateKey = $key
EOF
    )
    echo "$WG_CONF créé"
  fi
  chmod 600 "$WG_CONF"

  # Pare-feu local : rien d'actif aujourd'hui. S'il y en avait un, l'ouvrir ici.
  if command -v ufw >/dev/null && ufw status | grep -q "Status: active"; then
    ufw allow "$WG_PORT/udp"
  fi

  systemctl enable --now "wg-quick@$WG_IF"
  echo "wg0 actif : $WG_NET.1, port $WG_PORT/udp, clé publique $(server_pubkey)"
  echo "adresse publique donnée aux appareils : $(endpoint)"
}

wg_add_direct() {
  local name=${1:-}
  valid_name "$name"
  [ -f "$WG_CONF" ] || die "lance d'abord wg-setup"
  if has_peer "$name"; then
    echo "l'appareil $name existe déjà : rien à faire (wg-remove $name pour le recréer)"
    return 0
  fi

  local ip="" n
  for n in $(seq 2 254); do
    if ! grep -qx "AllowedIPs = $WG_NET.$n/32" "$WG_CONF"; then ip=$WG_NET.$n; break; fi
  done
  [ -n "$ip" ] || die "plus d'adresse libre dans $WG_NET.0/24"

  local priv pub psk spub ep
  ep=$(endpoint)
  priv=$(wg genkey)
  pub=$(wg pubkey <<<"$priv")
  psk=$(wg genpsk)
  spub=$(server_pubkey)

  # Fichier client d'abord : si l'écriture échoue, le serveur n'est pas modifié.
  local dir group
  dir=$(client_dir)
  group=$(id -gn "$CLIENT_USER")
  install -d -m 700 -o "$CLIENT_USER" -g "$group" "$dir"
  (umask 077; cat > "$dir/$name.conf" <<EOF
[Interface]
PrivateKey = $priv
Address = $ip/32

[Peer]
PublicKey = $spub
PresharedKey = $psk
Endpoint = $ep:$WG_PORT
AllowedIPs = $WG_NET.1/32
PersistentKeepalive = 25
EOF
  )
  chown "$CLIENT_USER:$group" "$dir/$name.conf"
  chmod 600 "$dir/$name.conf"

  cat >> "$WG_CONF" <<EOF

# BEGIN peer $name
[Peer]
PublicKey = $pub
PresharedKey = $psk
AllowedIPs = $ip/32
# END peer $name
EOF

  # À chaud, sans redémarrer l'interface.
  if wg_up; then
    wg set "$WG_IF" peer "$pub" preshared-key <(echo "$psk") allowed-ips "$ip/32"
  fi
  echo "appareil $name ajouté : $ip, fichier $dir/$name.conf"
}

wg_remove_direct() {
  local name=${1:-}
  valid_name "$name"
  [ -f "$WG_CONF" ] || die "WireGuard n'est pas installé"
  has_peer "$name" || die "appareil inconnu : $name"

  local pub tmp
  pub=$(sed -n "/^# BEGIN peer $name\$/,/^# END peer $name\$/s/^PublicKey = //p" "$WG_CONF")
  if [ -n "$pub" ] && wg_up; then
    wg set "$WG_IF" peer "$pub" remove
  fi
  tmp=$(mktemp "$WG_DIR/.$WG_IF.XXXXXX")
  sed "/^# BEGIN peer $name\$/,/^# END peer $name\$/d" "$WG_CONF" | cat -s > "$tmp"
  chmod 600 "$tmp"
  mv "$tmp" "$WG_CONF"
  rm -f "$(client_dir)/$name.conf"
  echo "appareil $name retiré"
}

wg_list_direct() {
  [ -f "$WG_CONF" ] || die "WireGuard n'est pas installé"
  local name pub ip hs
  while read -r name; do
    pub=$(sed -n "/^# BEGIN peer $name\$/,/^# END peer $name\$/s/^PublicKey = //p" "$WG_CONF")
    ip=$(sed -n "/^# BEGIN peer $name\$/,/^# END peer $name\$/s/^AllowedIPs = //p" "$WG_CONF")
    hs=$(wg show "$WG_IF" latest-handshakes 2>/dev/null | awk -v k="$pub" '$1==k {print $2}')
    if [ -z "$hs" ] || [ "$hs" = 0 ]; then hs="jamais"; else hs="il y a $(( $(date +%s) - hs )) s"; fi
    printf "%-12s %-15s dernier échange : %s\n" "$name" "$ip" "$hs"
  done < <(sed -n 's/^# BEGIN peer //p' "$WG_CONF")
}

# access_on : le service d'accès gère wg0 ; plus rien ne doit écrire wg0.conf à côté.
access_on() { [ -f /var/lib/preview-access/state.json ]; }
access_ready() {
  systemctl is-active --quiet preview-access.service || die "preview-access.service est arrêté : systemctl start preview-access"
}

cmd_wg_add() {
  local name=${1:-} role=${2:-admin}
  valid_name "$name"
  case "$role" in admin|invite) ;; *) die "rôle invalide : $role (admin ou invite)" ;; esac
  if ! access_on; then
    [ "$role" = admin ] || die "un invité demande le service d'accès et son pare-feu : lance d'abord access"
    wg_add_direct "$name"; return
  fi
  access_ready
  local dir group conf
  dir=$(client_dir)
  group=$(id -gn "$CLIENT_USER")
  install -d -m 700 -o "$CLIENT_USER" -g "$group" "$dir"
  # La clé privée ne passe que par ce fichier, en 600 dès sa création.
  conf=$(umask 077; mktemp "$dir/.$name.XXXXXX")
  if ! "$ACCESS_BIN" add "$name" --role "$role" > "$conf"; then rm -f "$conf"; die "création refusée"; fi
  chown "$CLIENT_USER:$group" "$conf"
  mv "$conf" "$dir/$name.conf"
  echo "fichier $dir/$name.conf"
}

cmd_wg_remove() {
  local name=${1:-}
  valid_name "$name"
  if ! access_on; then wg_remove_direct "$name"; return; fi
  access_ready
  "$ACCESS_BIN" revoke "$name"
  rm -f "$(client_dir)/$name.conf"
  echo "appareil $name révoqué"
}

cmd_wg_list() {
  if ! access_on; then wg_list_direct; return; fi
  access_ready
  "$ACCESS_BIN" list
}

# access-deps : nft, pour le pare-feu de wg0. Le service nftables de Debian
# n'est pas activé : son fichier commence par « flush ruleset ».
cmd_access_deps() {
  if ! command -v nft >/dev/null; then
    apt_install nftables
  fi
  if systemctl is-enabled --quiet nftables.service 2>/dev/null; then
    echo "attention : nftables.service est activé ; son « flush ruleset » au démarrage retirerait le pare-feu de wg0 jusqu'au lancement de preview-access"
  fi
  nft --version
}

# access : le service root qui seul modifie wg0, wg0.conf et le pare-feu de wg0.
# Ne coupe jamais l'accès en cours : SSH par l'IP publique n'est pas filtré, et
# le pare-feu est posé à l'essai, retiré tout seul sans confirmation.
cmd_access() {
  need_dev
  [ -f "$WG_CONF" ] || die "lance d'abord wg-setup"
  cmd_access_deps
  cmd_build
  [ -x "$ACCESS_BIN" ] || die "$ACCESS_BIN absent"

  # Mot de passe d'accès : son propre hash, lisible par root seul. Celui de
  # l'interface (~dev/.config/preview) ne compte pas : dev peut le réécrire.
  if [ ! -s /etc/preview/access-password ]; then
    [ -t 0 ] || die "à lancer dans un terminal : le mot de passe d'accès se tape au clavier"
    echo "Mot de passe d'accès : demandé à chaque changement dans la page Accès."
    echo "Tu peux reprendre celui de l'interface."
    install -d -m 700 /etc/preview
    "$ACCESS_BIN" set-password
  fi

  # Copie de wg0.conf avant que le service ne le gère, une seule fois.
  [ -f "$WG_CONF.avant-preview-access" ] || install -m 600 "$WG_CONF" "$WG_CONF.avant-preview-access"

  local tmp uid ep
  uid=$(id -u "$DEV_USER")
  ep=$(endpoint)
  tmp=$(mktemp)
  cat > "$tmp" <<EOF
# Géré par preview/deploy/install.sh
[Unit]
Description=preview : accès WireGuard (service root)
# Avant wg0 au démarrage : le pare-feu est posé avant que le premier invité arrive.
Before=wg-quick@$WG_IF.service preview.service

[Service]
ExecStart=$ACCESS_BIN serve --group $DEV_USER --endpoint $ep:$WG_PORT --server-ip $WG_NET.1
Restart=on-failure
RestartSec=2
UMask=0077
RuntimeDirectory=preview-access
RuntimeDirectoryMode=0750
StateDirectory=preview-access
StateDirectoryMode=0700
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=$WG_DIR /etc/preview
ProtectHome=yes
PrivateTmp=yes
CapabilityBoundingSet=CAP_NET_ADMIN CAP_CHOWN CAP_FOWNER

[Install]
WantedBy=multi-user.target
EOF
  if ! cmp -s "$tmp" "$ACCESS_UNIT"; then
    install -m 644 "$tmp" "$ACCESS_UNIT"
    systemctl daemon-reload
    echo "$ACCESS_UNIT écrit"
  fi
  rm -f "$tmp"
  systemctl enable --quiet preview-access.service
  systemctl restart preview-access.service
  local i
  for i in $(seq 1 50); do [ -S /run/preview-access/sock ] && break; sleep 0.2; done
  "$ACCESS_BIN" list || { journalctl -u preview-access.service -n 20 --no-pager; die "preview-access ne répond pas"; }

  # Le daemon passe sur le binaire de root.
  cmd_daemon

  if [[ "$("$ACCESS_BIN" list | head -1)" == *": actif"* ]]; then
    echo "pare-feu de wg0 déjà confirmé"
    return 0
  fi
  "$ACCESS_BIN" arm-firewall
  cat <<EOF

Pare-feu de wg0 posé À L'ESSAI. Sans confirmation, il est retiré tout seul dans 3 minutes.
  1. Garde cette session SSH ouverte (SSH par l'IP publique n'est pas filtré).
  2. Depuis ton pc ou ton téléphone, par WireGuard, ouvre http://dev.${WG_NET//./-}-1.nip.io/#/acces
  3. Si la page s'affiche, clique « Confirmer le pare-feu » (ou : sudo $(install_cmd) access-confirm).
EOF
}

cmd_access_confirm() { access_ready; "$ACCESS_BIN" confirm-firewall; }
cmd_access_off() { access_ready; "$ACCESS_BIN" firewall-off; }

cmd_daemon() {
  id "$DEV_USER" >/dev/null 2>&1 || die "l'utilisateur $DEV_USER n'existe pas : lance d'abord wg-setup"
  local uid home bin unit=/etc/systemd/system/preview.service tmp
  uid=$(id -u "$DEV_USER")
  home=$(getent passwd "$DEV_USER" | cut -d: -f6)
  bin=$DAEMON_BIN
  [ -x "$bin" ] || die "$bin absent : lance d'abord build"

  dev_session

  tmp=$(mktemp)
  cat > "$tmp" <<EOF
# Géré par preview/deploy/install.sh
[Unit]
Description=preview daemon
# Le proxy écoute sur l'IP WireGuard : wg0 doit être monté avant.
After=network-online.target user@$uid.service wg-quick@$WG_IF.service
Wants=network-online.target user@$uid.service wg-quick@$WG_IF.service

[Service]
User=$DEV_USER
Group=$DEV_USER
Environment=XDG_RUNTIME_DIR=/run/user/$uid
Environment=DBUS_SESSION_BUS_ADDRESS=unix:path=/run/user/$uid/bus
ExecStart=$bin daemon
Restart=on-failure
RestartSec=2
# Écouter sur le port 80 sans root, et rien d'autre.
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=full
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
EOF
  local changed=0
  if ! cmp -s "$tmp" "$unit"; then
    install -m 644 "$tmp" "$unit"
    systemctl daemon-reload
    echo "$unit écrit"
    changed=1
  fi
  rm -f "$tmp"
  systemctl enable --quiet preview.service
  if [ $changed = 1 ] || ! systemctl is-active --quiet preview.service; then
    systemctl restart preview.service
  fi
  sleep 1
  systemctl is-active preview.service >/dev/null || { journalctl -u preview.service -n 20 --no-pager; die "preview.service ne démarre pas"; }
  echo "preview.service actif (socket /run/user/$uid/preview.sock)"
}

cmd_podman() {
  need_dev
  # Podman sans root. dev n'entre dans aucun groupe docker ou podman.
  apt_install podman crun passt uidmap catatonit
  dev_session
  # Plages d'UID et de GID pour les conteneurs de dev.
  grep -q "^$DEV_USER:" /etc/subuid || die "pas de plage subuid pour $DEV_USER"
  grep -q "^$DEV_USER:" /etc/subgid || die "pas de plage subgid pour $DEV_USER"
  # migrate arrête les conteneurs en cours : seulement à la première installation.
  local marker
  marker="$(dev_home)/.local/share/containers/.preview-migrated"
  if [ ! -f "$marker" ]; then
    as_dev podman system migrate
    as_dev sh -c "mkdir -p \"\$(dirname '$marker')\" && touch '$marker'"
  fi
  as_dev podman info --format "podman {{.Version.Version}}, cgroups {{.Host.CgroupsVersion}}, stockage {{.Store.GraphDriverName}}, réseau {{.Host.NetworkBackend}}, rootless {{.Host.Security.Rootless}}"
}

cmd_go() {
  need_dev
  if [ $RELEASE = 1 ]; then echo "version publiée : binaires déjà compilés, Go inutile"; return 0; fi
  local home goroot arch file sum
  home=$(dev_home)
  goroot=$home/.local/go
  if [ -x "$goroot/bin/go" ] && as_dev "$goroot/bin/go" version | grep -q "go$GO_VERSION "; then
    echo "Go $GO_VERSION déjà installé"
    return 0
  fi
  case "$(dpkg --print-architecture)" in
    arm64) arch=arm64 ;;
    amd64) arch=amd64 ;;
    *) die "architecture non prise en charge : $(dpkg --print-architecture)" ;;
  esac
  file=go$GO_VERSION.linux-$arch.tar.gz
  sum=$(curl -fsS 'https://go.dev/dl/?mode=json&include=all' | python3 -I -c \
    "import json,sys; print(next(f['sha256'] for r in json.load(sys.stdin) for f in r['files'] if f['filename']=='$file'))") \
    || die "somme SHA-256 de $file introuvable"
  as_dev sh -c "set -e; mkdir -p ~/.cache/dl ~/.local; cd ~/.cache/dl
    curl -fsSLo '$file' 'https://go.dev/dl/$file'
    echo '$sum  $file' | sha256sum -c --quiet -
    rm -rf ~/.local/go.new && mkdir ~/.local/go.new && tar -C ~/.local/go.new --strip-components=1 -xzf '$file'
    rm -rf ~/.local/go && mv ~/.local/go.new ~/.local/go && rm '$file'"
  echo "Go $GO_VERSION installé dans $goroot"
}

# build compile le dépôt en tant que dev, puis installe les binaires lancés
# par systemd en root : dev ne peut plus les remplacer. Le dépôt, lui,
# appartient à dev : on montre ce qui est compilé. Un service n'est relancé
# que si son binaire a changé ; les previews continuent de tourner.
cmd_build() {
  need_dev
  local out home
  home=$(dev_home)
  out=$home/.cache/preview-build
  if [ $RELEASE = 1 ]; then
    out=$REPO/bin
    echo "version publiée $(cat "$REPO/VERSION" 2>/dev/null || echo '?')"
    as_dev mkdir -p "$home/.local/bin"
  else
  [ "$(stat -c %U "$REPO")" = "$DEV_USER" ] || die "$REPO doit appartenir à $DEV_USER"
  echo "compilation de $(as_dev git -C "$REPO" log -1 --format='%h %s' 2>/dev/null || echo '?')"
  if [ -n "$(as_dev git -C "$REPO" status --porcelain --untracked-files=no 2>/dev/null)" ]; then
    echo "attention : modifications non commitées dans $REPO, compilées aussi :"
    as_dev git -C "$REPO" status --short --untracked-files=no | sed 's/^/  /'
  fi
  as_dev sh -c "set -e; cd '$REPO'; mkdir -p '$out' ~/.local/bin
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o '$out/preview' ./cmd/preview
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o '$out/preview-access' ./cmd/preview-access"
  fi
  # CLI de dev : une copie, que dev peut remplacer sans effet sur les services.
  local changed=""
  if ! cmp -s "$out/preview" "$home/.local/bin/preview"; then
    as_dev install -m 755 "$out/preview" "$home/.local/bin/preview"
    changed=" cli"
  fi
  install -d -m 755 "$(dirname "$DAEMON_BIN")"
  if ! cmp -s "$out/preview" "$DAEMON_BIN"; then
    install -o root -g root -m 755 "$out/preview" "$DAEMON_BIN"
    changed="$changed preview"
  fi
  if ! cmp -s "$out/preview-access" "$ACCESS_BIN"; then
    install -o root -g root -m 755 "$out/preview-access" "$ACCESS_BIN"
    changed="$changed preview-access"
  fi
  if [ -z "$changed" ]; then
    echo "binaires déjà à jour"
    return 0
  fi
  echo "installé :$changed ($DAEMON_BIN, $ACCESS_BIN, à root)"
  case "$changed" in *preview-access*)
    if systemctl is-active --quiet preview-access.service; then
      systemctl restart preview-access.service
      echo "preview-access.service relancé (pare-feu et accès inchangés)"
    fi ;;
  esac
  case " $changed " in *" preview "*|*" cli "*)
    # Avant access, le service tourne encore depuis la copie de dev.
    if systemctl is-active --quiet preview.service; then
      systemctl restart preview.service
      echo "preview.service relancé (les previews continuent de tourner)"
    fi ;;
  esac
}

cmd_config() {
  need_dev
  local cfg
  cfg="$(dev_home)/.config/preview/config.yml"
  if [ -f "$cfg" ]; then
    echo "$cfg existe déjà : inchangé"
    return 0
  fi
  as_dev sh -c "mkdir -p ~/.config/preview && chmod 700 ~/.config/preview && cat > '$cfg'" <<EOF
# Configuration du daemon preview.
mode: wireguard               # local, wireguard (domain : plus tard)
listen_ip: $WG_NET.1          # le proxy n'écoute que sur l'IP WireGuard
http_port: 80
base_domain: ${WG_NET//./-}-1.nip.io
addressing: host              # port si le réseau refuse nip.io : http://$WG_NET.1:<port>
allow_net: $WG_NET.0/24
ui_port: 4000
# Limites communes à toutes les previews (le reste sert à SSH, au daemon, aux agents)
# cpu_total: 6                # cœurs ; par défaut, cœurs de la machine moins 2
# memory_total: 24G
# tasks_total: 8192
# Nettoyage quotidien : report (simulation, dans le journal), on (supprime), off
# cleanup: report
# cleanup_builds_days: 14
# cleanup_images_days: 30
# cleanup_worktrees_days: 7
EOF
  echo "$cfg écrit"
}

# shell : tmux, pour le shell de l'interface. Rien d'autre : le shell tourne
# avec l'utilisateur dev, sans sudo, dans une unité systemd de dev.
cmd_shell() {
  if ! command -v tmux >/dev/null; then
    apt_install tmux
    # Le daemon ne cherche tmux qu'au démarrage ; les previews continuent de tourner.
    if systemctl is-active --quiet preview.service; then systemctl restart preview.service; echo "preview.service relancé pour le shell"; fi
  fi
  tmux -V
}

# github : la CLI GitHub, depuis les dépôts Debian (pas de dépôt tiers).
# Facultatif, hors de all. La connexion (gh auth login) se fait ensuite en
# tant que dev, par l'utilisateur lui-même : le jeton reste dans
# ~/.config/gh de dev, lisible par tout ce qui tourne en dev, agents compris.
cmd_github() {
  if ! command -v gh >/dev/null; then
    apt_install gh
  fi
  gh --version | head -1
}

# playwright : le navigateur vient de Debian (mises à jour de sécurité par
# apt) ; Playwright lui-même est installé en tant que dev, en version fixée.
cmd_playwright() {
  need_dev
  local pkgs="chromium-headless-shell fonts-liberation fonts-noto-color-emoji" missing="" p dir
  # node et npm : ceux de dev s'il en a un (~/.local/node), sinon ceux de Debian.
  as_dev sh -c 'command -v node && command -v npm' >/dev/null 2>&1 || pkgs="$pkgs nodejs npm"
  for p in $pkgs; do dpkg -s "$p" >/dev/null 2>&1 || missing="$missing $p"; done
  if [ -n "$missing" ]; then
    # shellcheck disable=SC2086
    apt_install $missing
  else
    echo "Chromium déjà installé"
  fi
  dir="$(dev_home)/.local/share/preview/playwright"
  as_dev mkdir -p "$dir"
  if ! as_dev cmp -s "$REPO/deploy/playwright/package.json" "$dir/package.json" || [ ! -d "$dir/node_modules/playwright-core" ]; then
    as_dev cp "$REPO/deploy/playwright/package.json" "$dir/package.json"
    as_dev sh -c "cd '$dir' && npm install --no-audit --no-fund --omit=dev --ignore-scripts --loglevel=error"
  fi
  echo "Playwright $(as_dev sh -c "cd '$dir' && node -p 'require(\"playwright-core/package.json\").version'"), $(chromium-headless-shell --version 2>/dev/null || echo 'chromium ?')"
}

# cloudflared vient du dépôt apt de Cloudflare : les mises à jour de sécurité
# passent par apt. La clé est vérifiée par son empreinte avant d'être installée.
# Aucun service n'est installé : preview lance un tunnel par partage, qui se
# connecte vers l'extérieur. Aucun port n'est ouvert.
CF_KEY_URL=https://pkg.cloudflare.com/cloudflare-main.gpg
CF_KEY_FPR=CC94B39C77AE7342A68B89628A682D308D4E5E73
CF_KEYRING=/usr/share/keyrings/cloudflare-main.gpg
CF_SOURCES=/etc/apt/sources.list.d/cloudflared.sources
cmd_cloudflared() {
  local tmp gh fpr
  if [ ! -s "$CF_KEYRING" ]; then
    tmp=$(mktemp -d)
    gh="$tmp/gnupg"; install -d -m 700 "$gh"
    curl -fsSL --proto '=https' "$CF_KEY_URL" -o "$tmp/key"
    fpr=$(GNUPGHOME="$gh" gpg --batch --with-colons --show-keys "$tmp/key" | awk -F: '$1=="fpr"{print $10; exit}')
    if [ "$fpr" != "$CF_KEY_FPR" ]; then rm -rf "$tmp"; die "empreinte de la clé Cloudflare inattendue : $fpr"; fi
    GNUPGHOME="$gh" gpg --batch --dearmor < "$tmp/key" > "$tmp/keyring" 2>/dev/null || cp "$tmp/key" "$tmp/keyring"
    install -m 644 "$tmp/keyring" "$CF_KEYRING"
    rm -rf "$tmp"
    echo "clé Cloudflare installée ($CF_KEY_FPR)"
  fi
  tmp=$(mktemp)
  printf 'Types: deb\nURIs: https://pkg.cloudflare.com/cloudflared\nSuites: any\nComponents: main\nSigned-By: %s\n' "$CF_KEYRING" > "$tmp"
  if ! cmp -s "$tmp" "$CF_SOURCES"; then install -m 644 "$tmp" "$CF_SOURCES"; echo "dépôt ajouté : $CF_SOURCES"; fi
  rm -f "$tmp"
  if ! dpkg -s cloudflared >/dev/null 2>&1; then
    APT_UPDATED="" apt_install cloudflared
  fi
  # Un Quick Tunnel refuse de démarrer si une config globale existe ; preview n'en veut pas.
  [ ! -e /etc/cloudflared/config.yml ] || echo "attention : /etc/cloudflared/config.yml existe, les Quick Tunnels le refuseront"
  echo "$(cloudflared --version 2>/dev/null | head -1)"
}

# harden coupe LLMNR et mDNS : systemd-resolved les écoute sur toutes les
# interfaces, IP publique comprise (port 5355).
cmd_harden() {
  local f=/etc/systemd/resolved.conf.d/preview.conf tmp
  tmp=$(mktemp)
  printf '# Géré par preview/deploy/install.sh\n[Resolve]\nLLMNR=no\nMulticastDNS=no\n' > "$tmp"
  if cmp -s "$tmp" "$f"; then
    rm -f "$tmp"
    echo "LLMNR et mDNS déjà coupés"
    return 0
  fi
  install -d /etc/systemd/resolved.conf.d
  install -m 644 "$tmp" "$f"
  rm -f "$tmp"
  systemctl restart systemd-resolved
  echo "LLMNR et mDNS coupés ($f)"
}

# check vérifie l'installation sans rien modifier. Code de sortie non nul au moindre problème.
cmd_check() {
  local bad=0 uid
  ok() { printf '  ok      %s\n' "$*"; }
  ko() { printf '  ÉCHEC   %s\n' "$*"; bad=1; }
  uid=$(id -u "$DEV_USER" 2>/dev/null) || { ko "utilisateur $DEV_USER absent"; return 1; }
  echo "Services"
  for u in "wg-quick@$WG_IF" preview; do
    if systemctl is-active --quiet "$u"; then ok "$u actif"; else ko "$u inactif"; fi
    systemctl is-enabled --quiet "$u" && ok "$u lancé au démarrage" || ko "$u pas lancé au démarrage"
  done
  # systemd-resolved n'est pas sur toutes les images Debian : vérifié s'il est là.
  if systemctl list-unit-files systemd-resolved.service >/dev/null 2>&1; then
    systemctl is-active --quiet systemd-resolved && ok "systemd-resolved actif" || ko "systemd-resolved installé mais inactif"
  fi
  [ "$(loginctl show-user "$DEV_USER" -p Linger --value 2>/dev/null)" = yes ] && ok "linger pour $DEV_USER" || ko "linger absent pour $DEV_USER"
  id -nG "$DEV_USER" | grep -qwE 'sudo|docker|podman|wheel|adm' && ko "$DEV_USER est dans un groupe privilégié" || ok "$DEV_USER sans groupe privilégié"

  echo "Réseau"
  ip -4 addr show "$WG_IF" 2>/dev/null | grep -q "inet $WG_NET.1/24" && ok "$WG_IF en $WG_NET.1/24" || ko "$WG_IF sans $WG_NET.1/24"
  [ "$(sysctl -n net.ipv4.ip_forward)" = 0 ] && ok "routage IPv4 désactivé" || ko "routage IPv4 activé"
  ss -tlnH "( sport = :80 )" | grep -q "$WG_NET.1:80" && ok "proxy sur $WG_NET.1:80" || ko "proxy absent de $WG_NET.1:80"
  # Tout ce qui écoute ailleurs que sur localhost ou l'IP WireGuard.
  local public
  public=$(ss -tulnH | awk '{print $1, $5}' | grep -vE " (127\.|\[::1\]|$WG_NET\.1:|\[fe80)" |
    grep -vE "^tcp .*:22$|^udp .*:$WG_PORT$|^udp .*:68$" | sort -u || true)
  # LLMNR (5355, systemd-resolved) est laissé actif par choix : le groupe de
  # sécurité Scaleway doit le bloquer. harden le coupe.
  if echo "$public" | grep -q ":5355$"; then
    printf '  ATTENTION LLMNR écoute sur les IP publiques (5355) : le groupe de sécurité doit le bloquer, ou lance harden\n'
    public=$(echo "$public" | grep -v ":5355$" || true)
  fi
  if [ -z "$public" ]; then ok "rien d'autre que SSH (22/tcp) et WireGuard ($WG_PORT/udp) sur les IP publiques"
  else ko "écoute aussi sur les IP publiques : $(echo "$public" | tr '\n' ' ')"; fi

  echo "Accès"
  if systemctl cat preview.service 2>/dev/null | grep -q "ExecStart=$DAEMON_BIN "; then
    [ "$(stat -c %U "$DAEMON_BIN")" = root ] && ok "daemon lancé depuis $DAEMON_BIN, à root" || ko "$DAEMON_BIN n'appartient pas à root"
  else
    ko "le daemon tourne depuis un binaire que dev peut remplacer : lance access (ou daemon)"
  fi
  if [ -f "$ACCESS_UNIT" ]; then
    systemctl is-active --quiet preview-access && ok "preview-access actif" || ko "preview-access inactif"
    systemctl is-enabled --quiet preview-access && ok "preview-access lancé au démarrage" || ko "preview-access pas lancé au démarrage"
    [ "$(stat -c %a /etc/preview/access-password 2>/dev/null)" = 600 ] && ok "mot de passe d'accès défini (root seul)" || ko "mot de passe d'accès absent"
    local fw
    fw=$("$ACCESS_BIN" list 2>/dev/null | head -1 || true)
    case "$fw" in
      *": actif"*) ok "$fw" ;;
      *"en attente"*) printf '  ATTENTION %s : confirme-le\n' "$fw" ;;
      *) ko "${fw:-pare-feu de wg0 : inconnu} : les invités sont coupés" ;;
    esac
    nft list table inet preview_access >/dev/null 2>&1 && ok "table nftables preview_access posée" || ko "table nftables preview_access absente"
  else
    printf '  info    %s\n' "service d'accès non installé : lance access pour la page Accès et les invités"
  fi

  echo "Shell"
  if command -v tmux >/dev/null; then
    ok "$(tmux -V)"
    [ "$(as_dev systemctl --user is-active preview-shell.service 2>/dev/null)" = active ] &&
      ok "serveur tmux du shell actif (preview-shell.service, hors du daemon)" || ko "preview-shell.service inactif : relance preview"
  else
    printf '  info    %s\n' "tmux absent : lance shell pour le shell de l'interface"
  fi
  sudo -l -U "$DEV_USER" 2>/dev/null | grep -q "may run" && ko "$DEV_USER a des droits sudo : le shell de l'interface les aurait" || ok "$DEV_USER sans sudo"

  echo "Partage"
  command -v cloudflared >/dev/null && ok "$(cloudflared --version 2>/dev/null | head -1)" || ko "cloudflared absent : lance cloudflared"
  systemctl list-unit-files cloudflared.service >/dev/null 2>&1 && systemctl is-enabled --quiet cloudflared 2>/dev/null &&
    ko "un service cloudflared global est actif : preview lance ses propres tunnels" || ok "aucun tunnel global : un tunnel par partage"
  [ ! -e /etc/cloudflared/config.yml ] && ok "pas de /etc/cloudflared/config.yml" || ko "/etc/cloudflared/config.yml existe : les Quick Tunnels le refusent"

  echo "Daemon"
  local code
  code=$(curl -s -o /dev/null -w '%{http_code}' -m 3 -H "Host: 127.0.0.1:4000" http://127.0.0.1:4000/ || true)
  [ "$code" = 200 ] && ok "interface web répond sur 127.0.0.1:4000" || ko "interface web : HTTP $code"
  [ -f "$(dev_home)/.config/preview/ui-password" ] && ok "mot de passe de l'interface défini" || ko "pas de mot de passe : lance preview password"
  as_dev preview ls >/dev/null 2>&1 && ok "preview ls répond" || ko "preview ls ne répond pas"
  as_dev preview ls 2>/dev/null | sed 's/^/          /'
  [ $bad = 0 ] && echo "Tout est en ordre." || echo "Des vérifications ont échoué."
  return $bad
}

# install_cmd : comment relancer ce script, selon l'installation.
install_cmd() {
  if [ "$(readlink -f /usr/local/sbin/preview-install 2>/dev/null)" = "$REPO/deploy/install.sh" ]; then echo preview-install
  else echo "$REPO/deploy/install.sh"; fi
}

# ask : une question au clavier, avec une réponse par défaut.
ask() {
  local q=$1 def=${2:-} r
  read -r -p "$q${def:+ [$def]} " r || true
  echo "${r:-$def}"
}

# setup : l'installation guidée, de bout en bout. Relançable : ce qui est déjà
# fait (mots de passe, appareils, pare-feu confirmé) n'est pas redemandé.
cmd_setup() {
  [ -t 0 ] && [ -t 1 ] || die "setup pose des questions : lance-le dans un terminal (ou utilise all)"
  local ep
  ep=$(endpoint)
  cat <<EOF
preview va installer, sur ce serveur :
  - WireGuard (wg0, $WG_NET.1/24, $WG_PORT/udp) et l'utilisateur $DEV_USER, sans sudo
  - Podman sans root, Chromium et Playwright, tmux, cloudflared (dépôt apt de Cloudflare)
  - preview : le daemon (service preview), le service d'accès (preview-access) en root
  - un pare-feu sur wg0 seulement, à l'essai : retiré tout seul s'il n'est pas confirmé
Rien n'écoute sur l'IP publique, sauf SSH et WireGuard. SSH n'est jamais filtré.
Adresse publique donnée aux appareils : $ep (PREVIEW_ENDPOINT pour la changer).
Pense à ouvrir $WG_PORT/udp dans le pare-feu de ton hébergeur s'il en a un.
EOF
  case "$(ask "Continuer ? (o/n)" o)" in o|O|oui|y|yes) ;; *) die "annulé" ;; esac

  install_steps

  echo "== Mot de passe de l'interface"
  if [ -f "$(dev_home)/.config/preview/ui-password" ]; then echo "déjà choisi"
  else as_dev "$(dev_home)/.local/bin/preview" password; fi

  echo "== Premier appareil"
  if [ -n "$(wg show "$WG_IF" peers 2>/dev/null)" ]; then
    echo "des appareils existent déjà : rien à ajouter (preview-install wg-add <nom> pour un autre)"
  else
    local name conf pub i hs
    name=$(ask "Nom de ton premier appareil (a-z, 0-9, -) :" telephone)
    cmd_wg_add "$name" admin
    conf="$(client_dir)/$name.conf"
    echo
    echo "Importe ce QR code dans l'application WireGuard (ou copie $conf sur ton ordinateur) :"
    qrencode -t ansiutf8 < "$conf"
    echo "Puis active le tunnel. J'attends sa première connexion (Entrée pour passer)."
    pub=$(sed -n 's/^PrivateKey = //p' "$conf" | wg pubkey)
    for i in $(seq 1 300); do
      hs=$(wg show "$WG_IF" latest-handshakes | awk -v k="$pub" '$1==k {print $2}')
      if [ -n "$hs" ] && [ "$hs" != 0 ]; then echo "appareil $name connecté"; break; fi
      if read -r -t 2 _; then break; fi
    done
  fi

  echo "== Service d'accès et pare-feu de wg0"
  cmd_access
  echo "== Vérification"
  cmd_check || true
  cat <<EOF

Installé. Depuis ton appareil connecté par WireGuard :
  interface : http://dev.${WG_NET//./-}-1.nip.io/
Pour relancer ou mettre à jour : la même commande d'installation, ou sudo $(install_cmd) setup.
EOF
}

cmd_all() {
  install_steps "${1:-}"
  echo "== Vérification"; cmd_check
}

install_steps() {
  local harden=0
  [ "${1:-}" = --harden ] && harden=1
  echo "== WireGuard et utilisateur $DEV_USER"; cmd_wg_setup
  echo "== Podman";  cmd_podman
  if [ $RELEASE = 0 ]; then echo "== Go"; cmd_go; fi
  echo "== preview"; cmd_build
  echo "== Config";  cmd_config
  echo "== Shell";   cmd_shell
  echo "== Service"; cmd_daemon
  echo "== Playwright"; cmd_playwright
  echo "== cloudflared"; cmd_cloudflared
  if [ $harden = 1 ]; then echo "== LLMNR"; cmd_harden; fi
}

case "${1:-}" in
  all)       cmd_all "${2:-}" ;;
  setup)     cmd_setup ;;
  go)        cmd_go ;;
  build)     cmd_build ;;
  config)    cmd_config ;;
  harden)    cmd_harden ;;
  playwright) cmd_playwright ;;
  cloudflared) cmd_cloudflared ;;
  check)     cmd_check ;;
  daemon)    cmd_daemon ;;
  podman)    cmd_podman ;;
  wg-setup)  cmd_wg_setup ;;
  wg-add)    cmd_wg_add "${2:-}" "${3:-admin}" ;;
  access-deps) cmd_access_deps ;;
  shell)     cmd_shell ;;
  github)    cmd_github ;;
  access)    cmd_access ;;
  access-confirm) cmd_access_confirm ;;
  access-off) cmd_access_off ;;
  wg-remove) cmd_wg_remove "${2:-}" ;;
  wg-list)   cmd_wg_list ;;
  *) sed -n '2,/^set -euo/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
