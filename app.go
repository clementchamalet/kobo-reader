package main

import (
	"bytes"
	"encoding/json"
	"image"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func logln(v ...any) { log.Println(v...) }

// panel refresh mode, from fastest to cleanest.
type mode int

const (
	fast      mode = iota // immediate black and white: sliders, keyboard, highlighting
	menus                 // the driver chooses from the content
	page                  // page turn without flicker or ghosting
	pageImage             // grayscale image
	clean                 // full clean, with a flash
)

type contact struct {
	x, y  int
	state int // 0 down, 1 moved, 2 up
}

type hwKey int

const (
	power hwKey = iota
	coverClosed
	coverOpened
	powerOff
)

// Device: everything that depends on the machine. One implementation for the Kobo, one for tests.
type Device interface {
	display(t *Canvas, r image.Rectangle, m mode, night bool)
	wait() // end of the last refresh
	wake() // powers the panel as soon as the finger touches, to save the power-up time
	light(brightness, warmth int)
	battery() (pct int, branch bool)
	// sleep returns on wakeup. lit: the light stays on the sleep screen for a moment. ready closes when the network
	// is no longer used: no deep sleep before that.
	sleep(lit bool, ready <-chan struct{})
	wifi(lit bool) error                // the chip and wpa_supplicant, without waiting for a connection
	wpa(args ...string) (string, error) // a command to wpa_supplicant
	address() error                     // once connected
	contacts() <-chan contact
	keys() <-chan hwKey
}

type zone struct {
	r         image.Rectangle
	tap, hold func()
	drag      func(f float64, end bool)
}

type Screen interface{ draw(a *App) }

// A screen can react to gestures that hit no zone.
type swipeable interface{ swipe(a *App, dir int) } // +1: next, -1: back
type holdable interface {
	held(a *App, x, y int, end bool)
} // finger held for a while, then moved
type preparable interface{ prepare(a *App) }
type closable interface{ close(a *App) }

type App struct {
	ap            Device
	b             *Library
	t             *Canvas
	shown         []uint8 // what the screen really shows
	stack         []Screen
	zones         []zone
	tasks         chan func()
	fonts         [2]map[int]*Font
	j             *fontSet
	nuitOn        bool
	dirty         bool // state to save
	dirtyPassages bool
	dirtyEdits    bool        // edits of the notes
	lastTouch     image.Point // last place touched
	dirtyLibrary  bool
	asleep        bool
	end           bool
	trial         string // marker left by demarrer.sh
	branch        bool   // cable plugged in
	mismatches    int    // consecutive readings that contradict plugged
	asking        bool   // "Connecter à l'ordinateur ?" is on screen
	exitCode      int    // code returned to lancer.sh
	message       string
	last          time.Time
	network       *Network
	vault         *Vault
	noteSet       *fontSet // Obsidian notes
	dict          *Dict
	photo         string // last sleep photo
	pages         int    // since the last clean
	behind        bool   // pages were skipped without being displayed
}

func newApp(ap Device, b *Library) *App {
	a := &App{ap: ap, b: b, t: newCanvas(day), tasks: make(chan func(), 16), last: time.Now()}
	a.fonts = [2]map[int]*Font{{}, {}}
	a.shown = make([]uint8, L*H)
	a.j = newFontSet(b.state.Text)
	a.dict = &Dict{path: filepath.Join(b.root, ".kobo/dict/dicthtml-fr.zip")}
	a.network = openNetwork(a)
	a.vault = openVault(b.dir, b.private)
	a.applyLight()
	a.stack = []Screen{a.library(inProgress)}
	return a
}

// --- Display

func (a *App) lit(size float64) *Font { return a.font(0, size) }
func (a *App) atk(size float64) *Font { return a.font(1, size) }

func (a *App) font(f int, size float64) *Font {
	k := int(size * 10)
	p := a.fonts[f][k]
	if p == nil {
		src := ttfInterface
		if f == 0 {
			src = ttfRegular
			if size >= 20 {
				src = ttfTitle
			}
		}
		p = openFont(src, size*L/402)
		a.fonts[f][k] = p
	}
	return p
}

// txt writes s vertically centered on yc. x, yc and sizes are in design units; anchor: 0 left, 1 center, 2 right.
func (a *App) txt(p *Font, x, yc float64, s string, g uint8, anchor int) float64 {
	l := p.width(s)
	px := float32(x*L/402) - l*float32(anchor)/2
	a.t.write(p, px, u(yc)+int(p.ppem)*35/6400, s, g)
	return float64(l) * 402 / L
}

func rect(x, y, w, h float64) image.Rectangle { return image.Rect(u(x), u(y), u(x+w), u(y+h)) }

// rule fills a thin line; its thickness never goes below one pixel.
func (a *App) rule(x, y, w, e float64, g uint8) {
	r := rect(x, y, w, 0)
	r.Max.Y = r.Min.Y + max(1, u(e))
	a.t.fill(r, g)
}

func (a *App) zone(x, y, w, h float64, tap func()) {
	a.zones = append(a.zones, zone{r: rect(x, y, w, h), tap: tap})
}

func (a *App) top() Screen { return a.stack[len(a.stack)-1] }

// show redraws the current screen and only sends the panel the bands that changed.
func (a *App) show(m mode) {
	a.zones = a.zones[:0]
	a.top().draw(a)
	if a.message != "" {
		a.t.fill(rect(0, 497, 402, 46), a.t.ink)
		a.txt(a.atk(15), 201, 520, a.message, a.t.paper, 1)
	}
	if a.asking {
		a.askCable()
	}
	a.present(m)
}

func (a *App) present(m mode) {
	if m == clean {
		copy(a.shown, a.t.Pix)
		a.ap.display(a.t, a.t.Rect, clean, a.nuitOn)
		a.pages = 0
		return
	}
	const joined = 96 // two changes closer than this leave together
	start, end, x0, x1 := -1, 0, L, 0
	send := func() {
		if start >= 0 {
			a.ap.display(a.t, image.Rect(x0, start, x1, end), m, a.nuitOn)
		}
		start, x0, x1 = -1, L, 0
	}
	for y := 0; y < H; y++ {
		n, v := a.t.Pix[y*L:][:L], a.shown[y*L:][:L]
		if bytes.Equal(n, v) {
			continue
		}
		if start >= 0 && y-end > joined && m != page {
			send()
		}
		if start < 0 {
			start = y
		}
		end = y + 1
		i := 0
		for n[i] == v[i] {
			i++
		}
		x0 = min(x0, i)
		i = L - 1
		for n[i] == v[i] {
			i--
		}
		x1 = max(x1, i+1)
		copy(v, n)
	}
	send()
}

// postpone tells whether to skip the display: other taps are already waiting, only the last page matters.
func (a *App) postpone() bool {
	if len(a.ap.contacts()) >= 2 {
		a.behind = true
	}
	return a.behind && len(a.ap.contacts()) >= 2
}

func (a *App) open(e Screen) {
	a.stack = append(a.stack, e)
	a.show(menus)
}

func (a *App) back() {
	if f, ok := a.top().(closable); ok {
		f.close(a)
	}
	if len(a.stack) > 1 {
		a.stack = a.stack[:len(a.stack)-1]
	}
	a.show(menus)
}

// closeAll only keeps the first screen.
func (a *App) closeAll() {
	for i := len(a.stack) - 1; i > 0; i-- {
		if f, ok := a.stack[i].(closable); ok {
			f.close(a)
		}
	}
	a.stack = a.stack[:1]
}

func (a *App) home() {
	a.closeAll()
	a.stack[0] = a.library(inProgress)
	a.show(menus)
	if a.toSync() { // the book is closed: its quotes are sent
		a.sync()
	}
}

// openReading returns the ongoing reading of this book, brought back to the front.
func (a *App) openReading(f *Record) *Reading {
	for i, x := range a.stack {
		if e, ok := x.(*Reading); ok && e.f.Path == f.Path {
			a.stack = a.stack[:i+1]
			return e
		}
	}
	return nil
}

func (a *App) say(s string) {
	a.message = s
	a.show(menus)
	time.AfterFunc(2500*time.Millisecond, func() {
		a.tasks <- func() {
			if a.message == s {
				a.message = ""
				if !a.asleep {
					a.show(menus)
				}
			}
		}
	})
}

// --- Light

func (a *App) wantsNight() bool {
	switch a.b.state.Light.Mode {
	case 1:
		return true
	case 2:
		h := time.Now().Hour()
		return h >= 21 || h < 7
	}
	return false
}

func (a *App) applyLight() {
	l := &a.b.state.Light
	a.ap.light(l.Brightness, l.Warmth)
	a.nuitOn = a.wantsNight()
	a.t.palette = day
	if a.nuitOn {
		a.t.palette = night
	}
}

// --- Saving

func (a *App) save() {
	write := func(what *bool, f string, v any) {
		if !*what {
			return
		}
		*what = false
		b, err := json.Marshal(v)
		if err == nil {
			err = writeFile(filepath.Join(a.b.dir, f), b)
		}
		if err != nil {
			logln("save", f, err)
		}
	}
	write(&a.dirty, "etat.json", &a.b.state)
	write(&a.dirtyEdits, "editions.json", a.vaultEdits())
	write(&a.dirtyPassages, "passages.json", a.b.passages)
	write(&a.dirtyLibrary, "biblio.json", a.b.records)
}

func (a *App) vaultEdits() []Edit {
	if a.vault == nil {
		return nil
	}
	if e, ok := a.top().(*Editor); ok && a.asleep { // a flat battery must not take the current sentence with it
		if ed, ok := e.edit(); ok {
			return append(slices.Clone(a.vault.edits), ed)
		}
	}
	return a.vault.edits
}

// examineNew completes the library in the background; the list stays usable in the meantime.
func (a *App) examineNew() {
	addedAll, changed := a.b.walk()
	a.dirtyLibrary = a.dirtyLibrary || changed
	if len(addedAll) == 0 {
		return
	}
	go func() {
		for i, f := range addedAll {
			a.b.examine(f)
			last := i == len(addedAll)-1
			a.tasks <- func() {
				a.b.records[f.Path] = f
				for _, t := range sizes {
					delete(a.b.covers, f.Path+t.suffix)
				}
				a.dirtyLibrary = true
				if _, ok := a.top().(*List); ok && !a.asleep && (last || i%6 == 5) {
					a.show(menus)
				}
			}
		}
	}()
}

// proveBoot: the screen and touch respond, so direct startup works. Otherwise the next one would go to the Kobo software.
func (a *App) proveBoot() {
	if a.trial != "" {
		os.Remove(a.trial)
		a.trial = ""
	}
}

// --- Main loop: all the state is touched by this goroutine only.

func (a *App) loop() {
	a.trial = filepath.Join(a.b.dir, "demarrage.essai")
	var placed contact
	var lastTouch bool
	var active *zone
	var held, moved bool
	pending := time.NewTimer(time.Hour)
	pending.Stop()
	sleep := time.NewTimer(time.Minute)
	taps, buttons := a.ap.contacts(), a.ap.keys()
	_, a.branch = a.ap.battery()
	cable := time.NewTicker(2 * time.Second)
	defer cable.Stop()
	for !a.end {
		if a.behind && len(taps) == 0 && !lastTouch {
			a.behind = false
			a.show(page)
			if e, ok := a.top().(preparable); ok {
				e.prepare(a)
			}
		}
		select {
		case f := <-a.tasks:
			f()
		case <-sleep.C:
			sleep.Reset(time.Minute)
			if a.nuitOn != a.wantsNight() && !lastTouch { // automatic mode
				a.applyLight()
				a.show(clean)
			}
			if time.Since(a.last) >= time.Duration(a.b.state.SleepAfter)*time.Minute {
				a.sleep(true)
			} else if time.Since(a.last) > 50*time.Second {
				a.save()
			}
		case <-cable.C:
			a.trackCable()
		case t := <-buttons:
			a.proveBoot()
			switch t {
			case power, coverClosed:
				a.sleep(t == power)
			case powerOff:
				a.turnOff()
			}
		case <-pending.C:
			if !lastTouch || moved || active != nil && active.drag != nil {
				continue
			}
			held = true
			if active != nil && active.hold != nil {
				active.hold()
			} else if e, ok := a.top().(holdable); ok {
				e.held(a, placed.x, placed.y, false)
			}
		case c, ok := <-taps:
			if !ok {
				return
			}
			a.last = time.Now()
			switch c.state {
			case 0:
				a.ap.wake()
				a.lastTouch = image.Pt(c.x, c.y)
				placed, lastTouch, held, moved, active = c, true, false, false, nil
				for i := len(a.zones) - 1; i >= 0; i-- {
					if image.Pt(c.x, c.y).In(a.zones[i].r) {
						z := a.zones[i]
						active = &z
						break
					}
				}
				if active != nil && active.drag != nil {
					active.drag(fraction(active.r, c.x), false)
				} else {
					pending.Reset(420 * time.Millisecond)
				}
			case 1:
				if !lastTouch {
					continue
				}
				if active != nil && active.drag != nil {
					if len(taps) == 0 { // running late: only the last position matters
						active.drag(fraction(active.r, c.x), false)
					}
					continue
				}
				if abs(c.x-placed.x) > u(9) || abs(c.y-placed.y) > u(9) {
					moved = true
				}
				if held && moved && len(taps) == 0 {
					if e, ok := a.top().(holdable); ok {
						e.held(a, c.x, c.y, false)
					}
				}
			case 2:
				a.proveBoot()
				if !lastTouch {
					continue
				}
				lastTouch = false
				pending.Stop()
				dx, dy := c.x-placed.x, c.y-placed.y
				switch {
				case active != nil && active.drag != nil:
					active.drag(fraction(active.r, c.x), true)
				case held:
					if e, ok := a.top().(holdable); ok {
						e.held(a, c.x, c.y, true)
					}
				case max(abs(dx), abs(dy)) > u(26):
					if e, ok := a.top().(swipeable); ok {
						d := dx
						if abs(dy) > abs(dx) {
							d = dy
						}
						e.swipe(a, map[bool]int{true: 1, false: -1}[d < 0])
					}
				case active != nil && active.tap != nil:
					active.tap()
				}
			}
		}
	}
	a.save()
}

func fraction(r image.Rectangle, x int) float64 {
	return clamp(float64(x-r.Min.X)/float64(r.Dx()), 0, 1)
}

func abs(x int) int { return max(x, -x) }

// --- Sleep

func (a *App) sleep(lit bool) {
	a.asleep = true
	if l, ok := a.top().(*Reading); ok {
		l.pause(a)
	}
	_, input := a.top().(*Editor)
	a.dirtyEdits = a.dirtyEdits || input
	a.save()
	a.zones = a.zones[:0]
	a.sleepScreen()
	a.present(clean)
	a.ap.wait()
	sending := a.vault.done
	if sending == nil && a.toSync() {
		sending = a.sync()
	}
	ready, wakeup := make(chan struct{}), make(chan struct{})
	if sending == nil {
		a.network.cut()
		close(ready)
	} else {
		go func() {
			select {
			case <-sending:
				a.network.cut()
			case <-wakeup: // the rest happens awake
			}
			close(ready)
		}()
	}
	a.ap.sleep(lit, ready)
	close(wakeup)
	a.asleep, a.last = false, time.Now()
	if input {
		a.dirtyEdits = true
		a.save()
	}
	for len(a.ap.contacts()) > 0 {
		<-a.ap.contacts()
	}
	for len(a.ap.keys()) > 0 {
		<-a.ap.keys()
	}
	wasNight := a.nuitOn
	a.applyLight()
	if l, ok := a.top().(*Reading); ok {
		if wasNight != a.nuitOn {
			l.forget()
		}
		l.last = time.Now()
	}
	a.show(clean)
}

func (a *App) quit() {
	a.closeAll()
	a.end = true
}

// --- Cable

// Codes returned to lancer.sh.
const (
	exitConnect  = 3 // share the disk, then come back
	exitPowerOff = 4
)

func (a *App) turnOff() {
	a.asking, a.exitCode = false, exitPowerOff
	a.quit()
	a.page()
	a.txt(a.lit(22), 201, 272, "Éteinte", a.t.ink, 1)
	a.present(clean)
	a.ap.wait()
	a.ap.light(0, a.b.state.Light.Warmth)
}

func (a *App) trackCable() {
	_, b := a.ap.battery()
	if b == a.branch {
		a.mismatches = 0
		return
	}
	if a.mismatches++; !b && a.mismatches < 2 { // when plugging in, the charge status can waver
		return
	}
	logln("cable plugged in:", b)
	a.mismatches, a.branch, a.asking = 0, b, b
	if b {
		a.last = time.Now()
	}
	a.show(menus)
}

func (a *App) askCable() {
	const y = 353
	a.zones = a.zones[:0]
	a.zone(0, 0, 402, 543, func() {}) // nothing else responds
	a.t.fill(rect(0, y, 402, 190), a.t.paper)
	a.t.fill(rect(0, y, 402, 2), a.t.ink)
	a.txt(a.lit(22), 201, y+38, "Connecter à l’ordinateur ?", a.t.ink, 1)
	a.txt(a.atk(15), 201, y+82, "Charger seulement", a.t.ink, 1)
	a.zone(0, y+60, 402, 48, func() { a.asking = false; a.show(menus) })
	a.t.fill(rect(0, 483, 402, 60), a.t.ink)
	a.txt(a.lit(18), 201, 513, "Connecter", a.t.paper, 1)
	a.zone(0, 473, 402, 70, a.connect)
}

func (a *App) connect() {
	a.asking, a.exitCode = false, exitConnect
	a.quit()
	a.page()
	a.txt(a.lit(22), 201, 272, "Connectée à l’ordinateur", a.t.ink, 1)
	a.present(menus)
	a.ap.wait()
}

// --- Common texts

func pct(v float64) string {
	n := int(v + 0.5)
	if v > 0 && n == 0 {
		n = 1
	}
	return strconv.Itoa(n) + "\u00a0%"
}

func plural(n int, un, several string) string {
	if n > 1 {
		return strconv.Itoa(n) + " " + several
	}
	return strconv.Itoa(n) + " " + un
}

var shortMonths = [...]string{"janv.", "févr.", "mars", "avril", "mai", "juin", "juil.", "août", "sept.", "oct.", "nov.", "déc."}

func monthYear(t int64) string {
	if t == 0 {
		return ""
	}
	d := time.Unix(t, 0)
	return shortMonths[d.Month()-1] + " " + strconv.Itoa(d.Year())
}

func duration(s int) string {
	h, m := s/3600, s/60%60
	if h == 0 {
		return strconv.Itoa(m) + " min"
	}
	return strconv.Itoa(h) + " h " + strconv.Itoa(m/10) + strconv.Itoa(m%10)
}

// wrap cuts s into lines of at most l pixels; beyond n lines, the last one ends with "…".
func wrap(p *Font, s string, l float32, n int) []string {
	var r []string
	words := strings.Split(s, " ")
	for i := 0; i < len(words); {
		li := words[i]
		i++
		for i < len(words) && p.width(li+" "+words[i]) <= l {
			li += " " + words[i]
			i++
		}
		if len(r) == n-1 && i < len(words) {
			return append(r, p.truncate(li+" "+strings.Join(words[i:min(len(words), i+3)], " "), l))
		}
		r = append(r, p.truncate(li, l))
	}
	return r
}

func deleteBook(b *Library, f *Record) error {
	if err := os.Remove(b.openPath(f)); err != nil {
		return err
	}
	for _, t := range sizes {
		os.Remove(b.coverFile(f.Path, t.suffix))
	}
	b.rememberName(f.Path)
	delete(b.records, f.Path)
	delete(b.state.Progress, f.Path) // the passages stay
	return nil
}
