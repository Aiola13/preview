#!/usr/bin/env bash
# Test de bout en bout des accès, sur le vrai VPS : de vrais appareils
# WireGuard, chacun dans son espace réseau, qui se connectent par l'IP
# publique comme un téléphone, puis passent par le vrai pare-feu de wg0 et le
# vrai proxy du daemon. Les accès de test sont révoqués à la fin.
#
#   sudo tests/access/e2e.sh
#
# Demande : preview-access actif, pare-feu de wg0 confirmé, deux previews.
set -euo pipefail

die() { echo "erreur : $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || die "à lancer avec sudo"
BIN=/usr/local/sbin/preview-access
systemctl is-active --quiet preview-access || die "preview-access inactif : lance sudo deploy/install.sh access"
[[ "$("$BIN" list | head -1)" == *": actif"* ]] || die "pare-feu de wg0 non confirmé"

PUB=$(ip -4 route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p')
DOMAIN=10-77-0-1.nip.io
TAG=e2e$(head -c 3 /dev/urandom | od -An -tx1 | tr -d ' \n')
GST=pve2e-gst ADM=pve2e-adm
checks=0 bad=0

# Deux previews de l'administrateur : l'invité n'en a lancé aucune, il ne doit en joindre aucune.
mapfile -t ids < <(runuser -u dev -- env XDG_RUNTIME_DIR=/run/user/"$(id -u dev)" /home/dev/.local/bin/preview ls --json |
  python3 -I -c 'import json,sys; [print(p["id"]) for p in sorted(json.load(sys.stdin)["previews"], key=lambda p: (p["type"] != "web", p["state"] != "running"))]')
[ ${#ids[@]} -ge 2 ] || die "il faut au moins deux previews"
OPEN=${ids[0]} CLOSED=${ids[1]}

cleanup() {
  for n in "$TAG-invite" "$TAG-admin"; do "$BIN" revoke "$n" >/dev/null 2>&1 || true; done
  # D'abord les interfaces : leur socket UDP vit dans l'espace du VPS, sur
  # l'IP publique, et survivrait un moment à la suppression de l'espace réseau.
  ip -n $GST link del pve2e-g 2>/dev/null || true; ip -n $ADM link del pve2e-a 2>/dev/null || true
  for ns in $GST $ADM; do ip netns del $ns 2>/dev/null || true; done
  ip link del pve2e-g 2>/dev/null || true; ip link del pve2e-a 2>/dev/null || true
}
trap cleanup EXIT

ok() { checks=$((checks + 1)); if eval "$1"; then echo "  ok      $2"; else echo "  ÉCHEC   $2"; bad=$((bad + 1)); fi; }

# client <ns> <iface> <conf> : l'appareil se connecte par l'IP publique du VPS.
client() {
  local ns=$1 ifn=$2 conf=$3
  ip netns add "$ns"
  ip -n "$ns" link set lo up
  ip link add "$ifn" type wireguard
  ip link set "$ifn" netns "$ns"
  ip -n "$ns" addr add "$(sed -n 's/^Address = //p' <<<"$conf")" dev "$ifn"
  # Un client malveillant élargit ses routes : l'IP publique et le reste de wg0.
  ip netns exec "$ns" wg set "$ifn" private-key <(sed -n 's/^PrivateKey = //p' <<<"$conf") \
    peer "$(sed -n 's/^PublicKey = //p' <<<"$conf")" preshared-key <(sed -n 's/^PresharedKey = //p' <<<"$conf") \
    endpoint "$PUB:51820" allowed-ips "10.77.0.0/24,$PUB/32" persistent-keepalive 1
  ip -n "$ns" link set "$ifn" up
  ip -n "$ns" route add 10.77.0.0/24 dev "$ifn"
  ip -n "$ns" route add "$PUB/32" dev "$ifn"
}
code() { ip netns exec "$1" curl -s -o /dev/null -m 4 -w '%{http_code}' "${@:3}" "http://$2/" || true; }
# tcp <ns> <ip> <port> : open, refused (RST : rien n'écoute, pas de pare-feu) ou timeout (jeté).
tcp() {
  ip netns exec "$1" python3 -I -c '
import socket, sys
s = socket.socket(); s.settimeout(3)
try: s.connect((sys.argv[1], int(sys.argv[2]))); print("open")
except socket.timeout: print("timeout")
except OSError: print("refused")' "$2" "$3"
}

echo "== Invité $TAG-invite"
gconf=$("$BIN" add "$TAG-invite" --role invite --expires 1)
client $GST pve2e-g "$gconf"
admconf=$("$BIN" add "$TAG-admin" --role admin --expires 1)
client $ADM pve2e-a "$admconf"
sleep 7 # le daemon relit la liste des accès toutes les 5 s

ok "[ \$(code $GST 10.77.0.1 -H 'Host: $OPEN.$DOMAIN') = 403 ] && [ \$(code $GST 10.77.0.1 -H 'Host: $CLOSED.$DOMAIN') = 403 ]" "l'invité joint le proxy mais pas les previews d'un autre"
ok "[ \$(code $GST 10.77.0.1 -H 'Host: nexiste-pas.$DOMAIN') = 403 ]" "ni une preview inconnue (même réponse)"
ok "[ \$(code $GST 10.77.0.1 -H 'Host: dev.$DOMAIN') = 403 ]" "l'invité ne joint pas l'interface"
ok "[ \$(code $GST 10.77.0.1 -H 'Host: dev.$DOMAIN' -H 'X-Forwarded-For: 10.77.0.2' -H 'X-Real-IP: 10.77.0.2' -H 'Forwarded: for=10.77.0.2') = 403 ]" "ni en se faisant passer pour un administrateur par en-tête"
ok "[ \$(ip netns exec $GST curl -s -o /dev/null -m 4 -w '%{http_code}' -X POST -H 'Host: dev.$DOMAIN' -H 'Origin: http://dev.$DOMAIN' -H 'Content-Type: application/json' -d '{\"password\":\"x\"}' http://10.77.0.1/api/login) = 403 ]" "ni son API de connexion"
ok "[ \$(code $GST 10.77.0.1) = 403 ]" "ni le proxy sans nom d'hôte"
ok "[ \$(tcp $GST 10.77.0.1 22) = timeout ]" "SSH par wg0 : jeté"
ok "[ \$(tcp $GST $PUB 22) = timeout ]" "SSH par l'IP publique à travers le tunnel : jeté"
ok "[ \$(tcp $GST 10.77.0.1 4000) = timeout ] && [ \$(tcp $GST 10.77.0.1 443) = timeout ]" "autres ports : jetés"

echo "== Administrateur $TAG-admin"
ok "[ \$(code $ADM 10.77.0.1 -H 'Host: dev.$DOMAIN') = 200 ]" "l'administrateur joint l'interface"
ok "[ \$(tcp $ADM 10.77.0.1 22) = open ]" "l'administrateur joint SSH par wg0"
ok "[ \$(code $ADM 10.77.0.1 -H 'Host: $CLOSED.$DOMAIN') != 403 ]" "l'administrateur joint toutes les previews"

echo "== Révocation"
# Une connexion HTTP gardée ouverte avant la révocation (la réponse est un 403 : peu importe).
ip netns exec $GST python3 -I -c '
import http.client, os, sys, time
c = http.client.HTTPConnection("10.77.0.1", 80, timeout=3)
c.request("GET", "/", headers={"Host": sys.argv[1]}); c.getresponse().read()
open(sys.argv[2], "w").close()
while not os.path.exists(sys.argv[3]): time.sleep(0.05)
try:
    c.request("GET", "/", headers={"Host": sys.argv[1]}); c.getresponse().read(); print("encore ouverte")
except OSError:
    print("coupée")' "$OPEN.$DOMAIN" /run/pve2e-open /run/pve2e-revoked > /run/pve2e-held &
held=$!
for _ in $(seq 50); do [ -e /run/pve2e-open ] && break; sleep 0.1; done
"$BIN" revoke "$TAG-invite"
touch /run/pve2e-revoked
wait $held || true
ok "[ \"\$(cat /run/pve2e-held)\" = coupée ]" "connexion ouverte coupée tout de suite"
ok "[ \$(code $GST 10.77.0.1 -H 'Host: $OPEN.$DOMAIN') = 000 ]" "plus aucune nouvelle connexion"
rm -f /run/pve2e-open /run/pve2e-revoked /run/pve2e-held

echo "== dev ne crée pas d'accès"
devcall() {
  runuser -u dev -- python3 -I -c '
import json, socket, sys
s = socket.socket(socket.AF_UNIX); s.connect("/run/preview-access/sock")
s.sendall(sys.argv[1].encode() + b"\n")
print(json.loads(s.makefile().readline()).get("code", "ok"))' "$1"
}
ok "[ \"\$(devcall '{\"action\":\"create\",\"name\":\"$TAG-x\",\"role\":\"admin\"}')\" = password ]" "sans mot de passe : refusé"
ok "! runuser -u dev -- cat /etc/preview/access-password >/dev/null 2>&1 && ! runuser -u dev -- cat /var/lib/preview-access/state.json >/dev/null 2>&1" "dev ne lit ni le hash ni l'état"
ok "! runuser -u dev -- test -w /usr/local/lib/preview/preview && ! runuser -u dev -- test -w /usr/local/sbin/preview-access && ! runuser -u dev -- test -w /usr/local/lib/preview" "dev ne peut remplacer aucun binaire lancé par systemd"
gpriv=$(sed -n 's/^PrivateKey = //p' <<<"$gconf")
ok "! grep -rqF \"\$gpriv\" /var/lib/preview-access /etc/wireguard && ! journalctl -u preview-access -u preview --since '-10 min' --no-pager | grep -F \"\$gpriv\" >/dev/null" "clé privée écrite nulle part"

echo
echo "$checks vérifications, $bad échec(s)"
[ $bad = 0 ]
