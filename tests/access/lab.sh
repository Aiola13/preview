#!/usr/bin/env bash
# Labo du service preview-access : un VPS miniature dans des espaces réseau
# isolés, avec un vrai WireGuard, un vrai pare-feu nftables et un vrai retour
# arrière par systemd. Rien ne touche au wg0, au pare-feu ni aux services du VPS :
# l'interface du labo vit dans son propre espace réseau, son socket UDP écoute
# sur un port libre entre 52000 et 52999, son unité de retour arrière s'appelle pvlab-rollback.
#
#   sudo tests/access/lab.sh [chemin/vers/preview-access]
#
# Vérifie : un administrateur joint tout ; un invité ne joint que le port 80,
# ni SSH ni les autres ports, même en forçant ses routes ; désactiver ou
# révoquer coupe tout de suite, connexion ouverte comprise ; sans confirmation,
# le pare-feu et les invités sont retirés ; confirmé, il tient, redémarrage du
# service compris ; dev ne crée rien sans le mot de passe ; aucune clé privée
# n'est écrite.
set -euo pipefail

die() { echo "erreur : $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || die "à lancer avec sudo"
command -v nft >/dev/null || die "nft absent : lance d'abord sudo deploy/install.sh access-deps"
BIN=${1:-/usr/local/sbin/preview-access}
[ -x "$BIN" ] || die "$BIN absent"

SRV=pvlab-srv ADM=pvlab-adm GST=pvlab-gst
UNIT=pvlab-rollback
# Un port UDP libre, hors de 51820 : celui d'un essai précédent peut rester
# pris quelques minutes, le temps que le noyau défasse son espace réseau.
for PORT in $(shuf -i 52000-52999 -n 20); do ss -uanH "sport = :$PORT" | grep -q . || break; done
DIR=$(mktemp -d /tmp/pvlab.XXXXXX)
chmod 711 "$DIR"
PW=lab-$(head -c 9 /dev/urandom | od -An -tx1 | tr -d ' \n')
FAKES=""
checks=0 bad=0

cleanup() {
  systemctl stop pvlab-access.service 2>/dev/null || true
  systemctl reset-failed pvlab-access.service 2>/dev/null || true
  [ -n "$FAKES" ] && kill $FAKES 2>/dev/null || true
  systemctl stop "$UNIT.timer" "$UNIT.service" 2>/dev/null || true
  systemctl reset-failed "$UNIT.timer" "$UNIT.service" 2>/dev/null || true
  for ns in $SRV $ADM $GST; do
    ip netns pids $ns 2>/dev/null | xargs -r kill 2>/dev/null || true
    # D'abord les interfaces : leur socket UDP vit dans l'espace du VPS et
    # survivrait un moment à la suppression de l'espace réseau.
    for l in wg0 pvl-adm pvl-gst; do ip -n $ns link del $l 2>/dev/null || true; done
    ip netns del $ns 2>/dev/null || true
  done
  for l in pvl-srv pvl-adm pvl-gst; do ip link del $l 2>/dev/null || true; done
  rm -rf "$DIR"
}
trap cleanup EXIT

ok() { checks=$((checks + 1)); if eval "$1"; then echo "  ok      $2"; else echo "  ÉCHEC   $2"; bad=$((bad + 1)); fi; }

# reach <ns> <ip> <port> : ok si le port répond « ok » en moins de 3 s.
reach() { [ "$(ip netns exec "$1" timeout 3 bash -c "exec 3<>/dev/tcp/$2/$3 && printf 'ok\n' >&3 && head -c 2 <&3" 2>/dev/null)" = ok ]; }
call() { "$BIN" "$@" --socket "$DIR/run/sock"; }

echo "== Serveur du labo ($SRV)"
ip netns add $SRV
ip -n $SRV link set lo up
# Créée ici puis déplacée : son socket UDP reste dans l'espace du VPS (port $PORT).
ip link add pvl-srv type wireguard
ip link set pvl-srv netns $SRV
ip -n $SRV link set pvl-srv name wg0
ip -n $SRV addr add 10.77.0.1/24 dev wg0
spriv=$(wg genkey)
apriv=$(wg genkey); apub=$(wg pubkey <<<"$apriv"); apsk=$(wg genpsk)
(umask 077; cat > "$DIR/wg0.conf" <<EOF
[Interface]
Address = 10.77.0.1/24
ListenPort = $PORT
PrivateKey = $spriv

# BEGIN peer lab-admin
[Peer]
PublicKey = $apub
PresharedKey = $apsk
AllowedIPs = 10.77.0.2/32
# END peer lab-admin
EOF
)
ip netns exec $SRV wg setconf wg0 <(wg-quick strip "$DIR/wg0.conf")
ip -n $SRV link set wg0 up
# Faux services : 80 (le proxy) renvoie ce qu'on lui envoie ; 22 et 4000 répondent « ok ».
ip netns exec $SRV socat TCP-LISTEN:80,bind=10.77.0.1,fork,reuseaddr EXEC:cat 2>/dev/null >/dev/null &
FAKES="$FAKES $!"
for p in 22 4000; do ip netns exec $SRV socat TCP-LISTEN:$p,bind=10.77.0.1,fork,reuseaddr SYSTEM:"printf ok" 2>/dev/null >/dev/null & FAKES="$FAKES $!"; done

printf '%s\n' "$PW" | "$BIN" set-password --stdin --password-file "$DIR/pw"
# Le service tourne avec le même bac à sable que preview-access.service
# (deploy/install.sh), dans l'espace réseau du labo.
start_service() {
  systemd-run --quiet --unit pvlab-access --collect -p NetworkNamespacePath=/run/netns/$SRV \
    -p UMask=0077 -p NoNewPrivileges=yes -p ProtectSystem=strict -p ReadWritePaths="$DIR" \
    -p ProtectHome=yes -p "CapabilityBoundingSet=CAP_NET_ADMIN CAP_CHOWN CAP_FOWNER" \
    -p StandardOutput=append:"$DIR/service.log" -p StandardError=append:"$DIR/service.log" -- \
    "$BIN" serve --group dev --endpoint "127.0.0.1:$PORT" --state-dir "$DIR/state" \
    --password-file "$DIR/pw" --wg-conf "$DIR/wg0.conf" --iface wg0 --socket "$DIR/run/sock" \
    --rollback-unit $UNIT --rollback-wrap "ip netns exec $SRV" --rollback-delay 8s
  for _ in $(seq 50); do [ -S "$DIR/run/sock" ] && call list >/dev/null 2>&1 && return 0; sleep 0.1; done
  cat "$DIR/service.log"; die "le service du labo ne démarre pas"
}
start_service

# client <ns> <iface> <conf> : un appareil, dans son propre espace réseau.
client() {
  local ns=$1 ifn=$2 conf=$3 priv addr spub psk
  priv=$(sed -n 's/^PrivateKey = //p' <<<"$conf"); addr=$(sed -n 's/^Address = //p' <<<"$conf")
  spub=$(sed -n 's/^PublicKey = //p' <<<"$conf"); psk=$(sed -n 's/^PresharedKey = //p' <<<"$conf")
  ip netns add "$ns"
  ip -n "$ns" link set lo up
  ip link add "$ifn" type wireguard
  ip link set "$ifn" netns "$ns"
  ip -n "$ns" addr add "$addr" dev "$ifn"
  # Routes plus larges que le fichier : un client malveillant essaie d'aller ailleurs.
  ip netns exec "$ns" wg set "$ifn" private-key <(printf '%s' "$priv") peer "$spub" preshared-key <(printf '%s' "$psk") \
    endpoint "127.0.0.1:$PORT" allowed-ips 10.77.0.0/24,169.254.0.0/16 persistent-keepalive 1
  ip -n "$ns" link set "$ifn" up
  ip -n "$ns" route add 10.77.0.0/24 dev "$ifn"
  ip -n "$ns" route add 169.254.0.0/16 dev "$ifn"
}
adm_conf="[Interface]
PrivateKey = $apriv
Address = 10.77.0.2/32
PublicKey = $(wg pubkey <<<"$spriv")
PresharedKey = $apsk"
client $ADM pvl-adm "$adm_conf"

echo "== Avant le pare-feu"
ok "reach $ADM 10.77.0.1 22 && reach $ADM 10.77.0.1 80 && reach $ADM 10.77.0.1 4000" "l'administrateur importé joint 22, 80 et 4000"
ok "call list | grep -q 'lab-admin.*admin.*10.77.0.2.*actif'" "appareil existant importé comme administrateur"
ok "! call add invite-x --role invite >/dev/null 2>&1" "pas d'invité sans pare-feu"

echo "== Pare-feu à l'essai, sans confirmation"
call arm-firewall >/dev/null
ok "ip netns exec $SRV nft list table inet preview_access >/dev/null" "table posée"
ok "systemctl is-active --quiet $UNIT.timer" "retour arrière armé"
gconf=$(call add invite-a --role invite --expires 1)
gpriv=$(sed -n 's/^PrivateKey = //p' <<<"$gconf")
ok "grep -q 'Address = 10.77.0.128/32' <<<\"\$gconf\"" "invité en 10.77.0.128"
client $GST pvl-gst "$gconf"
ok "reach $GST 10.77.0.1 80" "l'invité joint le port 80"
ok "! reach $GST 10.77.0.1 22" "l'invité ne joint pas SSH"
ok "! reach $GST 10.77.0.1 4000" "l'invité ne joint pas un autre port"
ok "! ip netns exec $GST timeout 2 ping -c1 -W1 10.77.0.1 >/dev/null 2>&1" "l'invité ne reçoit pas de réponse au ping"
ok "! reach $GST 169.254.42.42 80 && ! reach $GST 10.77.0.2 22" "l'invité ne va nulle part ailleurs, même en forçant ses routes"
ok "reach $ADM 10.77.0.1 22 && reach $ADM 10.77.0.1 4000" "l'administrateur joint toujours tout"
echo "  … attente du retour arrière (8 s)"
sleep 11
ok "! ip netns exec $SRV nft list table inet preview_access >/dev/null 2>&1" "sans confirmation : table retirée"
ok "! ip netns exec $SRV wg show wg0 peers | grep \"\$(wg pubkey <<<\"\$gpriv\")\" >/dev/null" "sans confirmation : invité retiré de WireGuard"
ok "! reach $GST 10.77.0.1 80" "sans confirmation : l'invité ne joint plus rien"
ok "reach $ADM 10.77.0.1 22" "l'administrateur garde son accès"
sleep 11  # une boucle du service : il ne remet pas l'invité
ok "! grep -q 10.77.0.128 \"\$DIR/wg0.conf\"" "le service ne remet pas l'invité sans pare-feu"

echo "== Pare-feu confirmé"
call arm-firewall >/dev/null
call confirm-firewall >/dev/null
ok "! systemctl is-active --quiet $UNIT.timer" "minuteur arrêté par la confirmation"
sleep 11
ok "ip netns exec $SRV nft list table inet preview_access >/dev/null" "confirmé : la table tient après le délai"
ok "reach $GST 10.77.0.1 80 || (sleep 2; reach $GST 10.77.0.1 80)" "l'invité revient"
ok "! reach $GST 10.77.0.1 22" "toujours pas de SSH pour l'invité"

echo "== Redémarrage du service"
systemctl stop pvlab-access.service
start_service
ok "ip netns exec $SRV nft list table inet preview_access | grep -q 10.77.0.128" "pare-feu et invité rétablis au démarrage"
ok "reach $GST 10.77.0.1 80 && ! reach $GST 10.77.0.1 22" "mêmes règles après redémarrage"

echo "== Désactiver, réactiver, révoquer"
call disable invite-a
ok "! reach $GST 10.77.0.1 80" "désactivé : coupé"
call enable invite-a
# L'appareil ne refait son échange qu'après ~15 s sans réponse (comportement de WireGuard).
back() { for _ in $(seq 30); do reach $GST 10.77.0.1 80 && return 0; sleep 1; done; return 1; }
ok "back" "réactivé : de retour (moins de 30 s)"
# Connexion ouverte avant la révocation : elle doit cesser aussitôt.
ip netns exec $GST python3 -I -c '
import socket, sys, time, os
s = socket.create_connection(("10.77.0.1", 80), timeout=3)
s.sendall(b"a\n"); assert s.recv(2) == b"a\n"
open(sys.argv[1], "w").close()
while not os.path.exists(sys.argv[2]): time.sleep(0.05)
s.settimeout(2)
try:
    s.sendall(b"b\n"); d = s.recv(2)
    print("encore ouverte" if d == b"b\n" else "coupée")
except OSError:
    print("coupée")
' "$DIR/open" "$DIR/revoked" > "$DIR/held" &
held=$!
for _ in $(seq 50); do [ -e "$DIR/open" ] && break; sleep 0.1; done
t0=$(date +%s%N)
call revoke invite-a
touch "$DIR/revoked"
wait $held || true
ok "[ \"\$(cat \"\$DIR/held\")\" = coupée ]" "révoqué : la connexion ouverte est coupée"
ok "! reach $GST 10.77.0.1 80" "révoqué : plus de nouvelle connexion"
echo "  (révocation et vérification en $(( ($(date +%s%N) - t0) / 1000000 )) ms)"
ok "! ip netns exec $SRV wg show wg0 peers | grep \"\$(wg pubkey <<<\"\$gpriv\")\" >/dev/null" "révoqué : retiré de WireGuard"
ok "! call list | grep invite-a >/dev/null" "révoqué : retiré de la liste"

echo "== Mot de passe et utilisateur dev"
devcall() {
  runuser -u dev -- python3 -I -c '
import json, socket, sys
s = socket.socket(socket.AF_UNIX); s.connect(sys.argv[1])
s.sendall(sys.argv[2].encode() + b"\n")
print(json.loads(s.makefile().readline()).get("code", "ok"))' "$DIR/run/sock" "$1"
}
ok "[ \"\$(devcall '{\"action\":\"list\"}')\" = ok ]" "dev lit la liste"
ok "[ \"\$(devcall '{\"action\":\"create\",\"name\":\"pirate\",\"role\":\"admin\"}')\" = password ]" "dev sans mot de passe : refusé"
ok "[ \"\$(devcall '{\"action\":\"create\",\"name\":\"pirate\",\"role\":\"admin\",\"password\":\"devine\"}')\" = password ]" "dev avec un faux mot de passe : refusé"
ok "[ \"\$(devcall '{\"action\":\"create\",\"name\":\"ami-dev\",\"role\":\"admin\",\"password\":\"'$PW'\"}')\" = ok ]" "dev avec le mot de passe : accepté"
ok "! runuser -u dev -- cat \"\$DIR/pw\" 2>/dev/null && ! runuser -u dev -- cat \"\$DIR/state/state.json\" 2>/dev/null" "dev ne lit ni le hash ni l'état"
ok "[ \"\$(stat -c %a \"\$DIR/pw\")\" = 600 ] && [ \"\$(stat -c %a \"\$DIR/state/state.json\")\" = 600 ]" "hash et état en 600"

echo "== Secrets"
ok "! grep -rqF \"\$gpriv\" \"\$DIR/state\" \"\$DIR/wg0.conf\" \"\$DIR/service.log\" && ! journalctl -u $UNIT --no-pager 2>/dev/null | grep -F \"\$gpriv\" >/dev/null" "clé privée de l'invité écrite nulle part"
ok "! grep -qF \"\$PW\" \"\$DIR/service.log\"" "mot de passe absent du journal"

echo
echo "$checks vérifications, $bad échec(s)"
[ $bad = 0 ]
