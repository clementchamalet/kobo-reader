#!/bin/sh
# Lancé depuis le menu du logiciel Kobo : l'arrête, ouvre la liseuse, puis le relance quand on la quitte.
D=/mnt/onboard/.adds/liseuse
if [ "$0" != /tmp/liseuse.sh ]; then # une copie hors du disque : le fichier d'origine reste remplaçable
	cp "$0" /tmp/liseuse.sh && chmod +x /tmp/liseuse.sh && exec /tmp/liseuse.sh
fi
cd / # ne pas retenir le disque
rendre() { killall -q -CONT nickel; exit 1; } # demarrer.sh a pu le figer
[ -x "$D/liseuse" ] || rendre
V="/tmp/liseuse.verrou.$(cut -c1-8 /proc/sys/kernel/random/boot_id)" # propre à ce démarrage
mkdir "$V" 2>/dev/null || rendre
exec </dev/null >/dev/null 2>&1
export PATH=/sbin:/bin:/usr/sbin:/usr/bin:/usr/lib

# Variables du logiciel Kobo : carte Wi-Fi, plateforme.
P=$(pidof -s nickel)
if [ -n "$P" ]; then
	tr '\0' '\n' <"/proc/$P/environ" | grep -E '^(DBUS_SESSION_BUS_ADDRESS|NICKEL_HOME|WIFI_MODULE|INTERFACE|PLATFORM|PRODUCT|LANG)=' >/tmp/liseuse.env
	while IFS= read -r l; do export "${l?}"; done </tmp/liseuse.env
fi

sync
killall -q -TERM nickel hindenburg sickel fickel strickel fontickel adobehost foxitpdf iink dhcpcd-dbus dhcpcd bluealsa bluetoothd fmon
killall -q -CONT nickel
i=0
while pkill -0 nickel && [ $i -lt 16 ]; do
	usleep 250000
	i=$((i + 1))
done
rm -f /tmp/nickel-hardware-status

wifi_off() {
	[ -n "$INTERFACE" ] && [ -e "/sys/class/net/$INTERFACE" ] || return
	killall -q -TERM udhcpc
	wpa_cli -i "$INTERFACE" terminate >/dev/null 2>&1
	ifconfig "$INTERFACE" down
	[ -e /dev/wmtWifi ] && echo 0 >/dev/wmtWifi
}
wifi_off

[ -n "$ROTATION" ] || ROTATION=$(cat /sys/class/graphics/fb0/rotate)
G=/sys/devices/system/cpu/cpufreq/policy0
[ -d "$G" ] || G=/sys/devices/system/cpu/cpu0/cpufreq
[ -n "$REGIME" ] || REGIME=$(cat $G/scaling_governor)
grep -q interactive $G/scaling_available_governors && echo interactive >$G/scaling_governor

cd "$D" || exit 1
J="$D/journal.txt"
[ "$(wc -c <"$J" 2>/dev/null || echo 0)" -gt 300000 ] && mv -f "$J" "$D/journal.avant.txt"
date >>"$J"
cp usb.sh /tmp/liseuse-usb.sh
i=0
CONNECTER=
while [ $i -lt 3 ]; do
	./liseuse >>"$J" 2>&1
	c=$?
	echo "$(date) : liseuse fermée, code $c" >>"$J"
	[ $c = 3 ] && CONNECTER=1
	[ $c = 0 ] || [ $c = 3 ] || [ $c = 4 ] && break
	i=$((i + 1))
	echo "arrêt inattendu n° $i" >>"$J"
	sleep 1
done
rm -f demarrage.essai
sync
if [ $c = 4 ]; then # appui long sur le bouton
	cd /
	poweroff
	exit
fi

cd /
if [ -n "$CONNECTER" ]; then
	wifi_off
	killall -q -TERM dhcpcd
	. /tmp/liseuse-usb.sh
	partager
	fait=$?
	cat $N >>"$J"
	if [ $fait = 0 ]; then
		if [ -e /mnt/onboard/.kobo/KoboRoot.tgz ]; then # installation déposée par l'ordinateur
			echo "usb : redémarrage pour installer" >>"$J"
			sync
			reboot
			exit
		fi
		rmdir "$V"
		export ROTATION REGIME # ceux du logiciel Kobo, pour les lui rendre plus tard
		exec /bin/sh "$D/lancer.sh"
	fi
fi

# Retour au logiciel Kobo.
echo "$REGIME" >$G/scaling_governor
echo "$ROTATION" >/sys/class/graphics/fb0/rotate
wifi_off
rmdir "$V"
if [ -e /etc/init.d/z-nickel-hardware-status ] || [ -e /etc/init.d/display-init.sh ]; then
	reboot # firmware d'une autre génération : un redémarrage est plus sûr
	exit
fi
export LD_LIBRARY_PATH=/usr/local/Kobo QT_GSTREAMER_PLAYBIN_AUDIOSINK=alsasink
export QT_GSTREAMER_PLAYBIN_AUDIOSINK_DEVICE_PARAMETER=bluealsa:DEV=00:00:00:00:00:00
[ -e /etc/init.d/on-animator.sh ] && /etc/init.d/on-animator.sh &
rm -f /tmp/nickel-hardware-status # au branchement, le système a pu y créer un fichier ordinaire
mkfifo /tmp/nickel-hardware-status
/usr/local/Kobo/hindenburg >/dev/null 2>&1 &
LIBC_FATAL_STDERR_=1 /usr/local/Kobo/nickel -platform kobo -skipFontLoad >/dev/null 2>&1 &
udevadm trigger &

# Partage direct impossible : le logiciel Kobo s'en charge, puis la liseuse revient.
[ -n "$CONNECTER" ] || exit 0
sans=0
while monte && [ $sans -lt 25 ]; do # jamais connectée et débranchée depuis 25 s : on revient aussi
	sleep 1
	if debranche; then sans=$((sans + 1)); else sans=0; fi
done
while ! monte; do sleep 1; done
sleep 6
for f in KoboRoot.tgz update.tar upgrade/u-boot.bin; do
	[ -e "/mnt/onboard/.kobo/$f" ] && exit 0 # une installation va redémarrer la liseuse
done
exec /bin/sh "$D/lancer.sh"
