#!/bin/sh
# Started by amorce.sh at each startup: opens the reader as soon as the Kobo software has initialized the device.
# The Kobo software stays in charge if the cable is plugged in, "demarrage" does not exist, or the previous startup failed.
D=/mnt/onboard/.adds/liseuse
T=/tmp/liseuse-amorce.txt
note() { echo "startup, $(cut -d' ' -f1 /proc/uptime) s: $*" >>$T; }
give_up() { # reason
	note "$1"
	killall -q -CONT nickel
	grep -q ' /mnt/onboard ' /proc/mounts && cat $T >>"$D/journal.txt" && sync
	exit 0
}
# /tmp may have been replaced between the two calls: the lock is taken here too.
mkdir "/tmp/liseuse-demarrer.$(cut -c1-8 /proc/sys/kernel/random/boot_id)" 2>/dev/null || exit 0
[ -e "$D/demarrage" ] || give_up "disabled in the settings"

[ -x "$D/liseuse" ] || give_up "reader missing"

i=0
while [ -z "$(pidof nickel)" ]; do
	i=$((i + 1))
	[ $i -gt 600 ] && give_up "Kobo software never started"
	usleep 200000
done
note "Kobo software started"
# It stops the startup animation when ready: freeze it at once, before its home screen shows.
i=0
while [ -n "$(pidof on-animator.sh)" ] && [ $i -lt 600 ]; do
	i=$((i + 1))
	usleep 100000
done
[ $i -gt 0 ] || sleep 14 # animation not found: wide margin
killall -q -STOP nickel
note "Kobo software ready"

for b in /sys/class/power_supply/bd71827_bat /sys/class/power_supply/battery; do
	[ -e $b/status ] && S=$(cat $b/status) && break
done
note "battery: $S"
[ -z "$S" ] || [ "$S" = Discharging ] || give_up "cable plugged in, Kobo software"
grep -q ' /mnt/onboard ' /proc/mounts || give_up "disk missing"
if [ -e "$D/demarrage.essai" ]; then
	rm -f "$D/demarrage.essai"
	give_up "previous startup failed, Kobo software"
fi
: >"$D/demarrage.essai" # removed by the reader at the first touch
note "opening the reader"
cat $T >>"$D/journal.txt"
sync
exec /bin/sh "$D/lancer.sh"
