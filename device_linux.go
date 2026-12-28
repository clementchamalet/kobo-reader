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

// Kobo Clara BW (MediaTek, hwtcon driver). Constants taken from the header of the Kobo kernel.
const (
	getVarInfo    = 0x4600
	setVarInfo    = 0x4601
	getFixInfo    = 0x4602
	send          = 0x40000000 | 36<<16 | 'F'<<8 | 0x2E
	waitComplete  = 0xC0000000 | 8<<16 | 'F'<<8 | 0x2F
	waitSubmitted = 0x40000000 | 4<<16 | 'F'<<8 | 0x37

	waveDU     = 1
	waveGC16   = 2
	waveGL16   = 3
	waveREAGL  = 4
	waveGCK16  = 8
	waveGLKW16 = 9
	waveAuto   = 257
)

type Kobo struct {
	fb          *os.File
	mem         []byte
	stride      int // bytes per line
	mark        uint32
	epdc        *os.File
	touch       chan contact
	buttons     chan hwKey
	wakeup      atomic.Int64
	batteryPath string
	brightness  int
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

func openDevice() (Device, error) {
	k := &Kobo{touch: make(chan contact, 256), buttons: make(chan hwKey, 16)}
	var err error
	if k.fb, err = os.OpenFile("/dev/fb0", os.O_RDWR, 0); err != nil {
		return nil, err
	}
	var v [160]byte
	var f [128]byte
	if err = ioctl(k.fb, getVarInfo, unsafe.Pointer(&v)); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	if r := le.Uint32(v[136:]); r != 3 { // 3: portrait
		le.PutUint32(v[136:], 3)
		if err = ioctl(k.fb, setVarInfo, unsafe.Pointer(&v)); err != nil {
			return nil, err
		}
		ioctl(k.fb, getVarInfo, unsafe.Pointer(&v))
	}
	if err = ioctl(k.fb, getFixInfo, unsafe.Pointer(&f)); err != nil {
		return nil, err
	}
	w, h, bpp := le.Uint32(v[0:]), le.Uint32(v[4:]), le.Uint32(v[24:])
	size := int(le.Uint32(f[20:]))
	k.stride = int(le.Uint32(f[44:]))
	logln("screen", w, h, bpp, "stride", k.stride, "memory", size, "rotation", le.Uint32(v[136:]))
	if w != L || h != H || bpp != 32 || size < k.stride*H {
		return nil, fmt.Errorf("unexpected screen: %d×%d, %d bits", w, h, bpp)
	}
	if k.mem, err = syscall.Mmap(int(k.fb.Fd()), 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED); err != nil {
		return nil, err
	}
	k.epdc, _ = os.OpenFile("/proc/hwtcon/cmd", os.O_WRONLY, 0)
	for _, p := range []string{"/sys/class/power_supply/bd71827_bat", "/sys/class/power_supply/battery"} {
		if _, err := os.Stat(p); err == nil {
			k.batteryPath = p
			break
		}
	}
	go k.readTouch()
	k.readButtons()
	return k, nil
}

func (k *Kobo) display(t *Canvas, r image.Rectangle, m mode, night bool) {
	// The driver sometimes trims a pixel: align and widen by one step.
	r = image.Rect(r.Min.X&^15, r.Min.Y&^15, (r.Max.X+31)&^15, (r.Max.Y+31)&^15).Intersect(t.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		d := unsafe.Slice((*uint32)(unsafe.Pointer(&k.mem[y*k.stride+r.Min.X*4])), r.Dx())
		expandGray(d, t.Pix[y*L+r.Min.X:][:len(d)])
	}
	wave, full := uint32(waveGL16), uint32(0)
	switch m {
	case menus: // on this panel, AUTO takes 359 ms and GL16 288, without flicker
		if night {
			wave = waveAuto
		}
	case fast:
		wave = waveDU
	case page: // REAGL always goes with full mode on this model, without flicker
		wave, full = waveREAGL, 1
		if night {
			wave = waveGLKW16
		}
	case pageImage:
		wave = waveGC16
	case clean:
		wave, full = waveGC16, 1
		if night {
			wave = waveGCK16
		}
	}
	k.send(r, wave, full)
	if m != fast { // the driver must have read the image before it is modified
		x := k.mark
		ioctl(k.fb, waitSubmitted, unsafe.Pointer(&x))
	}
}

func (k *Kobo) send(r image.Rectangle, wave, full uint32) {
	k.mark++
	d := [9]uint32{uint32(r.Min.Y), uint32(r.Min.X), uint32(r.Dx()), uint32(r.Dy()), wave, full, k.mark, 0, 0}
	if err := ioctl(k.fb, send, unsafe.Pointer(&d)); err != nil {
		logln("display", err)
	}
}

func (k *Kobo) wait() {
	d := [2]uint32{k.mark, 0}
	ioctl(k.fb, waitComplete, unsafe.Pointer(&d))
}

func (k *Kobo) wake() {
	if k.epdc != nil {
		k.epdc.WriteString("fiti_power 1")
	}
}

func writeSys(f, v string) error {
	h, err := os.OpenFile(f, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer h.Close()
	_, err = h.WriteString(v)
	return err
}

func readSys(f string) string {
	b, _ := os.ReadFile(f)
	return strings.TrimSpace(string(b))
}

const backlightPath = "/sys/class/backlight/mxc_msp430.0/brightness"

func (k *Kobo) light(i, c int) {
	writeSys("/sys/class/backlight/lm3630a_led/color", strconv.Itoa(10-(c+5)/10))
	k.brightness = clamp(i, 0, 100)
	writeSys(backlightPath, strconv.Itoa(k.brightness))
}

func (k *Kobo) battery() (int, bool) {
	n, err := strconv.Atoi(readSys(k.batteryPath + "/capacity"))
	if err != nil {
		n = 0
	}
	s := readSys(k.batteryPath + "/status")
	return n, s != "" && s != "Discharging"
}

func (k *Kobo) contacts() <-chan contact { return k.touch }
func (k *Kobo) keys() <-chan hwKey       { return k.buttons }

func readEvents(f string, do func(inputEvent)) {
	const n = int(unsafe.Sizeof(syscall.Timeval{})) + 8
	for {
		h, err := os.Open(f)
		if err != nil {
			logln("input", f, err)
			time.Sleep(5 * time.Second)
			continue
		}
		b := make([]byte, 64*n)
		for {
			lus, err := h.Read(b)
			if err != nil {
				logln("input", f, err)
				break
			}
			for i := 0; i+n <= lus; i += n {
				e := b[i+n-8:]
				do(inputEvent{binary.LittleEndian.Uint16(e), binary.LittleEndian.Uint16(e[2:]), int32(binary.LittleEndian.Uint32(e[4:]))})
			}
		}
		h.Close()
		time.Sleep(time.Second)
	}
}

// readTouch follows a single finger. The panel lies on its side: its axes are swapped and the horizontal one is reversed.
func (k *Kobo) readTouch() {
	var x, y int
	id, current := int32(-1), int32(0)
	placed, lifted, moved := false, false, false
	emit := func(c contact) {
		select {
		case k.touch <- c:
		default: // queue full: only moves may be lost
			if c.state != 1 {
				k.touch <- c
			}
		}
	}
	entry := "/dev/input/event1"
	if p := "/dev/input/by-path/platform-0-0010-event"; readSys("/sys/class/input/event1/device/name") == "" {
		if _, err := os.Stat(p); err == nil {
			entry = p
		}
	}
	readEvents(entry, func(e inputEvent) {
		switch e.typ {
		case 3:
			switch e.code {
			case 0x39: // contact identifier
				if e.val < 0 {
					lifted = lifted || current == id
				} else {
					current = e.val
					if id < 0 {
						id = e.val
					}
				}
			case 0x35:
				if current == id || id < 0 {
					y, moved = int(e.val), true
				}
			case 0x36:
				if current == id || id < 0 {
					x, moved = L-1-int(e.val), true
				}
			}
		case 1:
			if e.code == 0x14a && e.val == 0 {
				lifted = true
			}
		case 0:
			if e.code != 0 {
				return
			}
			c := contact{x: clamp(x, 0, L-1), y: clamp(y, 0, H-1)}
			switch {
			case lifted:
				if placed {
					c.state = 2
					emit(c)
				}
				placed, id = false, -1
			case moved && !placed:
				placed = true
				emit(c)
			case moved:
				c.state = 1
				emit(c)
			}
			lifted, moved = false, false
		}
	})
}

// readButtons listens to every device that carries the power button or the cover sensor: on this model, the button belongs to
// the power management chip and has its own, separate from event0.
func (k *Kobo) readButtons() {
	l, _ := filepath.Glob("/sys/class/input/event*")
	n := 0
	for _, p := range l {
		capabilities := readSys(p + "/device/capabilities/key")
		if hasKey(capabilities, keyPower) || hasKey(capabilities, keyCover) || hasKey(capabilities, keyCover2) {
			logln("buttons", filepath.Base(p), readSys(p+"/device/name"))
			go readEvents("/dev/input/"+filepath.Base(p), k.buttonHandler())
			n++
		}
	}
	if n == 0 {
		logln("buttons not found, falling back to event0")
		go readEvents("/dev/input/event0", k.buttonHandler())
	}
}

func (k *Kobo) buttonHandler() func(inputEvent) {
	return sortButtons(func(t hwKey) {
		if t != coverOpened && t != powerOff && time.Now().UnixMilli()-k.wakeup.Load() < 1200 {
			return // the press that just woke the e-reader
		}
		select {
		case k.buttons <- t:
		default:
		}
	})
}

// sleep puts the e-reader in deep sleep and only returns on a user action, or when the cable is plugged in.
func (k *Kobo) sleep(lit bool, ready <-chan struct{}) {
	start := time.Now()
	defer func() {
		k.wakeup.Store(time.Now().UnixMilli())
		logln("slept for", time.Since(start).Round(time.Second))
	}()
	_, before := k.battery()
	wantedPos := func(d time.Duration) bool {
		end, tick := time.After(d), time.NewTicker(500*time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case t := <-k.buttons:
				if t != coverClosed {
					return true
				}
			case <-tick.C:
				_, b := k.battery()
				if b && !before {
					return true
				}
				before = b
			case <-end:
				return false
			}
		}
	}
	if lit && k.brightness > 0 { // without light, the sleep screen cannot be seen in the dark
		if wantedPos(30 * time.Second) {
			return
		}
		for i := k.brightness * 4 / 5; i > 0; i = i * 4 / 5 {
			writeSys(backlightPath, strconv.Itoa(i))
			if wantedPos(80 * time.Millisecond) {
				return
			}
		}
	}
	writeSys(backlightPath, "0")
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); { // the quotes finish being sent
		select {
		case <-ready:
			deadline = time.Time{}
		default:
			if wantedPos(300 * time.Millisecond) {
				return
			}
		}
	}
	const extended = "/sys/power/state-extended"
	for {
		if _, branch := k.battery(); branch { // plugged in, this kernel freezes in sleep: just wait
			if wantedPos(10 * time.Second) {
				return
			}
			continue
		}
		if err := writeSys(extended, "1"); err != nil {
			logln("sleep", err)
			if wantedPos(15 * time.Second) {
				return
			}
			continue
		}
		if wantedPos(2 * time.Second) {
			writeSys(extended, "0")
			time.Sleep(100 * time.Millisecond)
			return
		}
		syscall.Sync()
		if _, branch := k.battery(); branch {
			writeSys(extended, "0")
			continue
		}
		err := writeSys("/sys/power/state", "mem")
		writeSys(extended, "0")
		if err != nil {
			logln("sleep refused", err)
		}
		time.Sleep(100 * time.Millisecond)
		if wantedPos(6 * time.Second) { // otherwise, spurious wakeup: back to sleep
			return
		}
	}
}

