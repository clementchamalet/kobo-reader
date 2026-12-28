# Shares the disk with the computer without going through the Kobo software. Sourced by lancer.sh, with the reader closed.
# Same steps as KoboUSBMS on a MediaTek chip. share returns 0 if the disk came back, 1 if nothing was touched.
N=/tmp/liseuse-usb.txt
say() { echo "usb, $(cut -d' ' -f1 /proc/uptime) s: $*" >>$N; }
mounted() { grep -q ' /mnt/onboard ' /proc/mounts; }
unplugged() {
	for b in /sys/class/power_supply/bd71827_bat /sys/class/power_supply/battery; do
		[ -e $b/status ] && { [ "$(cat $b/status)" = Discharging ]; return; }
	done
	return 1
}

share() {
	: >$N
	C=/sys/kernel/config
	[ -d $C/usb_gadget ] || mount -t configfs none $C 2>/dev/null
	UDC=$(ls /sys/class/udc | head -n 1)
	set -- $(grep ' /mnt/onboard ' /proc/mounts)
	DISK=$1 OPTIONS=$4
	serial=$(cut -d, -f1 /mnt/onboard/.kobo/version)
	software=$(cut -d, -f3 /mnt/onboard/.kobo/version)
	if [ ! -d $C/usb_gadget ] || [ -z "$UDC" ] || [ ! -e "$DISK" ]; then
		say "cannot share: controller '$UDC', disk '$DISK'"
		return 1
	fi

	sync
	i=0
	until umount /mnt/onboard 2>/dev/null; do
		i=$((i + 1))
		if [ $i -gt 20 ]; then
			for p in /proc/[0-9]*; do
				{ ls -l $p/cwd $p/exe $p/fd; cat $p/maps; } 2>/dev/null | grep -q /mnt/onboard && say "disk held by $(cat $p/comm)"
			done
			return 1
		fi
		usleep 250000
	done

	G1=$C/usb_gadget/g1
	mkdir -p $G1/strings/0x409 $G1/configs/c.1/strings/0x409 $G1/functions/mass_storage.0
	[ -z "$(cat $G1/UDC 2>/dev/null)" ] || echo "" >$G1/UDC
	echo 0x2237 >$G1/idVendor
	echo 0x4237 >$G1/idProduct
	echo "$serial" >$G1/strings/0x409/serialnumber
	echo Kobo >$G1/strings/0x409/manufacturer
	echo "eReader-$software" >$G1/strings/0x409/product
	echo KOBOeReader >$G1/configs/c.1/strings/0x409/configuration
	L1=$G1/functions/mass_storage.0/lun.0
	echo "$DISK" >$L1/file
	[ -L $G1/configs/c.1/mass_storage.0 ] || ln -s $G1/functions/mass_storage.0 $G1/configs/c.1
	echo "$UDC" >$G1/UDC
	if [ "$(cat $G1/UDC)" = "$UDC" ] && [ -n "$(cat $L1/file)" ]; then
		say "disk $DISK shared"
		n=0
		while :; do
			sleep 1
			[ -n "$(cat $L1/file)" ] || { END=ejected; break; } # ejecting empties this file
			if unplugged; then n=$((n + 1)); else n=0; fi
			[ $n -lt 3 ] || { END=unplugged; break; }
		done
	else
		END=failed
	fi
	say "end of sharing: $END"

	echo "" >$G1/UDC
	rm -f $G1/configs/c.1/mass_storage.0
	rmdir $G1/configs/c.1/strings/0x409 $G1/configs/c.1 $G1/functions/mass_storage.0 $G1/strings/0x409 $G1 2>/dev/null
	[ $END = unplugged ] && dosfsck -a -w "$DISK" >/dev/null 2>&1 # removed without ejecting
	mount -t vfat -o "$OPTIONS" "$DISK" /mnt/onboard ||
		{ dosfsck -a -w "$DISK" >/dev/null 2>&1; mount -t vfat -o noatime,nodiratime,shortname=mixed,utf8 "$DISK" /mnt/onboard; }
	mounted || reboot # startup repairs and mounts the disk
	say "disk mounted again"
	[ $END != failed ]
}
