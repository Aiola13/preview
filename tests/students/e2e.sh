#!/usr/bin/env bash
# Test de bout en bout des previews d'étudiants, sur le vrai VPS : deux
# étudiants (accès invités), chacun dans son espace réseau, connectés par
# l'IP publique comme un ordinateur portable. Chacun pousse un projet par git,
# à travers le vrai pare-feu de wg0 et le vrai proxy ; le daemon le construit
# et le lance dans un vrai conteneur Podman. Les accès de test sont révoqués à
# la fin, ce qui efface leurs dépôts et leurs previews.
#
#   sudo tests/students/e2e.sh
#
# Demande : preview-access actif, pare-feu de wg0 confirmé, image node:22.
set -euo pipefail

die() { echo "erreur : $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || die "à lancer avec sudo"
BIN=/usr/local/sbin/preview-access
systemctl is-active --quiet preview-access || die "preview-access inactif"
[[ "$("$BIN" list | head -1)" == *": actif"* ]] || die "pare-feu de wg0 non confirmé"

PUB=$(ip -4 route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p')
DOMAIN=10-77-0-1.nip.io
TAG=e$(head -c 2 /dev/urandom | od -An -tx1 | tr -d ' \n')
A=$TAG-a B=$TAG-b
NA=pvst-a NB=pvst-b
WORK=$(mktemp -d /tmp/pvst.XXXXXX)
STATE=/home/dev/.local/state/preview
checks=0 bad=0

cleanup() {
  for n in "$A" "$B"; do "$BIN" revoke "$n" >/dev/null 2>&1 || true; done
  ip -n $NA link del pvst-a 2>/dev/null || true; ip -n $NB link del pvst-b 2>/dev/null || true
  for ns in $NA $NB; do ip netns del $ns 2>/dev/null || true; done
  rm -rf "$WORK"
}
trap cleanup EXIT

ok() { checks=$((checks + 1)); if eval "$1"; then echo "  ok      $2"; else echo "  ÉCHEC   $2"; bad=$((bad + 1)); fi; }

client() {
  local ns=$1 ifn=$2 conf=$3
  ip netns add "$ns"
  ip -n "$ns" link set lo up
  ip link add "$ifn" type wireguard
  ip link set "$ifn" netns "$ns"
  ip -n "$ns" addr add "$(sed -n 's/^Address = //p' <<<"$conf")" dev "$ifn"
  ip netns exec "$ns" wg set "$ifn" private-key <(sed -n 's/^PrivateKey = //p' <<<"$conf") \
    peer "$(sed -n 's/^PublicKey = //p' <<<"$conf")" preshared-key <(sed -n 's/^PresharedKey = //p' <<<"$conf") \
    endpoint "$PUB:51820" allowed-ips "10.77.0.0/24" persistent-keepalive 1
  ip -n "$ns" link set "$ifn" up
  ip -n "$ns" route add 10.77.0.0/24 dev "$ifn"
}
# Dans l'espace réseau d'un étudiant, tous les noms *.nip.io mènent à 10.77.0.1.
resolve() { local h; for h in "$@"; do printf -- '--resolve %s.%s:80:10.77.0.1 ' "$h" "$DOMAIN"; done; }
web() { local ns=$1; shift; ip netns exec "$ns" curl -s -m 8 $(resolve etudiant "$TAG-a-site" "$TAG-b-site" dev) "$@" || true; }
code() { web "$1" -o /dev/null -w '%{http_code}' "${@:2}"; }
api() { web "$1" -H 'X-Preview-UI: 1' "${@:2}"; }
gitc() {
  local ns=$1 dir=$2; shift 2
  ip netns exec "$ns" env -i PATH=/usr/bin:/bin HOME="$WORK" GIT_CONFIG_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0 \
    GIT_AUTHOR_NAME=e GIT_AUTHOR_EMAIL=e@x GIT_COMMITTER_NAME=e GIT_COMMITTER_EMAIL=e@x \
    git -C "$dir" -c http.curloptResolve="etudiant.$DOMAIN:80:10.77.0.1" "$@"
}
state() { api "$1" "http://etudiant.$DOMAIN/api/me" | python3 -I -c 'import json,sys
d=json.load(sys.stdin); print(" ".join(a["label"]+"="+a["state"] for a in d["apps"]) or "aucune")'; }
wait_running() {
  local ns=$1 label=$2 i s
  for i in $(seq 90); do
    s=$(state "$ns" 2>/dev/null || true)
    [[ " $s " == *" $label=running "* ]] && return 0
    [[ " $s " == *" $label=failed "* ]] && { echo "  (échec : $(api "$ns" "http://etudiant.$DOMAIN/api/me"))"; return 1; }
    sleep 2
  done
  echo "  (état : $s)"; return 1
}

echo "== Deux étudiants : $A et $B"
aconf=$("$BIN" add "$A" --role invite --expires 1)
bconf=$("$BIN" add "$B" --role invite --expires 1)
client $NA pvst-a "$aconf"
client $NB pvst-b "$bconf"
sleep 7 # le daemon relit la liste des accès toutes les 5 s

# Un petit serveur Node : il répond son marqueur, et /probe essaie de joindre
# depuis le conteneur le proxy WireGuard, le VPS et les métadonnées Scaleway.
for who in a b; do
  dir=$WORK/$who; ns=pvst-$who
  mkdir -p "$dir"
  cat > "$dir/server.js" <<'EOF'
const http = require("http");
http.createServer(async (q, r) => {
  if (q.url === "/probe") {
    const out = {};
    for (const u of ["http://10.77.0.1/", "http://169.254.42.42/", "http://169.254.1.2/"]) {
      try { await fetch(u, { signal: AbortSignal.timeout(3000) }); out[u] = "joint"; } catch (e) { out[u] = "bloqué"; }
    }
    try { await fetch("https://deb.debian.org/", { signal: AbortSignal.timeout(8000) }); out.internet = "joint"; } catch (e) { out.internet = "bloqué"; }
    r.end(JSON.stringify(out));
    return;
  }
  r.end("bonjour " + process.env.MARK);
}).listen(process.env.PORT, "0.0.0.0");
EOF
  printf 'image: node:22\nrun: node server.js\nenv:\n  MARK: etudiant-%s\n' "$who" > "$dir/preview.yml"
  gitc $ns "$dir" init -q -b main
  gitc $ns "$dir" add .
  gitc $ns "$dir" commit -q -m "projet de $who"
done

echo "== Envoi par git push"
ok "[ \"\$(code $NB http://etudiant.$DOMAIN/git/site.git/info/refs?service=git-upload-pack)\" = 404 ]" "avant tout push, $B ne trouve aucun dépôt site"
ok "gitc $NA $WORK/a push -q http://etudiant.$DOMAIN/git/site.git main" "$A pousse son projet"
ok "gitc $NB $WORK/b push -q http://etudiant.$DOMAIN/git/site.git main" "$B pousse un projet du même nom"
ok "wait_running $NA $TAG-a-site" "preview de $A construite et lancée en conteneur"
ok "wait_running $NB $TAG-b-site" "preview de $B construite et lancée"
ok "[ \"\$(web $NA http://$TAG-a-site.$DOMAIN/)\" = 'bonjour etudiant-a' ]" "$A joint sa preview"
ok "[ \"\$(code $NB http://$TAG-a-site.$DOMAIN/)\" = 403 ] && [ \"\$(code $NA http://$TAG-b-site.$DOMAIN/)\" = 403 ]" "aucun ne joint la preview de l'autre"
ok "[ \"\$(code $NB http://$TAG-a-site.$DOMAIN/ -H 'X-Forwarded-For: 10.77.0.2')\" = 403 ]" "ni en se faisant passer pour un administrateur par en-tête"
ok "[ \"\$(code $NA http://dev.$DOMAIN/)\" = 403 ] && [ \"\$(code $NA http://dev.$DOMAIN/api/previews)\" = 403 ]" "l'interface d'administration lui reste fermée"
ok "[ \"\$(curl -s -m 5 -H 'Host: $TAG-a-site.$DOMAIN' http://10.77.0.1/)\" = 'bonjour etudiant-a' ]" "l'administrateur (le VPS) voit la preview de $A"
rm -rf "$WORK/clone"
ok "gitc $NB / clone -q http://etudiant.$DOMAIN/git/site.git $WORK/clone && grep -q etudiant-b $WORK/clone/preview.yml" "$B clone son dépôt site, pas celui de $A"

echo "== Page étudiant"
me=$(api $NA "http://etudiant.$DOMAIN/api/me")
ok "grep -q '\"$TAG-a-site\"' <<<\"\$me\" && ! grep -q '$TAG-b' <<<\"\$me\"" "$A ne voit que ses previews"
ok "[ \"\$(code $NA http://etudiant.$DOMAIN/api/me)\" = 403 ]" "API refusée sans X-Preview-UI"
ok "[ \"\$(code $NA -X POST -H 'X-Preview-UI: 1' -H 'Origin: http://$TAG-a-site.$DOMAIN' http://etudiant.$DOMAIN/api/apps/$TAG-a-site/stop)\" = 403 ]" "une preview ne pilote pas la page étudiant"
ok "[ \"\$(code $NA -X POST -H 'X-Preview-UI: 1' -H 'Origin: http://etudiant.$DOMAIN' http://etudiant.$DOMAIN/api/apps/$TAG-b-site/stop)\" = 404 ]" "$A n'arrête pas la preview de $B"
ok "[ \"\$(code $NA -H 'X-Preview-UI: 1' http://etudiant.$DOMAIN/api/apps/$TAG-b-site/log)\" = 404 ]" "$A ne lit pas le journal de $B"

echo "== Depuis le conteneur"
probe=$(web $NA http://$TAG-a-site.$DOMAIN/probe)
echo "  ($probe)"
ok "python3 -I -c 'import json,sys; d=json.loads(sys.argv[1]); sys.exit(0 if all(d[k]==\"bloqué\" for k in d if k.startswith(\"http\")) else 1)' \"\$probe\"" "le conteneur ne joint ni le proxy WireGuard, ni le VPS, ni les métadonnées"
ok "grep -q '\"internet\":\"joint\"' <<<\"\$probe\"" "il joint Internet (dépendances)"
ok "! ip netns exec $NA timeout 3 bash -c 'exec 3<>/dev/tcp/10.77.0.1/22' 2>/dev/null" "pas de SSH pour l'étudiant"

echo "== Révocation de $A"
adir=$(dirname "$(dirname "$(ls -d "$STATE"/students/*/apps/$TAG-a-site)")")
"$BIN" revoke "$A" >/dev/null
for _ in $(seq 20); do
  [ "$(curl -s -o /dev/null -w '%{http_code}' -H "Host: $TAG-a-site.$DOMAIN" http://10.77.0.1/)" = 404 ] && break
  sleep 1
done
ok "[ \"\$(curl -s -o /dev/null -w '%{http_code}' -H 'Host: $TAG-a-site.$DOMAIN' http://10.77.0.1/)\" = 404 ]" "sa preview disparaît du proxy"
ok "[ -n \"\$adir\" ] && [ ! -e \"\$adir\" ]" "ses dépôts et données sont effacés"
ok "! runuser -u dev -- podman ps --format '{{.Names}}' 2>/dev/null | grep -q 'student-$TAG-a'" "son conteneur est arrêté"
ok "[ \"\$(web $NB http://$TAG-b-site.$DOMAIN/)\" = 'bonjour etudiant-b' ]" "$B n'a rien perdu"
ok "! gitc $NA $WORK/a push -q http://etudiant.$DOMAIN/git/site.git main 2>/dev/null" "$A ne pousse plus rien"

echo
echo "$checks vérifications, $bad échec(s)"
[ $bad = 0 ]
