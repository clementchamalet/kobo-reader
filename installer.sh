#!/usr/bin/env bash
# Installe ou met à jour la liseuse depuis un ordinateur, Kobo branchée. Les livres ne sont pas touchés.
#
#   ./installer.sh KoboRoot.tgz     première fois : le fichier vient de github.com/pgaskin/NickelMenu/releases
#   ./installer.sh                  mises à jour
#
# Kobo ailleurs que dans /Volumes (Linux) : KOBO=/chemin/du/disque ./installer.sh
set -euo pipefail; umask 077
cd "$(dirname "$0")"
MENU="${1:-}"; DISQUE="${KOBO:-/Volumes/KOBOeReader}"; D="$DISQUE/.adds/liseuse"
[ -f "$DISQUE/.kobo/KoboReader.sqlite" ] || { echo "Kobo introuvable dans $DISQUE" >&2; exit 1; }
version="$(cut -d, -f3 "$DISQUE/.kobo/version")"; modele="$(cut -d, -f6 "$DISQUE/.kobo/version" | tail -c 4)"
[ "$modele" = 391 ] || { echo "Ce logiciel est fait pour la Clara BW (391), pas pour le modèle $modele" >&2; exit 1; }
case "$version" in 4.*) ;; *) echo "Firmware $version non pris en charge" >&2; exit 1 ;; esac
if [ ! -d "$DISQUE/.adds/nm" ] && [ -z "$MENU" ]; then echo "Première installation : donne le KoboRoot.tgz de NickelMenu" >&2; exit 1; fi
[ -z "$MENU" ] || tar tzf "$MENU" | grep -q 'libnm.so' || { echo "$MENU n'est pas NickelMenu" >&2; exit 1; }

copier() { cp -X "$1" "$2" 2>/dev/null || cp "$1" "$2"; }   # sans les attributs de macOS

tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$tmp/liseuse" .
go build -o "$tmp/preparer" .
neuf=; [ -f "$D/etat.json" ] || neuf=1
if [ -n "$neuf" ]; then
  sauvegarde="$PWD/sauvegardes/$(date +%Y%m%d-%H%M%S)"; mkdir -p "$sauvegarde"
  cp "$DISQUE/.kobo/KoboReader.sqlite" "$DISQUE/.kobo/Kobo/Kobo eReader.conf" "$sauvegarde/"
  "$tmp/preparer" preparer "$DISQUE" "$tmp/d"
  python3 outils/reprise.py "$sauvegarde/KoboReader.sqlite" "$DISQUE" "$tmp/d"
  "$tmp/preparer" lieux "$DISQUE" "$tmp/d"
else mkdir -p "$tmp/d"; fi
cp kobo/lancer.sh kobo/demarrer.sh kobo/usb.sh "$tmp/liseuse" "$tmp/d/"
# L'amorce s'installe dans le système de la Kobo, par le même mécanisme que NickelMenu ; à refaire si le logiciel Kobo change.
amorce="$version $(cat kobo/on-animator.sh kobo/amorce.sh kobo/99-liseuse.rules | shasum | cut -c1-12)"; racine=
if [ -n "$MENU" ] || [ "$(cat "$D/amorce" 2>/dev/null)" != "$amorce" ]; then
  racine="$tmp/KoboRoot.tgz"
  python3 outils/amorce.py kobo "$racine" ${MENU:+"$MENU"}
  [ -f "$D/amorce" ] || touch "$tmp/d/demarrage"     # ensuite, c'est le réglage « Au démarrage » qui décide
  echo "$amorce" >"$tmp/d/amorce"
fi
# Catalogue des livres à télécharger : complété ici s'il a plus d'un mois ; celui de la liseuse est gardé s'il est plus récent.
if [ -z "$(find donnees -name catalogue.tsv -mtime -30)" ]; then "$tmp/preparer" catalogue donnees || echo "Catalogue non mis à jour" >&2; fi
mkdir -p "$D" "$DISQUE/.adds/nm"
[ ! -f donnees/catalogue.tsv ] || COPYFILE_DISABLE=1 rsync -tu donnees/catalogue.tsv "$D/"
[ ! -f veille.jpg ] || COPYFILE_DISABLE=1 rsync -tu veille.jpg "$D/"   # ta photo de veille, si tu en veux une
[ ! -d veilles ] || COPYFILE_DISABLE=1 rsync -rtu veilles "$D/"         # ou plusieurs, tirées au hasard
COPYFILE_DISABLE=1 rsync -rt --inplace "$tmp/d/" "$D/"
copier kobo/menu "$DISQUE/.adds/nm/liseuse"
[ -z "$racine" ] || { copier "$racine" "$DISQUE/.kobo/KoboRoot.tgz"; cmp "$racine" "$DISQUE/.kobo/KoboRoot.tgz"; }
cmp "$tmp/liseuse" "$D/liseuse"
find "$DISQUE/.adds" -name '._*' -type f -delete   # doublons créés par macOS, que le menu pourrait lire
rm -f "$DISQUE/.kobo/._KoboRoot.tgz"
sync
if [ -n "$racine" ]; then echo "Copié. Éjecte la Kobo et débranche-la : elle redémarre pour s'installer, puis ouvre la liseuse."
else echo "Copié. Éjecte la Kobo, puis menu en bas à droite, « Liseuse », ou redémarre-la."; fi
