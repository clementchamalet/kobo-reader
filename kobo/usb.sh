# Partage le disque avec l'ordinateur sans passer par le logiciel Kobo. Lu par lancer.sh, liseuse fermée.
# Mêmes étapes que KoboUSBMS sur puce MediaTek. partager rend 0 si le disque est revenu, 1 si rien n'a été touché.
N=/tmp/liseuse-usb.txt
dire() { echo "usb, $(cut -d' ' -f1 /proc/uptime) s : $*" >>$N; }
monte() { grep -q ' /mnt/onboard ' /proc/mounts; }
debranche() {
	for b in /sys/class/power_supply/bd71827_bat /sys/class/power_supply/battery; do
		[ -e $b/status ] && { [ "$(cat $b/status)" = Discharging ]; return; }
	done
	return 1
}

partager() {
	: >$N
	C=/sys/kernel/config
	[ -d $C/usb_gadget ] || mount -t configfs none $C 2>/dev/null
	UDC=$(ls /sys/class/udc | head -n 1)
	set -- $(grep ' /mnt/onboard ' /proc/mounts)
	DISQUE=$1 OPTIONS=$4
	serie=$(cut -d, -f1 /mnt/onboard/.kobo/version)
	logiciel=$(cut -d, -f3 /mnt/onboard/.kobo/version)
	if [ ! -d $C/usb_gadget ] || [ -z "$UDC" ] || [ ! -e "$DISQUE" ]; then
		dire "partage impossible : contrôleur « $UDC », disque « $DISQUE »"
		return 1
	fi

	sync
	i=0
	until umount /mnt/onboard 2>/dev/null; do
		i=$((i + 1))
		if [ $i -gt 20 ]; then
			for p in /proc/[0-9]*; do
				{ ls -l $p/cwd $p/exe $p/fd; cat $p/maps; } 2>/dev/null | grep -q /mnt/onboard && dire "disque retenu par $(cat $p/comm)"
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
	echo "$serie" >$G1/strings/0x409/serialnumber
	echo Kobo >$G1/strings/0x409/manufacturer
	echo "eReader-$logiciel" >$G1/strings/0x409/product
	echo KOBOeReader >$G1/configs/c.1/strings/0x409/configuration
	L1=$G1/functions/mass_storage.0/lun.0
	echo "$DISQUE" >$L1/file
	[ -L $G1/configs/c.1/mass_storage.0 ] || ln -s $G1/functions/mass_storage.0 $G1/configs/c.1
	echo "$UDC" >$G1/UDC
	if [ "$(cat $G1/UDC)" = "$UDC" ] && [ -n "$(cat $L1/file)" ]; then
		dire "disque $DISQUE partagé"
		n=0
		while :; do
			sleep 1
			[ -n "$(cat $L1/file)" ] || { FIN=ejectee; break; } # l'éjection vide ce fichier
			if debranche; then n=$((n + 1)); else n=0; fi
			[ $n -lt 3 ] || { FIN=debranchee; break; }
		done
	else
		FIN=echec
	fi
	dire "fin du partage : $FIN"

	echo "" >$G1/UDC
	rm -f $G1/configs/c.1/mass_storage.0
	rmdir $G1/configs/c.1/strings/0x409 $G1/configs/c.1 $G1/functions/mass_storage.0 $G1/strings/0x409 $G1 2>/dev/null
	[ $FIN = debranchee ] && dosfsck -a -w "$DISQUE" >/dev/null 2>&1 # retirée sans éjection
	mount -t vfat -o "$OPTIONS" "$DISQUE" /mnt/onboard ||
		{ dosfsck -a -w "$DISQUE" >/dev/null 2>&1; mount -t vfat -o noatime,nodiratime,shortname=mixed,utf8 "$DISQUE" /mnt/onboard; }
	monte || reboot # le démarrage répare et remonte le disque
	dire "disque remonté"
	[ $FIN != echec ]
}
