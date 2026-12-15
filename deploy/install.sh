#!/usr/bin/env bash
# preview : installation du VPS. Tout ce qui demande root est ici.
# Chaque commande est relançable sans casse : elle ne refait que ce qui manque
# et ne touche ni aux clés WireGuard ni aux previews en cours.
#
#   sudo deploy/install.sh all [--harden]    tout, dans l'ordre ci-dessous, puis check
#   sudo deploy/install.sh wg-setup          utilisateur dev, WireGuard (wg0, 10.77.0.1/24, 51820/udp)
#   sudo deploy/install.sh podman            Podman sans root pour les builds artifact
#   sudo deploy/install.sh go                Go pour dev, dans ~/.local/go (somme SHA-256 vérifiée)
#   sudo deploy/install.sh build             compile preview en tant que dev, dans ~/.local/bin
#   sudo deploy/install.sh config            config du daemon par défaut, si absente
#   sudo deploy/install.sh daemon            linger pour dev et service systemd preview
#   sudo deploy/install.sh playwright        Chromium (paquet Debian) et Playwright pour preview check
#   sudo deploy/install.sh cloudflared       cloudflared (dépôt apt de Cloudflare) pour preview share
#   sudo deploy/install.sh harden            coupe LLMNR et mDNS de systemd-resolved
#   sudo deploy/install.sh check             vérifie l'installation, sans rien modifier
#   sudo deploy/install.sh wg-add <nom>      ajoute un appareil, écrit ~/wireguard-clients/<nom>.conf
#   sudo deploy/install.sh wg-remove <nom>   retire un appareil sans couper les autres
#   sudo deploy/install.sh wg-list           appareils connus et dernier échange
#
# Les fichiers clients vont dans le dossier de l'utilisateur SSH : $CLIENT_USER,
# par défaut celui qui a lancé sudo, sinon root.
set -euo pipefail

WG_IF=wg0
WG_DIR=/etc/wireguard
WG_CONF=$WG_DIR/$WG_IF.conf
WG_NET=10.77.0
WG_PORT=51820
ENDPOINT_HOST=vps.example.org
CLIENT_USER=${CLIENT_USER:-${SUDO_USER:-root}}
DEV_USER=dev
GO_VERSION=1.27.5
REPO=$(cd "$(dirname "$(readlink -f "$0")")/.." && pwd)

die() { echo "erreur : $*" >&2; exit 1; }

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

need_dev() { id "$DEV_USER" >/dev/null 2>&1 || die "l'utilisateur $DEV_USER n'existe pas : lance d'abord wg-setup"; }

cmd_wg_setup() {
  export DEBIAN_FRONTEND=noninteractive
  apt-get update -q
  apt-get install -y -q --no-install-recommends wireguard-tools qrencode git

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
}

