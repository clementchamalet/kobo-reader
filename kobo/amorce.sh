#!/bin/sh
# Installed in the Kobo system, called at startup from two places (animation and udev): the first one is enough.
# Waits for the disk to be mounted, then hands over to demarrer.sh, which is updated by a plain copy.
export PATH=/sbin:/bin:/usr/sbin:/usr/bin:/usr/lib
T=/tmp/liseuse-amorce.txt
note() { echo "startup, $(cut -d' ' -f1 /proc/uptime) s: $*" >>$T; }
note "called by $1"
mkdir "/tmp/liseuse-amorce.$(cut -c1-8 /proc/sys/kernel/random/boot_id)" 2>/dev/null || exit 0
(
	cd /
	i=0
	while ! grep -q ' /mnt/onboard ' /proc/mounts; do
		i=$((i + 1))
		[ $i -gt 120 ] && exit 0
		sleep 1
	done
	note "disk mounted"
	[ -f /mnt/onboard/.adds/liseuse/demarrer.sh ] || exit 0
	cp /mnt/onboard/.adds/liseuse/demarrer.sh "/tmp/liseuse-demarrer.$1.sh"
	exec /bin/sh "/tmp/liseuse-demarrer.$1.sh"
) </dev/null >/dev/null 2>&1 &