// --- Wi-Fi: same steps as the Kobo software for the MediaTek chip.

func launch(name string, args ...string) error {
	b, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w %s", name, err, strings.TrimSpace(string(b)))
	}
	return nil
}

// detach starts a program that outlives the reader, off the disk so as not to hold it.
func detach(name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Dir, c.SysProcAttr = "/", &syscall.SysProcAttr{Setsid: true}
	if err := c.Start(); err != nil {
		return err
	}
	go c.Wait()
	return nil
}

func (k *Kobo) wifi(lit bool) error {
	card, module, platform := os.Getenv("INTERFACE"), os.Getenv("WIFI_MODULE"), os.Getenv("PLATFORM")
	if card == "" || module == "" {
		return errors.New("unknown Wi-Fi card")
	}
	if !lit {
		exec.Command("killall", "-q", "-TERM", "udhcpc", "dhcpcd").Run()
		exec.Command("wpa_cli", "-i", card, "terminate").Run()
		launch("ifconfig", card, "down")
		return writeSys("/dev/wmtWifi", "0")
	}
	if module != "wlan_drv_gen4m" {
		return errors.New("unsupported Wi-Fi chip: " + module)
	}
	mods := readSys("/proc/modules")
	for _, m := range []string{"wmt_drv", "wmt_chrdev_wifi", "wmt_cdev_bt", module} {
		if !strings.Contains("\n"+mods, "\n"+m+" ") {
			if err := launch("insmod", filepath.Join("/drivers", platform, "mt66xx", m+".ko")); err != nil {
				return err
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
	const debug = "/proc/driver/wmt_dbg"
	// The Kobo software only starts these two programs, which load the firmware of the chip, at the first Wi-Fi use since
	// startup. Without them, turning it on restarts the e-reader.
	if exec.Command("pidof", "wmt_launcher").Run() != nil {
		if err := detach("/usr/bin/wmt_loader"); err != nil {
			return err
		}
		time.Sleep(time.Second)
		if err := detach("/usr/bin/wmt_launcher", "-p", "/lib/firmware"); err != nil {
			return err
		}
		for i := 0; i < 50 && !exists(debug); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if !exists(debug) || !exists("/dev/wmtWifi") {
		return errors.New("the Wi-Fi chip did not start")
	}
	writeSys(debug, "0xDB9DB9")
	writeSys(debug, "7 9 0")
	time.Sleep(time.Second)
	writeSys(debug, "0xDB9DB9")
	writeSys(debug, "7 9 1")
	if err := writeSys("/dev/wmtWifi", "1"); err != nil {
		return err
	}
	var err error
	for range 20 {
		time.Sleep(200 * time.Millisecond)
		if err = launch("ifconfig", card, "up"); err == nil {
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
		if err := launch("wpa_supplicant", append(extra, "-D", "nl80211", "-i", card, "-c", conf, "-C", "/var/run/wpa_supplicant", "-B")...); err != nil {
			return err
		}
	}
	return nil
}

func (k *Kobo) wpa(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "wpa_cli", append([]string{"-i", os.Getenv("INTERFACE")}, args...)...).Output()
	return string(b), err
}

func (k *Kobo) address() error {
	card := os.Getenv("INTERFACE")
	for i := 0; i < 10 && exec.Command("killall", "-q", "-TERM", "udhcpc", "dhcpcd").Run() == nil; i++ { // that of the previous network
		time.Sleep(100 * time.Millisecond)
	}
	if exists("/sbin/dhcpcd") {
		return launch("dhcpcd", "-t", "30", "-w", card)
	}
	return launch("udhcpc", "-S", "-i", card, "-s", "/etc/udhcpc.d/default.script", "-t", "15", "-n", "-q")
}
