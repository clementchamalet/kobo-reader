#!/usr/bin/env bash
# Installs or updates the reader from a computer, with the Kobo plugged in. Books are left untouched.
#
#   ./install.sh KoboRoot.tgz     first time: the file comes from github.com/pgaskin/NickelMenu/releases
#   ./install.sh                  updates
#
# Kobo mounted elsewhere than in /Volumes (Linux): KOBO=/path/to/disk ./install.sh
set -euo pipefail; umask 077
cd "$(dirname "$0")"
MENU="${1:-}"; DISK="${KOBO:-/Volumes/KOBOeReader}"; D="$DISK/.adds/liseuse"
[ -f "$DISK/.kobo/KoboReader.sqlite" ] || { echo "No Kobo found in $DISK" >&2; exit 1; }
version="$(cut -d, -f3 "$DISK/.kobo/version")"; model="$(cut -d, -f6 "$DISK/.kobo/version" | tail -c 4)"
[ "$model" = 391 ] || { echo "This software is made for the Clara BW (391), not for model $model" >&2; exit 1; }
case "$version" in 4.*) ;; *) echo "Unsupported firmware: $version" >&2; exit 1 ;; esac
if [ ! -d "$DISK/.adds/nm" ] && [ -z "$MENU" ]; then echo "First installation: pass the KoboRoot.tgz of NickelMenu" >&2; exit 1; fi
[ -z "$MENU" ] || tar tzf "$MENU" | grep -q 'libnm.so' || { echo "$MENU is not NickelMenu" >&2; exit 1; }

copy() { cp -X "$1" "$2" 2>/dev/null || cp "$1" "$2"; }   # without the macOS attributes

tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$tmp/liseuse" .
go build -o "$tmp/host" .
fresh=; [ -f "$D/etat.json" ] || fresh=1
if [ -n "$fresh" ]; then
  backup="$PWD/backups/$(date +%Y%m%d-%H%M%S)"; mkdir -p "$backup"
  cp "$DISK/.kobo/KoboReader.sqlite" "$DISK/.kobo/Kobo/Kobo eReader.conf" "$backup/"
  "$tmp/host" prepare "$DISK" "$tmp/d"
  python3 tools/import_history.py "$backup/KoboReader.sqlite" "$DISK" "$tmp/d"
  "$tmp/host" places "$DISK" "$tmp/d"
else mkdir -p "$tmp/d"; fi
cp kobo/lancer.sh kobo/demarrer.sh kobo/usb.sh "$tmp/liseuse" "$tmp/d/"
# The boot hook goes in the Kobo system, through the same mechanism as NickelMenu; to redo if the Kobo software changes.
hook="$version $(cat kobo/on-animator.sh kobo/amorce.sh kobo/99-liseuse.rules | shasum | cut -c1-12)"; root=
if [ -n "$MENU" ] || [ "$(cat "$D/amorce" 2>/dev/null)" != "$hook" ]; then
  root="$tmp/KoboRoot.tgz"
  python3 tools/boot_package.py kobo "$root" ${MENU:+"$MENU"}
  [ -f "$D/amorce" ] || touch "$tmp/d/demarrage"     # afterwards, the "Au démarrage" setting decides
  echo "$hook" >"$tmp/d/amorce"
fi
# Catalog of books to download: completed here if more than a month old; the one on the e-reader is kept if it is newer.
if [ -z "$(find data -name catalogue.tsv -mtime -30)" ]; then "$tmp/host" catalog data || echo "Catalog not updated" >&2; fi
mkdir -p "$D" "$DISK/.adds/nm"
[ ! -f data/catalogue.tsv ] || COPYFILE_DISABLE=1 rsync -tu data/catalogue.tsv "$D/"
[ ! -f veille.jpg ] || COPYFILE_DISABLE=1 rsync -tu veille.jpg "$D/"   # your sleep photo, if you want one
[ ! -d veilles ] || COPYFILE_DISABLE=1 rsync -rtu veilles "$D/"         # or several, picked at random
COPYFILE_DISABLE=1 rsync -rt --inplace "$tmp/d/" "$D/"
copy kobo/menu "$DISK/.adds/nm/liseuse"
[ -z "$root" ] || { copy "$root" "$DISK/.kobo/KoboRoot.tgz"; cmp "$root" "$DISK/.kobo/KoboRoot.tgz"; }
cmp "$tmp/liseuse" "$D/liseuse"
find "$DISK/.adds" -name '._*' -type f -delete   # duplicates created by macOS, which the menu could read
rm -f "$DISK/.kobo/._KoboRoot.tgz"
sync
if [ -n "$root" ]; then echo "Copied. Eject the Kobo and unplug it: it restarts to install, then opens the reader."
else echo "Copied. Eject the Kobo, then use the bottom right menu, \"Liseuse\", or restart it."; fi
