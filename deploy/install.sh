#!/usr/bin/env bash
# preview : partie du VPS qui demande les droits root. Relançable sans casse.
#
#   sudo deploy/install.sh wg-setup          installe WireGuard (wg0, 10.77.0.1/24, 51820/udp)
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

case "${1:-}" in
  wg-setup)  cmd_wg_setup ;;
  wg-add)    cmd_wg_add "${2:-}" ;;
  wg-remove) cmd_wg_remove "${2:-}" ;;
  wg-list)   cmd_wg_list ;;
  *) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 2 ;;
esac
