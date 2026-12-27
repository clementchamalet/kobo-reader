package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// Kobo Clara BW (MediaTek, pilote hwtcon). Constantes tirées de l'en-tête du noyau de Kobo.
const (
	lireVariable   = 0x4600
	ecrireVariable = 0x4601
	lireFixe       = 0x4602
	envoyer        = 0x40000000 | 36<<16 | 'F'<<8 | 0x2E
	attendreFin    = 0xC0000000 | 8<<16 | 'F'<<8 | 0x2F
	attendreEnvoi  = 0x40000000 | 4<<16 | 'F'<<8 | 0x37

	ondeDU     = 1
	ondeGC16   = 2
	ondeGL16   = 3
	ondeREAGL  = 4
	ondeGCK16  = 8
	ondeGLKW16 = 9
	ondeAuto   = 257
)

type Kobo struct {
	fb        *os.File
	mem       []byte
	pas       int // octets par ligne
	marque    uint32
	epdc      *os.File
	doigts    chan contact
	boutons   chan touche
	reveil    atomic.Int64
	batterieP string
	intensite int
}

func ioctl(f *os.File, n uintptr, p unsafe.Pointer) error {
	for {
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), n, uintptr(p))
		if e == syscall.EINTR {
			continue
		}
		if e != 0 {
			return e
		}
		return nil
	}
}

func ouvrirAppareil() (Appareil, error) {
	k := &Kobo{doigts: make(chan contact, 256), boutons: make(chan touche, 16)}
	var err error
	if k.fb, err = os.OpenFile("/dev/fb0", os.O_RDWR, 0); err != nil {
		return nil, err
	}
	var v [160]byte
	var f [128]byte
	if err = ioctl(k.fb, lireVariable, unsafe.Pointer(&v)); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	if r := le.Uint32(v[136:]); r != 3 { // 3 : portrait
		le.PutUint32(v[136:], 3)
		if err = ioctl(k.fb, ecrireVariable, unsafe.Pointer(&v)); err != nil {
			return nil, err
		}
		ioctl(k.fb, lireVariable, unsafe.Pointer(&v))
	}
	if err = ioctl(k.fb, lireFixe, unsafe.Pointer(&f)); err != nil {
		return nil, err
	}
	w, h, bpp := le.Uint32(v[0:]), le.Uint32(v[4:]), le.Uint32(v[24:])
	taille := int(le.Uint32(f[20:]))
	k.pas = int(le.Uint32(f[44:]))
	noter("écran", w, h, bpp, "ligne", k.pas, "mémoire", taille, "rotation", le.Uint32(v[136:]))
	if w != L || h != H || bpp != 32 || taille < k.pas*H {
		return nil, fmt.Errorf("écran inattendu : %d×%d, %d bits", w, h, bpp)
	}
	if k.mem, err = syscall.Mmap(int(k.fb.Fd()), 0, taille, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED); err != nil {
		return nil, err
	}
	k.epdc, _ = os.OpenFile("/proc/hwtcon/cmd", os.O_WRONLY, 0)
	for _, p := range []string{"/sys/class/power_supply/bd71827_bat", "/sys/class/power_supply/battery"} {
		if _, err := os.Stat(p); err == nil {
			k.batterieP = p
			break
		}
	}
	go k.lireDoigts()
	k.lireBoutons()
	return k, nil
}

func (k *Kobo) afficher(t *Toile, r image.Rectangle, m mode, nuit bool) {
	// Le pilote rogne parfois un pixel : on aligne et on élargit d'un cran.
	r = image.Rect(r.Min.X&^15, r.Min.Y&^15, (r.Max.X+31)&^15, (r.Max.Y+31)&^15).Intersect(t.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		d := unsafe.Slice((*uint32)(unsafe.Pointer(&k.mem[y*k.pas+r.Min.X*4])), r.Dx())
		etaler(d, t.Pix[y*L+r.Min.X:][:len(d)])
	}
	onde, complet := uint32(ondeGL16), uint32(0)
	switch m {
	case menus: // sur ce panneau, AUTO prend 359 ms et GL16 288, sans clignoter
		if nuit {
			onde = ondeAuto
		}
	case vif:
		onde = ondeDU
	case page: // REAGL va toujours de pair avec le mode complet sur ce modèle, sans clignoter
		onde, complet = ondeREAGL, 1
		if nuit {
			onde = ondeGLKW16
		}
	case planche:
		onde = ondeGC16
	case propre:
		onde, complet = ondeGC16, 1
		if nuit {
			onde = ondeGCK16
		}
	}
	k.envoyer(r, onde, complet)
	if m != vif { // l'image doit être lue par le pilote avant qu'on la modifie
		x := k.marque
		ioctl(k.fb, attendreEnvoi, unsafe.Pointer(&x))
	}
}

