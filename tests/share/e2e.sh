#!/usr/bin/env bash
# Teste un vrai partage par son lien public Cloudflare : la requête sort du
# VPS, passe par Cloudflare et revient par le tunnel, comme pour un visiteur.
#
#   tests/share/e2e.sh [dossier du projet]     (défaut : ~/src/share-demo)
#
# Le projet doit avoir une section share qui sert / en 200. Le mot de passe est
# tiré au hasard, gardé dans un fichier 0600 effacé à la fin, jamais affiché.
# Ouvre deux partages de 5 minutes (le second pour l'expiration avec un
# redémarrage du daemon) : compter une dizaine de minutes.
#
# Le daemon est un service système : pour le redémarrer pendant le test, le
# script crée $RESTART_SIGNAL (défaut /tmp/preview-e2e-restart) et attend
# qu'un administrateur le supprime après `systemctl restart preview`, par exemple :
#   while [ ! -f /tmp/preview-e2e-restart ]; do sleep 1; done; systemctl restart preview; rm /tmp/preview-e2e-restart
set -uo pipefail
PROJ=${1:-$HOME/src/share-demo}
TMP=$(mktemp -d); chmod 700 "$TMP"
trap 'cd "$PROJ" && preview unshare >/dev/null 2>&1; rm -rf "$TMP"' EXIT
PW=$(head -c 32 /dev/urandom | base64 | tr -dc 'a-z0-9' | head -c 16)
printf 'password=%s' "$PW" >"$TMP/pw"; chmod 600 "$TMP/pw"
fails=0; n=0
check() { n=$((n + 1)); if [ "$2" = "$3" ]; then printf '  ok    %-58s %s\n' "$1" "$3"; else printf '  ÉCHEC %-58s attendu %s, obtenu %s\n' "$1" "$2" "$3"; fails=$((fails + 1)); fi; }
has() { n=$((n + 1)); if grep -q -- "$2" "$3"; then printf '  ok    %s\n' "$1"; else printf '  ÉCHEC %s\n' "$1"; fails=$((fails + 1)); fi; }
hasnt() { n=$((n + 1)); if grep -qi -- "$2" "$3"; then printf '  ÉCHEC %s\n' "$1"; fails=$((fails + 1)); else printf '  ok    %s\n' "$1"; fi; }
# Une requête, en réessayant les 530 passagers de Cloudflare juste après la publication.
code() { local c; for _ in 1 2 3 4 5; do c=$(curl -4 -s -o "$TMP/body" -D "$TMP/head" -w '%{http_code}' -m 20 "$@"); [ "$c" != 530 ] && break; sleep 3; done; echo "$c"; }
open_share() {
  cd "$PROJ" && preview unshare >/dev/null 2>&1
  preview share --for "$1" --password "$PW" --json >"$TMP/share.json" 2>"$TMP/share.err" || { cat "$TMP/share.err"; exit 1; }
  U=$(sed -n 's/.*"url": "\(https:[^"]*\)".*/\1/p' "$TMP/share.json")
  UNTIL=$(sed -n 's/.*"until": "\([^"]*\)".*/\1/p' "$TMP/share.json")
  [ -n "$U" ] || { echo "pas de lien"; cat "$TMP/share.json" | grep -v password; exit 1; }
}

echo "== partage de $PROJ"
open_share 5m
echo "  lien : $U (jusqu'à $UNTIL)"

echo "== sans mot de passe"
check "GET / sans mot de passe" 401 "$(code "$U/")"
has "  … page de connexion" "Accès protégé" "$TMP/body"
hasnt "  … rien de l'application" "Démo du partage" "$TMP/body"
check "GET /id.txt sans mot de passe" 401 "$(code "$U/id.txt")"
check "POST /form sans mot de passe" 401 "$(code -X POST -d a=1 "$U/form")"
check "cookie forgé" 401 "$(code -b '__Host-preview_share=v1.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA' "$U/")"
check "faux mot de passe" 401 "$(code --data-urlencode password=pas-le-bon "$U/__preview/login")"
has "  … message d'erreur" "Mot de passe incorrect" "$TMP/body"

echo "== avec le mot de passe"
check "connexion" 303 "$(code -c "$TMP/jar" --data-binary @"$TMP/pw" "$U/__preview/login")"
has "  … cookie __Host- Secure HttpOnly" "__Host-preview_share=v1\..*Secure; HttpOnly\|__Host-preview_share=v1\..*HttpOnly; Secure" <(grep -i '^set-cookie' "$TMP/head" | tr -d '\r' | sed 's/; Expires=[^;]*//; s/; Max-Age=[^;]*//; s/; Path=\/;/;/')
check "GET / avec le cookie" 200 "$(code -b "$TMP/jar" "$U/")"
has "  … la version partagée" "Démo du partage" "$TMP/body"
check "GET /id.txt" 200 "$(code -b "$TMP/jar" "$U/id.txt")"
has "  … PREVIEW_ID du partage" "share-main-share\|-share$" "$TMP/body"

