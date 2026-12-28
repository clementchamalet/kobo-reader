#!/bin/sh
# Started from the menu of the Kobo software: stops it, opens the reader, then starts it again on exit.
D=/mnt/onboard/.adds/liseuse
if [ "$0" != /tmp/liseuse.sh ]; then # a copy off the disk: the original file can still be replaced
	cp "$0" /tmp/liseuse.sh && chmod +x /tmp/liseuse.sh && exec /tmp/liseuse.sh
fi
cd / # do not hold the disk
give_back() { killall -q -CONT nickel; exit 1; } # demarrer.sh may have frozen it
[ -x "$D/liseuse" ] || give_back
V="/tmp/liseuse.verrou.$(cut -c1-8 /proc/sys/kernel/random/boot_id)" # unique to this startup
mkdir "$V" 2>/dev/null || give_back
exec </dev/null >/dev/null 2>&1
export PATH=/sbin:/bin:/usr/sbin:/usr/bin:/usr/lib

# Variables of the Kobo software: Wi-Fi card, platform.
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
[ -n "$GOVERNOR" ] || GOVERNOR=$(cat $G/scaling_governor)
grep -q interactive $G/scaling_available_governors && echo interactive >$G/scaling_governor

cd "$D" || exit 1
J="$D/journal.txt"
[ "$(wc -c <"$J" 2>/dev/null || echo 0)" -gt 300000 ] && mv -f "$J" "$D/journal.avant.txt"
date >>"$J"
cp usb.sh /tmp/liseuse-usb.sh
i=0
CONNECT=
while [ $i -lt 3 ]; do
	./liseuse >>"$J" 2>&1
	c=$?
	echo "$(date): reader closed, code $c" >>"$J"
	[ $c = 3 ] && CONNECT=1
	[ $c = 0 ] || [ $c = 3 ] || [ $c = 4 ] && break
	i=$((i + 1))
	echo "unexpected stop no. $i" >>"$J"
	sleep 1
done
rm -f demarrage.essai
sync
if [ $c = 4 ]; then # long press on the button
	cd /
	poweroff
	exit
fi

cd /
if [ -n "$CONNECT" ]; then
	wifi_off
	killall -q -TERM dhcpcd
	. /tmp/liseuse-usb.sh
	share
	shared=$?
	cat $N >>"$J"
	if [ $shared = 0 ]; then
		if [ -e /mnt/onboard/.kobo/KoboRoot.tgz ]; then # installation left by the computer
			echo "usb: restarting to install" >>"$J"
			sync
			reboot
			exit
		fi
		rmdir "$V"
		export ROTATION GOVERNOR # those of the Kobo software, to give them back later
		exec /bin/sh "$D/lancer.sh"
	fi
fi

# Back to the Kobo software.
echo "$GOVERNOR" >$G/scaling_governor
echo "$ROTATION" >/sys/class/graphics/fb0/rotate
wifi_off
rmdir "$V"
if [ -e /etc/init.d/z-nickel-hardware-status ] || [ -e /etc/init.d/display-init.sh ]; then
	reboot # firmware of another generation: a restart is safer
	exit
fi
export LD_LIBRARY_PATH=/usr/local/Kobo QT_GSTREAMER_PLAYBIN_AUDIOSINK=alsasink
export QT_GSTREAMER_PLAYBIN_AUDIOSINK_DEVICE_PARAMETER=bluealsa:DEV=00:00:00:00:00:00
[ -e /etc/init.d/on-animator.sh ] && /etc/init.d/on-animator.sh &
rm -f /tmp/nickel-hardware-status # when plugging in, the system may have created a regular file there
mkfifo /tmp/nickel-hardware-status
/usr/local/Kobo/hindenburg >/dev/null 2>&1 &
LIBC_FATAL_STDERR_=1 /usr/local/Kobo/nickel -platform kobo -skipFontLoad >/dev/null 2>&1 &
udevadm trigger &

# Direct sharing failed: the Kobo software takes care of it, then the reader comes back.
[ -n "$CONNECT" ] || exit 0
idle=0
while mounted && [ $idle -lt 25 ]; do # never connected and unplugged for 25 s: come back too
	sleep 1
	if unplugged; then idle=$((idle + 1)); else idle=0; fi
done
while ! mounted; do sleep 1; done
sleep 6
for f in KoboRoot.tgz update.tar upgrade/u-boot.bin; do
	[ -e "/mnt/onboard/.kobo/$f" ] && exit 0 # an installation is about to restart the e-reader
done
exec /bin/sh "$D/lancer.sh"