func (k *Kobo) envoyer(r image.Rectangle, onde, complet uint32) {
	k.marque++
	d := [9]uint32{uint32(r.Min.Y), uint32(r.Min.X), uint32(r.Dx()), uint32(r.Dy()), onde, complet, k.marque, 0, 0}
	if err := ioctl(k.fb, envoyer, unsafe.Pointer(&d)); err != nil {
		noter("affichage", err)
	}
}

func (k *Kobo) attendre() {
	d := [2]uint32{k.marque, 0}
	ioctl(k.fb, attendreFin, unsafe.Pointer(&d))
}

func (k *Kobo) reveiller() {
	if k.epdc != nil {
		k.epdc.WriteString("fiti_power 1")
	}
}

func ecrireSys(f, v string) error {
	h, err := os.OpenFile(f, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer h.Close()
	_, err = h.WriteString(v)
	return err
}

func lireSys(f string) string {
	b, _ := os.ReadFile(f)
	return strings.TrimSpace(string(b))
}

const retroeclairage = "/sys/class/backlight/mxc_msp430.0/brightness"

func (k *Kobo) lumiere(i, c int) {
	ecrireSys("/sys/class/backlight/lm3630a_led/color", strconv.Itoa(10-(c+5)/10))
	k.intensite = borne(i, 0, 100)
	ecrireSys(retroeclairage, strconv.Itoa(k.intensite))
}

func (k *Kobo) batterie() (int, bool) {
	n, err := strconv.Atoi(lireSys(k.batterieP + "/capacity"))
	if err != nil {
		n = 0
	}
	s := lireSys(k.batterieP + "/status")
	return n, s != "" && s != "Discharging"
}

func (k *Kobo) contacts() <-chan contact { return k.doigts }
func (k *Kobo) touches() <-chan touche   { return k.boutons }

func lireEvenements(f string, faire func(evenement)) {
	const n = int(unsafe.Sizeof(syscall.Timeval{})) + 8
	for {
		h, err := os.Open(f)
		if err != nil {
			noter("entrée", f, err)
			time.Sleep(5 * time.Second)
			continue
		}
		b := make([]byte, 64*n)
		for {
			lus, err := h.Read(b)
			if err != nil {
				noter("entrée", f, err)
				break
			}
			for i := 0; i+n <= lus; i += n {
				e := b[i+n-8:]
				faire(evenement{binary.LittleEndian.Uint16(e), binary.LittleEndian.Uint16(e[2:]), int32(binary.LittleEndian.Uint32(e[4:]))})
			}
		}
		h.Close()
		time.Sleep(time.Second)
	}
}

// lireDoigts suit un seul doigt. La dalle est couchée : ses axes sont échangés et l'horizontale est inversée.
func (k *Kobo) lireDoigts() {
	var x, y int
	id, courant := int32(-1), int32(0)
	pose, leve, bouge := false, false, false
	emettre := func(c contact) {
		select {
		case k.doigts <- c:
		default: // file pleine : seuls les déplacements peuvent se perdre
			if c.etat != 1 {
				k.doigts <- c
			}
		}
	}
	entree := "/dev/input/event1"
	if p := "/dev/input/by-path/platform-0-0010-event"; lireSys("/sys/class/input/event1/device/name") == "" {
		if _, err := os.Stat(p); err == nil {
			entree = p
		}
	}
	lireEvenements(entree, func(e evenement) {
		switch e.typ {
		case 3:
			switch e.code {
			case 0x39: // identifiant de contact
				if e.val < 0 {
					leve = leve || courant == id
				} else {
					courant = e.val
					if id < 0 {
						id = e.val
					}
				}
			case 0x35:
				if courant == id || id < 0 {
					y, bouge = int(e.val), true
				}
			case 0x36:
				if courant == id || id < 0 {
					x, bouge = L-1-int(e.val), true
				}
			}
		case 1:
			if e.code == 0x14a && e.val == 0 {
				leve = true
			}
		case 0:
			if e.code != 0 {
				return
			}
			c := contact{x: borne(x, 0, L-1), y: borne(y, 0, H-1)}
			switch {
			case leve:
				if pose {
					c.etat = 2
					emettre(c)
				}
				pose, id = false, -1
			case bouge && !pose:
				pose = true
				emettre(c)
			case bouge:
				c.etat = 1
				emettre(c)
			}
			leve, bouge = false, false
		}
	})
}

// lireBoutons écoute tout périphérique qui porte le bouton marche ou le rabat : sur ce modèle, le bouton dépend de la puce
// d'alimentation et a le sien, distinct d'event0.
func (k *Kobo) lireBoutons() {
	l, _ := filepath.Glob("/sys/class/input/event*")
	n := 0
	for _, p := range l {
		cles := lireSys(p + "/device/capabilities/key")
		if aTouche(cles, toucheMarche) || aTouche(cles, toucheRabat) || aTouche(cles, toucheRabat2) {
			noter("boutons", filepath.Base(p), lireSys(p+"/device/name"))
			go lireEvenements("/dev/input/"+filepath.Base(p), k.boutonneur())
			n++
		}
	}
	if n == 0 {
		noter("boutons introuvables, event0 par défaut")
		go lireEvenements("/dev/input/event0", k.boutonneur())
	}
}

func (k *Kobo) boutonneur() func(evenement) {
	return trierBoutons(func(t touche) {
		if t != rabatOuvert && t != extinction && time.Now().UnixMilli()-k.reveil.Load() < 1200 {
			return // l'appui qui vient de réveiller la liseuse
		}
		select {
		case k.boutons <- t:
		default:
		}
	})
}

// dormir met la liseuse en veille profonde et ne revient que sur une action de l'utilisateur, ou si on branche le câble.
func (k *Kobo) dormir(eclairee bool, pret <-chan struct{}) {
	debut := time.Now()
	defer func() {
		k.reveil.Store(time.Now().UnixMilli())
		noter("veille de", time.Since(debut).Round(time.Second))
	}()
	_, avant := k.batterie()
	voulu := func(d time.Duration) bool {
		fin, tic := time.After(d), time.NewTicker(500*time.Millisecond)
		defer tic.Stop()
		for {
			select {
			case t := <-k.boutons:
				if t != rabatFerme {
					return true
				}
			case <-tic.C:
				_, b := k.batterie()
				if b && !avant {
					return true
				}
				avant = b
			case <-fin:
				return false
			}
		}
	}
	if eclairee && k.intensite > 0 { // sans lumière, l'écran de veille est invisible dans le noir
		if voulu(30 * time.Second) {
			return
		}
		for i := k.intensite * 4 / 5; i > 0; i = i * 4 / 5 {
			ecrireSys(retroeclairage, strconv.Itoa(i))
			if voulu(80 * time.Millisecond) {
				return
			}
		}
	}
	ecrireSys(retroeclairage, "0")
	for limite := time.Now().Add(2 * time.Minute); time.Now().Before(limite); { // les citations finissent de partir
		select {
		case <-pret:
			limite = time.Time{}
		default:
			if voulu(300 * time.Millisecond) {
				return
			}
		}
	}
	const etendu = "/sys/power/state-extended"
	for {
		if _, branche := k.batterie(); branche { // branchée, ce noyau se fige en veille : on attend simplement
			if voulu(10 * time.Second) {
				return
			}
			continue
		}
		if err := ecrireSys(etendu, "1"); err != nil {
			noter("veille", err)
			if voulu(15 * time.Second) {
				return
			}
			continue
		}
		if voulu(2 * time.Second) {
			ecrireSys(etendu, "0")
			time.Sleep(100 * time.Millisecond)
			return
		}
		syscall.Sync()
		if _, branche := k.batterie(); branche {
			ecrireSys(etendu, "0")
			continue
		}
		err := ecrireSys("/sys/power/state", "mem")
		ecrireSys(etendu, "0")
		if err != nil {
			noter("veille refusée", err)
		}
		time.Sleep(100 * time.Millisecond)
		if voulu(6 * time.Second) { // sinon, réveil parasite : on se rendort
			return
		}
	}
}

// --- Wi-Fi : mêmes étapes que le logiciel Kobo pour la puce MediaTek.

func lancer(nom string, args ...string) error {
	b, err := exec.Command(nom, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s : %w %s", nom, err, strings.TrimSpace(string(b)))
	}
	return nil
}

// detacher lance un programme qui survit à la liseuse, hors du disque pour ne pas le retenir.
func detacher(nom string, args ...string) error {
	c := exec.Command(nom, args...)
	c.Dir, c.SysProcAttr = "/", &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}

func (k *Kobo) wifi(allume bool) error {
	carte, module, plateforme := os.Getenv("INTERFACE"), os.Getenv("WIFI_MODULE"), os.Getenv("PLATFORM")
	if carte == "" || module == "" {
		return errors.New("carte Wi-Fi inconnue")
	}
	if !allume {
		exec.Command("killall", "-q", "-TERM", "udhcpc", "dhcpcd").Run()
		exec.Command("wpa_cli", "-i", carte, "terminate").Run()
		lancer("ifconfig", carte, "down")
		return ecrireSys("/dev/wmtWifi", "0")
	}
	if module != "wlan_drv_gen4m" {
		return errors.New("puce Wi-Fi non prise en charge : " + module)
	}
	mods := lireSys("/proc/modules")
	for _, m := range []string{"wmt_drv", "wmt_chrdev_wifi", "wmt_cdev_bt", module} {
		if !strings.Contains("\n"+mods, "\n"+m+" ") {
			if err := lancer("insmod", filepath.Join("/drivers", plateforme, "mt66xx", m+".ko")); err != nil {
				return err
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	const debug = "/proc/driver/wmt_dbg"
	// Le logiciel Kobo ne lance ces deux programmes, qui chargent le micrologiciel de la puce, qu'au premier Wi-Fi depuis le
	// démarrage. Sans eux, l'allumer redémarre la liseuse.
	if exec.Command("pidof", "wmt_launcher").Run() != nil {
		if err := detacher("/usr/bin/wmt_loader"); err != nil {
			return err
		}
		time.Sleep(time.Second)
		if err := detacher("/usr/bin/wmt_launcher", "-p", "/lib/firmware"); err != nil {
			return err
		}
		for i := 0; i < 50 && !existe(debug); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !existe(debug) || !existe("/dev/wmtWifi") {
		return errors.New("la puce Wi-Fi n'a pas démarré")
	}
	ecrireSys(debug, "0xDB9DB9")
	ecrireSys(debug, "7 9 0")
	time.Sleep(time.Second)
	ecrireSys(debug, "0xDB9DB9")
	ecrireSys(debug, "7 9 1")
	if err := ecrireSys("/dev/wmtWifi", "1"); err != nil {
		return err
	}
	var err error
	for range 20 {
		time.Sleep(200 * time.Millisecond)
		if err = lancer("ifconfig", carte, "up"); err == nil {
			break
		}
	}
	if err != nil {
		return err
	}
	conf, extra := "/etc/wpa_supplicant/wpa_supplicant.conf", []string{"-s"}
	if _, err := os.Stat("/mnt/onboard/.kobo/wpa_supplicant.conf"); err == nil {
		conf, extra = "/mnt/onboard/.kobo/wpa_supplicant.conf", nil
	}
	if exec.Command("pkill", "-0", "wpa_supplicant").Run() != nil {
		if err := lancer("wpa_supplicant", append(extra, "-D", "nl80211", "-i", carte, "-c", conf, "-C", "/var/run/wpa_supplicant", "-B")...); err != nil {
			return err
		}
	}
	return nil
}

func (k *Kobo) wpa(args ...string) (string, error) {
	ctx, annuler := context.WithTimeout(context.Background(), 8*time.Second)
	defer annuler()
	b, err := exec.CommandContext(ctx, "wpa_cli", append([]string{"-i", os.Getenv("INTERFACE")}, args...)...).Output()
	return string(b), err
}

func (k *Kobo) adresse() error {
	carte := os.Getenv("INTERFACE")
	for i := 0; i < 10 && exec.Command("killall", "-q", "-TERM", "udhcpc", "dhcpcd").Run() == nil; i++ { // celui du réseau d'avant
		time.Sleep(100 * time.Millisecond)
	}
	if existe("/sbin/dhcpcd") {
		return lancer("dhcpcd", "-t", "30", "-w", carte)
	}
	return lancer("udhcpc", "-S", "-i", carte, "-s", "/etc/udhcpc.d/default.script", "-t", "15", "-n", "-q")
}