echo "== l'interface et les autres previews ne sont pas joignables par le lien"
check "/api/previews (interface)" 404 "$(code -b "$TMP/jar" "$U/api/previews")"
hasnt "  … pas de JSON du daemon" '"project"' "$TMP/body"
refused() { n=$((n + 1)); if [ "$2" != 200 ] && ! grep -q '"token"\|"project"\|"error"' "$TMP/body"; then printf '  ok    %-58s %s\n' "$1" "$2 (refusé, aucune réponse de l'interface)"; else printf '  ÉCHEC %-58s %s\n' "$1" "$2"; fails=$((fails + 1)); fi; }
refused "POST /api/login (interface)" "$(code -b "$TMP/jar" -X POST -H 'Content-Type: application/json' -d '{"password":"x"}' "$U/api/login")"
check "/app.js (interface)" 404 "$(code -b "$TMP/jar" "$U/app.js")"
check "/logs (socket du daemon)" 404 "$(code -b "$TMP/jar" "$U/logs")"
c=$(code -b "$TMP/jar" -H "Host: dev.10-77-0-1.nip.io" "$U/api/previews")
n=$((n + 1)); if [ "$c" != 200 ]; then echo "  ok    Host de l'interface : refusé par Cloudflare ($c)"; else echo "  ÉCHEC Host de l'interface accepté"; fails=$((fails + 1)); fi
check "X-Forwarded-Host de l'interface" 200 "$(code -b "$TMP/jar" -H "X-Forwarded-Host: dev.10-77-0-1.nip.io" "$U/")"
has "  … toujours la version partagée" "Démo du partage" "$TMP/body"
check "chemin vers la passerelle elle-même" 404 "$(code -b "$TMP/jar" "$U/__preview/config")"
refused "chemin ../../api/previews" "$(code -b "$TMP/jar" --path-as-is "$U/../../api/previews")"

echo "== depuis Internet, directement sur l'IP publique du VPS"
IP=$(ip -4 route get 1.1.1.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p')
for port in 80 443 4000 8080; do
  c=$(curl -s -o /dev/null -w '%{http_code}' -m 5 "http://$IP:$port/" 2>/dev/null); [ "$c" = 000 ] && c="fermé"
  check "http://$IP:$port (interface, proxy)" "fermé" "$c"
done
GW=$(sed -n 's/.*"listen": "\(127.0.0.1:[0-9]*\)".*/\1/p' "$HOME/.local/state/preview/shares/"*/gateway.json | head -1)
check "passerelle ($GW) sur l'IP publique" "fermé" "$( c=$(curl -s -o /dev/null -w '%{http_code}' -m 5 "http://$IP:${GW##*:}/"); [ "$c" = 000 ] && echo fermé || echo "$c")"

echo "== essais limités"
for i in 1 2 3 4 5; do code --data-urlencode "password=faux-$i" "$U/__preview/login" >/dev/null; done
check "bon mot de passe après 5 échecs : bloqué" 429 "$(code --data-binary @"$TMP/pw" "$U/__preview/login")"
has "  … message de blocage" "Réessaie dans" "$TMP/body"
check "session déjà ouverte : toujours valable" 200 "$(code -b "$TMP/jar" "$U/")"
VIS=$(ls "$HOME/.local/state/preview/shares/"*/visits.jsonl | head -1)
has "visites notées avec l'IP du visiteur ($IP)" "\"ip\":\"$IP\"" "$VIS"

echo "== expiration, avec un redémarrage du daemon"
END=$(date -d "$UNTIL" +%s)
SIG=${RESTART_SIGNAL:-/tmp/preview-e2e-restart}
echo "  demande de redémarrage du daemon ($SIG)…"; touch "$SIG"
for _ in $(seq 1 90); do [ -f "$SIG" ] || break; sleep 1; done
if [ -f "$SIG" ]; then rm -f "$SIG"; echo "  (personne n'a redémarré le daemon : test d'expiration sans redémarrage)"; else sleep 3; echo "  daemon redémarré"; fi
check "partage toujours ouvert après le redémarrage" 200 "$(code -b "$TMP/jar" "$U/")"
sleep $(( END - $(date +%s) + 3 ))
check "GET / avec le cookie, après l'expiration" "refusé" "$(c=$(code -b "$TMP/jar" "$U/"); case $c in 410|530|502|404|000|1033) echo refusé;; *) echo "$c";; esac)"
check "connexion après l'expiration" "refusé" "$(c=$(code --data-binary @"$TMP/pw" "$U/__preview/login"); case $c in 410|530|502|404|000) echo refusé;; *) echo "$c";; esac)"
sleep 65
check "partage effacé par le daemon" "aucun partage en cours" "$(cd "$PROJ" && preview share --status 2>&1)"
check "worktree figé retiré" 1 "$(git -C "$PROJ" worktree list | wc -l)"

echo
echo "$n vérifications, $fails échec(s)"
[ "$fails" = 0 ]
