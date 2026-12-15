#!/usr/bin/env bash
# Hook « Stop » de Claude Code, facultatif : à la fin de chaque tour, recompile
# les projets artifact. En cas d'échec, renvoie l'erreur à Claude (code 2) pour
# qu'il corrige. Une seule fois par tour : si Claude est déjà relancé par ce
# hook (stop_hook_active), on le laisse s'arrêter.
#
# Dans ~/.claude/settings.json (ou .claude/settings.json du projet) :
#   { "hooks": { "Stop": [ { "hooks": [ { "type": "command",
#       "command": "/home/dev/preview/integrations/claude/stop-hook.sh" } ] } ] } }
set -u

input=$(cat)
if printf '%s' "$input" | grep -Eq '"stop_hook_active"[[:space:]]*:[[:space:]]*true'; then
  exit 0
fi

# Le hook tourne dans le dossier du projet. Sans preview.yml artifact, rien à faire.
dir=$PWD
while [ "$dir" != / ] && [ ! -f "$dir/preview.yml" ]; do dir=$(dirname "$dir"); done
[ -f "$dir/preview.yml" ] || exit 0
grep -Eq '^type:[[:space:]]*artifact[[:space:]]*$' "$dir/preview.yml" || exit 0

if out=$(cd "$dir" && preview reload 2>&1); then
  exit 0
fi
{
  echo "La compilation de la preview a échoué après tes modifications. Corrige, puis lance \`preview reload\`."
  printf '%s\n' "$out" | tail -n 60
} >&2
exit 2
