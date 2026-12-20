#!/usr/bin/env bash
# preview : installation en une ligne, sur un serveur Debian ou Ubuntu.
#
#   curl -fsSL https://raw.githubusercontent.com/Aiola13/preview/main/install.sh | sudo bash
#
# Ce script télécharge la dernière version publiée (binaires précompilés et
# scripts), vérifie sa somme SHA-256, la pose dans /usr/local/share/preview,
# puis lance l'installation guidée (deploy/install.sh setup), qui montre ce
# qu'elle va faire et demande confirmation avant de toucher au système.
# Relancée, la même commande met à jour.
#
# Pour le lire avant de le lancer :
#   curl -fsSLo install.sh https://raw.githubusercontent.com/Aiola13/preview/main/install.sh
#   less install.sh && sudo bash install.sh
#
# Variables :
#   PREVIEW_VERSION=v0.1.0       une version précise (par défaut : la dernière)
#   PREVIEW_ENDPOINT=<nom|IP>    l'adresse publique, si le serveur est derrière un NAT
#   PREVIEW_ARCHIVE=<fichier>    une archive déjà téléchargée (avec PREVIEW_SUMS=<SHA256SUMS>)
#   PREVIEW_NONINTERACTIVE=1     sans questions : installe tout (all), sans mots de passe
#                                ni appareil ni pare-feu, à finir avec preview-install setup
#
# Tout est dans une fonction : un téléchargement coupé en route n'exécute rien.
set -euo pipefail

main() {
  local slug=Aiola13/preview dest=/usr/local/share/preview
  local version=${PREVIEW_VERSION:-latest} arch base tmp file

  die() { echo "preview : $*" >&2; exit 1; }

  [ "$(id -u)" -eq 0 ] || die "à lancer en root : curl -fsSL https://raw.githubusercontent.com/$slug/main/install.sh | sudo bash"
  [ -r /etc/os-release ] || die "système inconnu : Debian ou Ubuntu attendu"
  # shellcheck disable=SC1091
  case "$(. /etc/os-release; echo " ${ID:-} ${ID_LIKE:-} ")" in
    *" debian "*|*" ubuntu "*) ;;
    *) die "Debian ou Ubuntu attendu" ;;
  esac
  [ -d /run/systemd/system ] || die "systemd attendu"
  command -v curl >/dev/null || die "curl attendu"
  case "$(dpkg --print-architecture)" in
    arm64) arch=arm64 ;;
    amd64) arch=amd64 ;;
    *) die "architecture non prise en charge : $(dpkg --print-architecture)" ;;
  esac
  [[ $version == latest || $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "version invalide : $version"

  file=preview-linux-$arch.tar.gz
  tmp=$(mktemp -d)
  # shellcheck disable=SC2064 # le chemin est fixé maintenant, tmp étant local
  trap "rm -rf -- '$tmp'" EXIT

  if [ -n "${PREVIEW_ARCHIVE:-}" ]; then
    [ -n "${PREVIEW_SUMS:-}" ] || die "PREVIEW_ARCHIVE demande aussi PREVIEW_SUMS"
    cp -- "$PREVIEW_ARCHIVE" "$tmp/$file"
    cp -- "$PREVIEW_SUMS" "$tmp/SHA256SUMS"
  else
    if [ "$version" = latest ]; then base=https://github.com/$slug/releases/latest/download
    else base=https://github.com/$slug/releases/download/$version; fi
    echo "téléchargement de $file ($version)"
    curl -fsSL --proto '=https' --tlsv1.2 -o "$tmp/$file" "$base/$file"
    curl -fsSL --proto '=https' --tlsv1.2 -o "$tmp/SHA256SUMS" "$base/SHA256SUMS"
  fi
  (cd "$tmp" && grep -E "  $file\$" SHA256SUMS | sha256sum -c --quiet -) || die "somme SHA-256 incorrecte : archive refusée"

  mkdir "$tmp/x"
  tar -xzf "$tmp/$file" -C "$tmp/x" --no-same-owner
  [ -x "$tmp/x/preview/bin/preview" ] && [ -x "$tmp/x/preview/deploy/install.sh" ] || die "archive incomplète"

  # Remplacement d'un bloc : l'ancienne version reste en place jusqu'au dernier moment.
  chown -R root:root "$tmp/x/preview"
  chmod -R u=rwX,go=rX "$tmp/x/preview"
  if [ -d "$dest" ]; then
    rm -rf -- "$dest.old"
    mv -- "$dest" "$dest.old"
  fi
  mv -- "$tmp/x/preview" "$dest"
  rm -rf -- "$dest.old"
  ln -sfn "$dest/deploy/install.sh" /usr/local/sbin/preview-install
  echo "preview $(cat "$dest/VERSION") posé dans $dest (commande : preview-install)"

  # Les questions se posent au terminal, même quand le script arrive par un tube.
  if [ -z "${PREVIEW_NONINTERACTIVE:-}" ] && (exec </dev/tty) 2>/dev/null; then
    "$dest/deploy/install.sh" setup </dev/tty
  else
    # check échoue au moins sur le mot de passe de l'interface : c'est setup qui le demande.
    local rc=0
    "$dest/deploy/install.sh" all || rc=$?
    echo "Reste à faire, dans un terminal : sudo preview-install setup (mots de passe, premier appareil, pare-feu)"
    return $rc
  fi
}

main "$@"
