#!/bin/sh
# Installé dans le système de la Kobo, appelé au démarrage par deux chemins (animation et udev) : le premier arrivé suffit.
# Attend que le disque soit monté, puis passe la main à demarrer.sh, qui se met à jour par simple copie.
export PATH=/sbin:/bin:/usr/sbin:/usr/bin:/usr/lib
T=/tmp/liseuse-amorce.txt
note() { echo "démarrage, $(cut -d' ' -f1 /proc/uptime) s : $*" >>$T; }
note "appel par $1"
mkdir "/tmp/liseuse-amorce.$(cut -c1-8 /proc/sys/kernel/random/boot_id)" 2>/dev/null || exit 0
(
	cd /
	i=0
	while ! grep -q ' /mnt/onboard ' /proc/mounts; do
		i=$((i + 1))
		[ $i -gt 120 ] && exit 0
		sleep 1
	done
	note "disque monté"
	[ -f /mnt/onboard/.adds/liseuse/demarrer.sh ] || exit 0
	cp /mnt/onboard/.adds/liseuse/demarrer.sh "/tmp/liseuse-demarrer.$1.sh"
	exec /bin/sh "/tmp/liseuse-demarrer.$1.sh"
) </dev/null >/dev/null 2>&1 &
