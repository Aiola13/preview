#!/usr/bin/env bash
# Test de bout en bout du shell, sur le vrai VPS : le serveur tmux lancé par
# le daemon, dans sa propre unité systemd de dev.
#
#   sudo tests/shell/e2e.sh
#
# Il ouvre un onglet de test (s99) comme le daemon le fait, y tape une
# commande, redémarre preview.service, et vérifie que l'onglet, son shell et
# son écran ont survécu ; que rien de ce qui est tapé n'est journalisé ; que
# le shell est celui de dev, sans sudo, hors du bac à sable du daemon.
# L'onglet de test est fermé à la fin. Les autres onglets ne sont pas touchés.
set -euo pipefail

die() { echo "erreur : $*" >&2; exit 1; }
[ "$(id -u)" -eq 0 ] || die "à lancer avec sudo"
DEV=dev
UID_DEV=$(id -u $DEV)
RUN=/run/user/$UID_DEV
SOCK=$RUN/preview-shell/tmux.sock
TAB=s99
MARK="MARQUEUR-$(head -c 4 /dev/urandom | od -An -tx1 | tr -d ' \n')"
checks=0 bad=0
as_dev() { runuser -u $DEV -- env XDG_RUNTIME_DIR=$RUN DBUS_SESSION_BUS_ADDRESS=unix:path=$RUN/bus "$@"; }
tm() { as_dev tmux -S "$SOCK" "$@"; }
ok() { checks=$((checks + 1)); if eval "$1"; then echo "  ok      $2"; else echo "  ÉCHEC   $2"; bad=$((bad + 1)); fi; }
unit_pid() { as_dev systemctl --user show preview-shell.service -p MainPID --value; }
screen() { tm capture-pane -p -t "=$TAB:" -S -50; }
wait_screen() { local i; for i in $(seq 50); do screen | grep -q -- "$1" && return 0; sleep 0.1; done; return 1; }

cleanup() { tm kill-session -t "=$TAB" 2>/dev/null || true; }
trap cleanup EXIT

command -v tmux >/dev/null || die "tmux absent : sudo deploy/install.sh shell"
systemctl is-active --quiet preview || die "preview.service inactif"

echo "== Serveur tmux"
ok "[ \"\$(as_dev systemctl --user is-active preview-shell.service)\" = active ]" "preview-shell.service actif (lancé par le daemon)"
pid=$(unit_pid)
ok "grep -q '/app.slice/preview-shell.service' /proc/$pid/cgroup" "hors du cgroup du daemon"
ok "[ \"\$(stat -c %a $RUN/preview-shell)\" = 700 ] && [ \"\$(stat -c %U $SOCK)\" = $DEV ]" "socket à dev, dossier en 0700"
ok "! tr '\0' '\n' < /proc/$pid/environ | grep -qiE '^(PREVIEW_|NOTIFY_SOCKET)|PASSWORD|TOKEN|SECRET'" "environnement du serveur : celui de dev, rien du daemon"

echo "== Onglet $TAB"
cleanup
tm new-session -d -s $TAB -c /home/$DEV -x 120 -y 30
# Espace en tête : ces commandes de test n'entrent pas dans l'historique bash
# de dev (HISTCONTROL=ignoreboth, réglage Debian).
tm send-keys -t "=$TAB:" " echo $MARK-\$((6*7)); export GARDE=$MARK" Enter
ok "wait_screen '$MARK-42'" "commande exécutée"
shell_pid=$(tm display-message -p -t "=$TAB:" '#{pane_pid}')
tm send-keys -t "=$TAB:" " id; sudo -n true 2>&1 | head -1; echo tmp=\$(stat -c %i /tmp)" Enter
ok "wait_screen 'tmp='" "commandes de contrôle exécutées"
ok "screen | grep -q 'uid=$UID_DEV($DEV) gid=[0-9]*($DEV) groups=[0-9]*($DEV)\$'" "utilisateur dev, dans aucun autre groupe"
ok "screen | grep -qi 'password is required\|not allowed\|not in the sudoers\|mot de passe\|est requis'" "sudo refusé"
ok "screen | grep -q \"tmp=\$(stat -c %i /tmp)\"" "le vrai /tmp (pas le /tmp privé du daemon)"

echo "== Redémarrage du daemon"
systemctl restart preview
for _ in $(seq 30); do systemctl is-active --quiet preview && break; sleep 0.5; done
sleep 2
ok "[ \"\$(unit_pid)\" = $pid ]" "serveur tmux inchangé"
ok "tm has-session -t '=$TAB'" "onglet toujours là"
ok "[ \"\$(tm display-message -p -t '=$TAB:' '#{pane_pid}')\" = $shell_pid ]" "même shell, même process"
tm send-keys -t "=$TAB:" ' echo "garde=$GARDE"' Enter
ok "wait_screen 'garde=$MARK'" "état du shell gardé (variable exportée avant)"
ok "screen | grep -q '$MARK-42'" "écran gardé"

echo "== Journaux"
sleep 1
ok "! journalctl -u preview --since '-10 min' --no-pager -o cat | grep -q '$MARK'" "rien de tapé dans le journal du daemon"
ok "! as_dev journalctl --user -u preview-shell --since '-10 min' --no-pager -o cat 2>/dev/null | grep -q '$MARK'" "rien dans le journal de l'unité du shell"
ok "! grep -rqs '$MARK' /home/$DEV/.local/state/preview/logs /home/$DEV/.local/state/preview/*.log 2>/dev/null" "rien dans les journaux de preview"

echo
echo "$checks vérifications, $bad échec(s)"
[ $bad = 0 ]
