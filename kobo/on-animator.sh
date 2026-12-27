#!/bin/sh
# Animation de démarrage d'origine, précédée du lancement de la liseuse. Une mise à jour du logiciel Kobo remet l'original.
[ -x /usr/local/liseuse/amorce.sh ] && /usr/local/liseuse/amorce.sh animation

PRODUCT="$(/bin/sh /bin/kobo_config.sh)"
[ "${PRODUCT}" != "trilogy" ] && PREFIX="${PRODUCT}-"
COLOR="OFF"
if [ -e "/dev/mmcblk0p6" ]; then
	COLOR="$(ntx_hwconfig -S 1 -p /dev/mmcblk0p6 EPD_Flags CFA)"
fi
PARTIAL_UPDATE=1
[ "${COLOR}" = "ON" ] && PARTIAL_UPDATE=0
i=0
while true; do
	i=$(((i + 1) % 11))
	image="/etc/images/${PREFIX}on-${i}.raw.gz"
	if [ -s "${image}" ]; then
		zcat "${image}" | /usr/local/Kobo/pickel showpic ${PARTIAL_UPDATE}
		PARTIAL_UPDATE=1
		usleep 250000
	fi
done