cmd_wg_add() {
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

  local priv pub psk spub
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
Endpoint = $ENDPOINT_HOST:$WG_PORT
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

cmd_wg_remove() {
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

cmd_wg_list() {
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

cmd_daemon() {
  id "$DEV_USER" >/dev/null 2>&1 || die "l'utilisateur $DEV_USER n'existe pas : lance d'abord wg-setup"
  local uid home bin unit=/etc/systemd/system/preview.service tmp
  uid=$(id -u "$DEV_USER")
  home=$(getent passwd "$DEV_USER" | cut -d: -f6)
  bin=$home/.local/bin/preview
  [ -x "$bin" ] || die "$bin absent : lance d'abord build"

  # Le gestionnaire systemd de dev tourne sans session ouverte : les previews
  # (systemd-run --user) survivent à la déconnexion et redémarrent avec le VPS.
  # systemd-run --user a besoin du bus D-Bus de session, absent par défaut sur Debian.
  if ! dpkg-query -W -f='${Status}' dbus-user-session 2>/dev/null | grep -q "ok installed"; then
    DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends dbus-user-session
  fi
  loginctl enable-linger "$DEV_USER"
  local i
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
  DEBIAN_FRONTEND=noninteractive apt-get install -y -q --no-install-recommends \
    podman crun passt uidmap catatonit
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

# build compile le dépôt en tant que dev. Le service n'est relancé que si le
# binaire a changé ; les previews continuent de tourner pendant ce temps.
cmd_build() {
  need_dev
  local bin
  bin="$(dev_home)/.local/bin/preview"
  [ "$(stat -c %U "$REPO")" = "$DEV_USER" ] || die "$REPO doit appartenir à $DEV_USER"
  as_dev sh -c "set -e; cd '$REPO'; mkdir -p ~/.local/bin
    CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o ~/.local/bin/preview.new ./cmd/preview"
  if cmp -s "$bin.new" "$bin"; then
    rm -f "$bin.new"
    echo "preview déjà à jour"
    return 0
  fi
  mv "$bin.new" "$bin"
  echo "preview compilé : $bin"
  if systemctl is-active --quiet preview.service; then
    systemctl restart preview.service
    echo "preview.service relancé (les previews continuent de tourner)"
  fi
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

# playwright : le navigateur vient de Debian (mises à jour de sécurité par
# apt) ; Playwright lui-même est installé en tant que dev, en version fixée.
cmd_playwright() {
  need_dev
  local pkgs="chromium-headless-shell fonts-liberation fonts-noto-color-emoji" missing="" p dir
  for p in $pkgs; do dpkg -s "$p" >/dev/null 2>&1 || missing="$missing $p"; done
  if [ -n "$missing" ]; then
    apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends $missing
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
    apt-get update -qq
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends cloudflared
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
  for u in "wg-quick@$WG_IF" preview systemd-resolved; do
    if systemctl is-active --quiet "$u"; then ok "$u actif"; else ko "$u inactif"; fi
    if [ "$u" != systemd-resolved ]; then
      systemctl is-enabled --quiet "$u" && ok "$u lancé au démarrage" || ko "$u pas lancé au démarrage"
    fi
  done
  [ "$(loginctl show-user "$DEV_USER" -p Linger --value 2>/dev/null)" = yes ] && ok "linger pour $DEV_USER" || ko "linger absent pour $DEV_USER"
  id -nG "$DEV_USER" | grep -qwE 'sudo|docker|podman|wheel|adm' && ko "$DEV_USER est dans un groupe privilégié" || ok "$DEV_USER sans groupe privilégié"

  echo "Réseau"
  ip -4 addr show "$WG_IF" 2>/dev/null | grep -q "inet $WG_NET.1/24" && ok "$WG_IF en $WG_NET.1/24" || ko "$WG_IF sans $WG_NET.1/24"
  [ "$(sysctl -n net.ipv4.ip_forward)" = 0 ] && ok "routage IPv4 désactivé" || ko "routage IPv4 activé"
  ss -tlnH "( sport = :80 )" | grep -q "$WG_NET.1:80" && ok "proxy sur $WG_NET.1:80" || ko "proxy absent de $WG_NET.1:80"
  # Tout ce qui écoute ailleurs que sur localhost ou l'IP WireGuard.
  local public
  public=$(ss -tulnH | awk '{print $1, $5}' | grep -vE " (127\.|\[::1\]|$WG_NET\.1:|\[fe80)" |
    grep -vE "^tcp .*:22$|^udp .*:$WG_PORT$|^udp .*:68$" | sort -u)
  # LLMNR (5355, systemd-resolved) est laissé actif par choix : le groupe de
  # sécurité Scaleway doit le bloquer. harden le coupe.
  if echo "$public" | grep -q ":5355$"; then
    printf '  ATTENTION LLMNR écoute sur les IP publiques (5355) : le groupe de sécurité doit le bloquer, ou lance harden\n'
    public=$(echo "$public" | grep -v ":5355$" || true)
  fi
  if [ -z "$public" ]; then ok "rien d'autre que SSH (22/tcp) et WireGuard ($WG_PORT/udp) sur les IP publiques"
  else ko "écoute aussi sur les IP publiques : $(echo "$public" | tr '\n' ' ')"; fi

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

cmd_all() {
  local harden=0
  [ "${1:-}" = --harden ] && harden=1
  echo "== WireGuard et utilisateur $DEV_USER"; cmd_wg_setup
  echo "== Podman";  cmd_podman
  echo "== Go";      cmd_go
  echo "== preview"; cmd_build
  echo "== Config";  cmd_config
  echo "== Service"; cmd_daemon
  echo "== Playwright"; cmd_playwright
  echo "== cloudflared"; cmd_cloudflared
  if [ $harden = 1 ]; then echo "== LLMNR"; cmd_harden; fi
  echo "== Vérification"; cmd_check
}

case "${1:-}" in
  all)       cmd_all "${2:-}" ;;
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
  wg-add)    cmd_wg_add "${2:-}" ;;
  wg-remove) cmd_wg_remove "${2:-}" ;;
  wg-list)   cmd_wg_list ;;
  *) sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
