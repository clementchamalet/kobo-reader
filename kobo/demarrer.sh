#!/bin/sh
# Lancé par amorce.sh à chaque démarrage : ouvre la liseuse dès que le logiciel Kobo a fini d'initialiser l'appareil.
# Le logiciel Kobo reste maître si : le câble est branché, « demarrage » n'existe pas, ou le démarrage précédent n'a pas abouti.
D=/mnt/onboard/.adds/liseuse
T=/tmp/liseuse-amorce.txt
note() { echo "démarrage, $(cut -d' ' -f1 /proc/uptime) s : $*" >>$T; }
finir() { # raison
	note "$1"
	killall -q -CONT nickel
	grep -q ' /mnt/onboard ' /proc/mounts && cat $T >>"$D/journal.txt" && sync
	exit 0
}
# /tmp peut avoir été remplacé entre les deux appels : le verrou se prend ici aussi.
mkdir "/tmp/liseuse-demarrer.$(cut -c1-8 /proc/sys/kernel/random/boot_id)" 2>/dev/null || exit 0
[ -e "$D/demarrage" ] || finir "désactivé dans les réglages"

[ -x "$D/liseuse" ] || finir "liseuse absente"

i=0
while [ -z "$(pidof nickel)" ]; do
	i=$((i + 1))
	[ $i -gt 600 ] && finir "logiciel Kobo jamais lancé"
	usleep 200000
done
note "logiciel Kobo lancé"
# Il arrête l'animation de démarrage quand il est prêt : on le fige aussitôt, avant que son accueil s'affiche.
i=0
while [ -n "$(pidof on-animator.sh)" ] && [ $i -lt 600 ]; do
	i=$((i + 1))
	usleep 100000
done
[ $i -gt 0 ] || sleep 14 # animation introuvable : large marge
killall -q -STOP nickel
note "logiciel Kobo prêt"

for b in /sys/class/power_supply/bd71827_bat /sys/class/power_supply/battery; do
	[ -e $b/status ] && S=$(cat $b/status) && break
done
note "batterie : $S"
[ -z "$S" ] || [ "$S" = Discharging ] || finir "câble branché, logiciel Kobo"
grep -q ' /mnt/onboard ' /proc/mounts || finir "disque absent"
if [ -e "$D/demarrage.essai" ]; then
	rm -f "$D/demarrage.essai"
	finir "le précédent n'a pas abouti, logiciel Kobo"
fi
: >"$D/demarrage.essai" # effacé par la liseuse au premier toucher
note "ouverture de la liseuse"
cat $T >>"$D/journal.txt"
sync
exec /bin/sh "$D/lancer.sh"
