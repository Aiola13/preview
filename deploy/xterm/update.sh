#!/usr/bin/env bash
# Met à jour xterm.js embarqué dans le binaire (internal/daemon/web/vendor),
# depuis les versions fixées dans package.json. Lancé avec l'utilisateur dev.
# Le dossier porte la version : le navigateur peut garder les fichiers en cache.
#
#   deploy/xterm/update.sh
set -euo pipefail
cd "$(dirname "$0")"
npm ci --ignore-scripts --no-audit --no-fund
v=$(node -p 'require("./node_modules/@xterm/xterm/package.json").version')
f=$(node -p 'require("./node_modules/@xterm/addon-fit/package.json").version')
web=../../internal/daemon/web/vendor
rm -rf -- "$web"
dst=$web/xterm-$v
mkdir -p "$dst"
cp node_modules/@xterm/xterm/lib/xterm.js node_modules/@xterm/xterm/css/xterm.css "$dst/"
cp node_modules/@xterm/addon-fit/lib/addon-fit.js "$dst/addon-fit.js"
cp node_modules/@xterm/xterm/LICENSE "$dst/LICENSE"
# Les sources de ces fichiers pointent vers des .map absents : on retire le lien.
sed -i '/^\/\/# sourceMappingURL=/d' "$dst/xterm.js" "$dst/addon-fit.js"
printf 'xterm.js %s, addon-fit %s (npm, licence MIT : LICENSE)\n' "$v" "$f" > "$dst/VERSION"
echo "xterm.js $v et addon-fit $f copiés dans $dst"
