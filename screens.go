package main

import (
	"fmt"
	"image"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// --- Icons, drawn with strokes

type pt struct{ x, y float64 }

func (a *App) iconLine(g uint8, e float64, ps ...pt) { a.t.stroke(g, e, ps) }

func (a *App) chevron(x, y float64, g uint8) {
	a.iconLine(g, 1.7, pt{x + 7, y - 8}, pt{x, y}, pt{x + 7, y + 8})
}
func (a *App) next(x, y float64, g uint8) {
	a.iconLine(g, 1.4, pt{x - 5, y - 5}, pt{x, y}, pt{x - 5, y + 5})
}

func (a *App) magnifier(x, y float64, g uint8) {
	a.t.circle(g, 1.7, x-1.4, y-1.4, 6)
	a.iconLine(g, 1.7, pt{x + 3.2, y + 3.2}, pt{x + 8.2, y + 8.2})
}

func (a *App) settingsIcon(x, y float64, g uint8) {
	a.iconLine(g, 1.6, pt{x - 8.5, y - 4.6}, pt{x, y - 4.6})
	a.iconLine(g, 1.6, pt{x + 5, y - 4.6}, pt{x + 8.5, y - 4.6})
	a.iconLine(g, 1.6, pt{x - 8.5, y + 4.6}, pt{x - 5, y + 4.6})
	a.iconLine(g, 1.6, pt{x, y + 4.6}, pt{x + 8.5, y + 4.6})
	a.t.circle(g, 1.6, x+2.5, y-4.6, 2.4)
	a.t.circle(g, 1.6, x-2.5, y+4.6, 2.4)
}

// --- Shared elements

const margin, width = 27.0, 348.0

func (a *App) page() { a.t.fill(a.t.Rect, a.t.paper) }

// Top band, the same everywhere: a way back or elsewhere on the left, the page on the right.
const (
	headerY = 24.0 // middle of the band
	top     = 48.0 // start of the content
)

func (a *App) backArrow() {
	a.chevron(margin-1, headerY, a.t.ink)
	a.zone(0, 0, 90, top, a.back)
}

func (a *App) icons() {
	a.magnifier(margin+9, headerY, a.t.ink)
	a.zone(0, 0, 62, top, func() { a.openSearch() })
	a.txt(a.lit(27), margin+53, headerY-2, "«", a.t.ink, 1)
	a.zone(62, 0, 42, top, func() { a.open(a.notebook()) })
	a.settingsIcon(margin+97, headerY, a.t.ink)
	a.zone(104, 0, 56, top, func() { a.open(&Settings{}) })
}

// folio: the current page; tapping it goes to the next one.
func (a *App) folio(n, total int, nextPage func()) { a.folioOf(margin+width, n, total, nextPage) }

func (a *App) folioOf(x float64, n, total int, nextPage func()) {
	if total > 1 {
		a.txt(a.atk(14), x, headerY+1, fmt.Sprintf("%d / %d", n+1, total), a.t.average, 2)
		a.zone(x-73, 0, 100, top, nextPage)
	}
}

// plus: write, on the right of the line centered on y.
func (a *App) plus(y float64, tap func()) {
	const x = margin + width - 8
	a.iconLine(a.t.ink, 1.7, pt{x - 8, y}, pt{x + 8, y})
	a.iconLine(a.t.ink, 1.7, pt{x, y - 8}, pt{x, y + 8})
	a.zone(348, y-20, 54, 42, tap)
}

func (a *App) coverArt(key, title string, x, y float64, big bool) {
	i := 0
	if big {
		i = 1
	}
	w, h := sizes[i].w, sizes[i].h
	r := image.Rect(u(x), u(y), u(x)+w, u(y)+h)
	if g := a.b.cover(key, big); g != nil {
		a.t.blit(g, r.Min.X, r.Min.Y, a.nuitOn)
	} else {
		size, spacing := 7.1, 8.5
		if big {
			size, spacing = 18, 21.5
		}
		p := a.lit(size)
		for k, li := range wrap(p, title, float32(w-u(spacing/1.6)), (h-u(6))/u(spacing)) {
			a.txt(p, x+spacing/3, y+spacing*(float64(k)+0.95), li, a.t.ink, 0)
		}
	}
	a.t.frame(r, max(1, u(0.7)), a.t.average)
}

type row struct {
	coverArt, title, subtitle, value string
	noCover                          bool
	tap, hold                        func()
}

func (a *App) rows(l []row, y, h float64) {
	for i, r := range l {
		x, m := margin, y+h/2
		if !r.noCover {
			a.coverArt(r.coverArt, r.title, x, m-28.5, false)
			x += 54
		}
		v := 14.0
		if r.value == elsewhere {
			a.next(margin+width-2, m, a.t.ink)
		} else {
			v = a.txt(a.atk(15), margin+width, m, r.value, a.t.ink, 2)
		}
		room := float32(u(margin + width - x - v - 14))
		p, q := a.lit(17), a.atk(13)
		yt := m - 8
		if r.subtitle == "" {
			yt = m
		}
		a.txt(p, x, yt, p.truncate(r.title, room), a.t.ink, 0)
		a.txt(q, x, m+11, q.truncate(r.subtitle, room), a.t.average, 0)
		if i < len(l)-1 {
			a.rule(margin, y+h-0.5, width, 0.5, a.t.faint)
		}
		a.zones = append(a.zones, zone{r: rect(0, y, 402, h), tap: r.tap, hold: r.hold})
		y += h
	}
}

// --- Lists: library, authors, manga, notebook

type List struct {
	tab    int // noTab: no bar at the bottom
	back   bool
	source func() []row
	n      int // page
	total  int
	h      float64 // height of a row, if not that of a book
	notes  bool
	empty  func() string
	plus   func() // new note
}

var tabNames = [...]string{toRead: "À lire", inProgress: "En cours", finished: "Lus", byAuthor: "Auteurs", tabManga: "Mangas", tabNotes: "Notes"}

func (l *List) draw(a *App) {
	a.page()
	perPage, h := 6, 74.0
	if l.tab < 0 { // the space of the tabs fits one more book
		perPage, h = 7, 70
	}
	if l.h > 0 {
		h = l.h
		perPage = int((497 - top) / h)
	}
	everything := l.source()
	l.total = max(1, (len(everything)+perPage-1)/perPage)
	l.n = clamp(l.n, 0, l.total-1)
	if l.back {
		a.backArrow()
	} else {
		a.icons()
	}
	if l.plus != nil {
		a.folioOf(margin+width-32, l.n, l.total, func() { l.swipe(a, 1) })
		a.plus(headerY, l.plus)
	} else {
		a.folio(l.n, l.total, func() { l.swipe(a, 1) })
	}
	start := l.n * perPage
	a.rows(everything[start:min(len(everything), start+perPage)], top, h)
	if len(everything) == 0 {
		s := "Rien ici pour l’instant"
		if l.empty != nil {
			s = l.empty()
		}
		a.txt(a.atk(15), 201, 250, s, a.t.average, 1)
	}
	if l.tab >= 0 {
		a.bar(l.tab)
	}
}

func (l *List) swipe(a *App, dir int) {
	if l.total < 2 {
		return
	}
	l.n = (l.n + dir + l.total) % l.total
	a.show(page)
}

// tabs: those of the bottom bar. Manga and Notes are only there if the settings ask for them.
func (a *App) tabs() []int {
	r := []int{inProgress, toRead, finished, byAuthor}
	if a.b.state.Mangas {
		r = append(r, tabManga)
	}
	if a.b.state.Notes {
		r = append(r, tabNotes)
	}
	return r
}

func (a *App) bar(active int) {
	l := a.tabs()
	w := 374.0 / float64(len(l))
	a.rule(14, 497, 374, 0.5, a.t.faint)
	for i, o := range l {
		x := 14 + w*float64(i)
		g := a.t.average
		if o == active {
			g = a.t.ink
			a.rule(x, 496.5, w, 3, g)
		}
		a.txt(a.atk(14), x+w/2, 521, tabNames[o], g, 1)
		a.zone(x, 490, w, 53, func() {
			if o == tabNotes {
				a.openNotes()
				return
			}
			leaving := active == tabNotes && a.toSync()
			a.stack = []Screen{a.library(o)}
			a.show(menus)
			if leaving { // what was just written is sent
				a.sync()
			}
		})
	}
}

func (a *App) bookRow(f *Record, withState bool) row {
	s := a.b.progress(f.Path)
	r := row{coverArt: f.Path, title: f.Title, subtitle: f.name, tap: func() { a.read(f) }, hold: func() { a.open(&BookScreen{f: f}) }}
	switch s.State {
	case inProgress:
		r.value = pct(s.Pct)
	case finished:
		r.value = monthYear(s.Finished)
	}
	if withState {
		r.subtitle = [...]string{"À lire", "En cours", "Lu"}[s.State]
	}
	return r
}

func (a *App) rowsOf(fs []*Record, withState bool) []row {
	r := make([]row, len(fs))
	for i, f := range fs {
		r[i] = a.bookRow(f, withState)
	}
	return r
}

func (a *App) library(o int) Screen {
	l := &List{tab: o}
	switch o {
	case tabManga:
		l.source = a.seriesRows
	case byAuthor:
		l.source = func() (r []row) {
			for _, x := range a.b.authors() {
				r = append(r, a.authorRow(x))
			}
			return r
		}
	default:
		l.source = func() []row { return a.rowsOf(a.b.byState(o), false) }
	}
	return l
}

func (a *App) authorRow(x *author) row {
	var d []string
	if x.n[inProgress] > 0 {
		d = append(d, fmt.Sprint(x.n[inProgress], " en cours"))
	}
	if x.n[toRead] > 0 {
		d = append(d, fmt.Sprint(x.n[toRead], " à lire"))
	}
	if x.n[finished] > 0 {
		d = append(d, plural(x.n[finished], "lu", "lus"))
	}
	open := func() {
		a.open(&List{tab: byAuthor, back: true, source: func() []row {
			for _, y := range a.b.authors() {
				if y.key == x.key {
					return a.rowsOf(y.list, true)
				}
			}
			return nil
		}})
	}
	coverArt := x.list[0].Path
	for _, f := range x.list {
		if a.b.cover(f.Path, false) != nil {
			coverArt = f.Path
			break
		}
	}
	return row{coverArt: coverArt, title: x.name, subtitle: strings.Join(d, ", "), value: strconv.Itoa(len(x.list)), tap: open}
}

func (a *App) seriesRows() (r []row) {
	m := a.b.series()
	capabilities := make([]string, 0, len(m))
	for k := range m {
		capabilities = append(capabilities, k)
	}
	sort.Strings(capabilities)
	for _, k := range capabilities {
		v := m[k]
		s := a.b.progress(v[0].Path)
		x := row{coverArt: v[0].Path, title: v[0].Series, subtitle: plural(len(v), "volume", "volumes")}
		if s.State == inProgress {
			x.subtitle += fmt.Sprintf(", en cours : vol. %d", v[0].Volume)
			x.value = pct(s.Pct)
		}
		x.tap = func() {
			a.open(&List{tab: tabManga, back: true, source: func() []row { return a.rowsOf(a.b.series()[k], true) }})
		}
		r = append(r, x)
	}
	return r
}

// --- Last page, when turning past the end of a book

type EndScreen struct{ e *Reading }

func (x *EndScreen) draw(a *App) {
	a.page()
	f, s := x.e.f, x.e.s
	a.zone(0, 0, 134, 483, func() { x.swipe(a, -1) })
	a.coverArt(f.Path, f.Title, margin, 52, true)
	p, q := a.lit(20), a.atk(14)
	y := 66.0
	for _, l := range wrap(p, f.Title, float32(u(210)), 4) {
		a.txt(p, 165, y, l, a.t.ink, 0)
		y += 26
	}
	a.txt(q, 165, y+2, q.truncate(f.Author, float32(u(210))), a.t.average, 0)
	var start time.Time
	if s.Start > 0 {
		start = time.Unix(s.Start, 0)
	}
	a.txt(a.atk(15), 165, 201, period(start, time.Unix(s.Finished, 0)), a.t.ink, 0)
	if s.ReadTime >= 60 {
		a.txt(a.atk(15), 165, 224, duration(s.ReadTime)+" de lecture", a.t.ink, 0)
	}
	a.t.fill(rect(0, 483, 402, 60), a.t.ink)
	a.txt(a.lit(18), 201, 513, "Terminer", a.t.paper, 1)
	a.zone(0, 483, 402, 60, a.home)
}

// swiping back returns to the last page of the book.
func (x *EndScreen) swipe(a *App, dir int) {
	if dir > 0 {
		return
	}
	a.stack = a.stack[:len(a.stack)-1]
	x.e.finished = false
	x.e.last = time.Now()
	x.e.s.State = inProgress
	x.e.record(a)
	a.show(page)
}

// --- Book details

type BookScreen struct {
	f      *Record
	certif bool // deletion asked for once
}

func (e *BookScreen) draw(a *App) {
	a.page()
	f, s := e.f, a.b.progress(e.f.Path)
	title := f.Title
	if f.manga() {
		title = f.Series + " " + strconv.Itoa(f.Volume)
	}
	a.backArrow()
	a.coverArt(f.Path, f.Title, margin, 52, true)
	y := 66.0
	for _, l := range wrap(a.lit(20), title, float32(u(210)), 3) {
		a.txt(a.lit(20), 165, y, l, a.t.ink, 0)
		y += 26
	}
	a.txt(a.atk(14), 165, y+2, a.atk(14).truncate(f.name, float32(u(210))), a.t.average, 0)
	if s.State == inProgress {
		a.txt(a.lit(30), 165, 205, pct(s.Pct), a.t.ink, 0)
	}
	markPath := "Marquer comme lu"
	if s.State == finished {
		markPath = "Remettre à lire"
	}
	deleteLabel := "Supprimer de la liseuse"
	if e.certif {
		deleteLabel = "Toucher encore pour supprimer"
	}
	ps := a.b.passagesOf(f.Path)
	a.lines(252, 56, []choice{
		{"Temps de lecture", duration(s.ReadTime), nil},
		{"Passages", strconv.Itoa(len(ps)), func() {
			if len(ps) > 0 {
				a.open(a.bookPassages(f.Path))
			}
		}},
		{markPath, "", func() {
			if s.State == finished {
				s.State, s.Chap, s.Pos, s.Pct, s.File, s.Start = toRead, 0, 0, 0, "", 0
			} else {
				s.State, s.Finished, s.Pct = finished, time.Now().Unix(), 100
			}
			a.dirty = true
			a.show(menus)
		}},
		{deleteLabel, "", func() {
			if !e.certif {
				e.certif = true
				a.show(menus)
				return
			}
			if err := deleteBook(a.b, f); err != nil {
				logln("deletion", err)
				a.say("Suppression impossible")
				return
			}
			a.dirty, a.dirtyLibrary = true, true
			a.back()
		}},
	})
	a.t.fill(rect(0, 483, 402, 60), a.t.ink)
	button := "Commencer"
	if s.State == inProgress {
		button = "Reprendre"
	} else if s.State == finished {
		button = "Relire"
	}
	a.txt(a.lit(18), 201, 513, button, a.t.paper, 1)
	a.zone(0, 483, 402, 60, func() { a.stack = a.stack[:len(a.stack)-1]; a.read(f) })
}

type choice struct {
	name, value string
	tap         func()
}

const elsewhere = ">"

func (a *App) lines(y, h float64, l []choice) {
	for i, c := range l {
		a.txt(a.lit(16), margin, y+h/2, c.name, a.t.ink, 0)
		if c.value == elsewhere {
			a.next(margin+width-2, y+h/2, a.t.ink)
		} else {
			a.txt(a.atk(15), margin+width, y+h/2, c.value, a.t.ink, 2)
		}
		if i < len(l)-1 {
			a.rule(margin, y+h-0.5, width, 0.5, a.t.faint)
		}
		if c.tap != nil {
			a.zone(0, y, 402, h, c.tap)
		}
		y += h
	}
}

// --- Settings

type Settings struct{ space string }

func (e *Settings) draw(a *App) {
	a.page()
	a.backArrow()
	s := &a.b.state
	if e.space == "" {
		var f syscall.Statfs_t
		if syscall.Statfs(a.b.root, &f) == nil {
			t, l := float64(f.Blocks)*float64(f.Bsize), float64(f.Bavail)*float64(f.Bsize)
			e.space = strings.Replace(fmt.Sprintf("%.1f Go sur %.0f", (t-l)/1e9, t/1e9), ".", ",", 1)
		}
	}
	screens := []int{0, 1, 2}
	if len(a.b.photos()) > 0 {
		screens = append(screens, 3)
	}
	round := func(v *int, l ...int) func() {
		return func() {
			i := 0
			for k, x := range l {
				if x == *v {
					i = (k + 1) % len(l)
				}
			}
			*v = l[i]
			a.dirty = true
			a.show(menus)
		}
	}
	batt, branch := a.ap.battery()
	b := strconv.Itoa(batt) + " %"
	if branch {
		b += ", en charge"
	}
	flag := filepath.Join(a.b.dir, "demarrage")
	atBoot := "Logiciel Kobo"
	if _, err := os.Stat(flag); err == nil {
		atBoot = "Liseuse"
	}
	catalog := a.network.catalog.date()
	if a.network.shift {
		catalog = "Mise à jour"
	}
	panel := func(p int) func() {
		return func() {
			if l := a.lastBook(); l != nil {
				a.stack = a.stack[:1]
				a.read(l)
				if x, ok := a.top().(*Reading); ok {
					x.panel = p
					a.show(menus)
				}
			} else {
				a.say("Ouvre d’abord un livre")
			}
		}
	}
	yesNo := func(b bool) string {
		if b {
			return "Oui"
		}
		return "Non"
	}
	// section shows or hides a tab; the list underneath restarts from home, which always exists.
	section := func(v *bool) func() {
		return func() {
			*v = !*v
			a.dirty = true
			a.stack = []Screen{a.library(inProgress), e}
			a.show(menus)
		}
	}
	wifi := a.network.connected()
	if wifi == "" {
		wifi = elsewhere
	}
	l := []choice{
		{"Lumière", elsewhere, panel(panelLight)},
		{"Texte", elsewhere, panel(panelText)},
		{"Mise en veille", strconv.Itoa(s.SleepAfter) + " min", round(&s.SleepAfter, 5, 10, 15, 30, 60)},
		{"Écran de veille", [...]string{"Passage", "Couverture", "Page en cours", "Photo"}[clamp(s.Screen, 0, 3)], round(&s.Screen, screens...)},
		{"Nettoyer l’écran", [...]string{"À chaque chapitre", "Toutes les 20 pages", "Jamais"}[clamp(s.Cleanup, 0, 2)], round(&s.Cleanup, 0, 1, 2)},
		{"Wi-Fi", wifi, a.openWifi},
		{"Catalogue de livres", catalog, a.network.refresh},
		{"Mangas", yesNo(s.Mangas), section(&s.Mangas)},
		{"Notes", yesNo(s.Notes), section(&s.Notes)},
	}
	if s.Notes {
		a.vault.load()
		l = append(l, choice{"Synchronisation", a.vault.summary(), func() { a.sync(); a.show(menus) }})
	}
	l = append(l, []choice{
		{"Au démarrage", atBoot, func() {
			if os.Remove(flag) != nil {
				if err := os.WriteFile(flag, nil, 0o644); err != nil {
					logln("startup", err)
				}
			}
			a.show(menus)
		}},
		{"Stockage", e.space, nil},
		{"Batterie", b, nil},
		{"Revenir au logiciel Kobo", elsewhere, a.quit},
	}...)
	a.lines(top, settingHeight(len(l)), l)
}

// settingHeight: rows shrink to fit on a single screen.
func settingHeight(n int) float64 { return min(40.9, 495/float64(n)) }

func (a *App) lastBook() *Record {
	if l := a.b.byState(inProgress); len(l) > 0 {
		return l[0]
	}
	return nil
}

// --- Passages

func (a *App) notebook() Screen {
	return &List{tab: noTab, back: true, source: func() (r []row) {
		n, date := map[string]int{}, map[string]int64{}
		for _, p := range a.b.passages {
			n[p.Book]++
			date[p.Book] = max(date[p.Book], p.Date)
		}
		capabilities := make([]string, 0, len(n))
		for c := range n {
			capabilities = append(capabilities, c)
		}
		sort.Slice(capabilities, func(i, j int) bool {
			if date[capabilities[i]] != date[capabilities[j]] {
				return date[capabilities[i]] > date[capabilities[j]]
			}
			return capabilities[i] < capabilities[j]
		})
		for _, c := range capabilities {
			title, name := a.b.titleOf(c)
			r = append(r, row{coverArt: c, title: title, subtitle: name, value: strconv.Itoa(n[c]), tap: func() { a.open(a.bookPassages(c)) }})
		}
		return r
	}}
}

// titleOf gives the title of a book even if it is no longer on the e-reader.
func (b *Library) titleOf(c string) (string, string) {
	if f := b.records[c]; f != nil {
		return f.Title, f.name
	}
	t, _ := b.identity(c)
	return t, "Plus sur la liseuse"
}

// clean removes punctuation a selection may have taken from the previous sentence.
func (p *Passage) clean() string { return strings.TrimLeft(p.Text, " .,;:!?…»)\u00a0\u202f") }

type Passages struct {
	book   string
	n      int
	starts []int // first passage of each page
}

func (a *App) bookPassages(c string) Screen { return &Passages{book: c} }

func (e *Passages) draw(a *App) {
	a.page()
	ps := a.b.passagesOf(e.book)
	a.zone(0, 0, 402, 543, func() { e.swipe(a, 1) })
	a.zone(0, 0, 134, 543, func() { e.swipe(a, -1) })
	a.backArrow()
	f := a.b.records[e.book]
	p := a.lit(16.5)
	const maxLen = 18 // a full page
	block := func(q *Passage) ([]string, float64) {
		l := wrap(p, q.clean(), float32(u(width-32)), maxLen)
		return l, float64(len(l))*25 + 29
	}
	e.starts = e.starts[:0]
	y := 999.0
	for i, q := range ps {
		_, h := block(q)
		if y+h > 535 {
			e.starts, y = append(e.starts, i), top
		}
		y += h
	}
	if len(e.starts) == 0 {
		return
	}
	e.n = clamp(e.n, 0, len(e.starts)-1)
	end := len(ps)
	if e.n+1 < len(e.starts) {
		end = e.starts[e.n+1]
	}
	y = top
	for _, q := range ps[e.starts[e.n]:end] {
		l, h := block(q)
		if y > top {
			a.rule(margin, y, width, 0.5, a.t.faint)
		}
		for i, s := range l {
			a.txt(p, margin, y+26.5+25*float64(i), s, a.t.ink, 0)
		}
		if f != nil { // the arrow opens the book there; elsewhere, pages turn
			a.next(margin+width-2, y+h/2, a.t.ink)
			a.zone(334, y, 68, h, func() { a.readAt(f, q) })
		}
		y += h
	}
	a.folio(e.n, len(e.starts), func() { e.swipe(a, 1) })
}

func (e *Passages) swipe(a *App, dir int) {
	if n := len(e.starts); n > 1 {
		e.n = (e.n + dir + n) % n
		a.show(page)
	}
}

// --- Search

type Search struct {
	q         string
	k         Keyboard
	online    []*Result // books to download
	state     string
	searching bool // some sources have not answered yet
	gen       int
	n         int
	total     int
}

var letterKeys = [...]string{"azertyuiop", "qsdfghjklm", "wxcvbn’"}
var digitKeys = [...]string{"1234567890", "-:;,.!?()", "éèàçù"}

func (a *App) openSearch() {
	a.open(&Search{})
	a.network.catalog.warm()
}

func (e *Search) change(q string) {
	e.q, e.online, e.state, e.searching, e.n = q, nil, "", false, 0
	e.gen++
}

func (e *Search) draw(a *App) {
	a.page()
	a.backArrow()
	p := a.lit(20)
	x := margin + 30
	if e.q == "" {
		a.txt(p, x+5, headerY, "Titre, auteur, passage", a.t.faint, 0)
	}
	w := a.txt(p, x, headerY, e.q, a.t.ink, 0)
	a.rule(x+w+2, headerY-11, 1.6, 22, a.t.ink)
	a.rule(margin, top, width, 2, a.t.ink)

	var l []row
	if e.online != nil || e.state != "" {
		for _, t := range e.online {
			v := "Recevoir"
			if t.state != "" {
				v = t.state
			} else if a.b.records[t.file()] != nil {
				v = ready
			}
			l = append(l, row{noCover: true, title: t.Title, subtitle: t.subtitle(), value: v, tap: func() { a.network.request(e, t) }})
		}
	} else {
		l = e.localBooks(a)
	}
	e.total = max(1, (len(l)+3)/4)
	e.n = clamp(e.n, 0, e.total-1)
	visibles := l[e.n*4 : min(len(l), e.n*4+4)]
	a.rows(visibles, 53, 74)
	if e.state != "" && len(l) == 0 {
		a.txt(a.atk(15), 201, 210, e.state, a.t.average, 1)
	}
	a.folio(e.n, e.total, func() { e.swipe(a, 1) })

	e.k.draw(a, func(s string) { e.change(e.q + s); a.show(menus) }, func() {
		if r := []rune(e.q); len(r) > 0 {
			e.change(string(r[:len(r)-1]))
			a.show(menus)
		}
	}, func() { e.change(""); a.show(menus) }, false, false, func() { a.network.search(e) })
	if e.searching {
		a.txt(a.atk(15), margin+width, 519, "Patiente", a.t.average, 2)
	} else {
		a.txt(a.atk(15), margin+width, 519, "En ligne", a.t.ink, 2)
	}
}

func (e *Search) swipe(a *App, dir int) {
	if e.total > 1 {
		e.n = (e.n + dir + e.total) % e.total
		a.show(menus)
	}
}

func (e *Search) localBooks(a *App) (r []row) {
	q := strings.Fields(stripAccent(e.q))
	if len(q) == 0 || len(e.q) < 2 {
		return nil
	}
	contains := func(s string) bool {
		s = stripAccent(s)
		for _, m := range q {
			if !strings.Contains(s, m) {
				return false
			}
		}
		return true
	}
	for _, x := range a.b.authors() {
		if contains(x.name) {
			g := a.authorRow(x)
			g.subtitle, g.value = "Auteur", plural(len(x.list), "livre", "livres")
			r = append(r, g)
		}
	}
	for _, state := range []int{inProgress, toRead, finished} {
		for _, f := range a.b.byState(state) {
			if contains(f.Title + " " + f.Author) {
				r = append(r, a.bookRow(f, true))
			}
		}
	}
	if a.b.state.Mangas {
		for _, g := range a.seriesRows() {
			if contains(g.title) {
				r = append(r, g)
			}
		}
	}
	if len(e.q) > 3 {
		for _, p := range a.b.passages {
			if len(r) > 60 {
				break
			}
			if contains(p.Text) {
				t, _ := a.b.titleOf(p.Book)
				f := a.b.records[p.Book]
				r = append(r, row{coverArt: p.Book, title: p.Text, subtitle: "Passage, " + t, tap: func() {
					if f != nil {
						a.readAt(f, p)
					}
				}})
			}
		}
	}
	return r
}

// --- Sleep screen

// sleepPhoto picks a random sleep photo, never the same twice in a row if there are several.
func (a *App) sleepPhoto() *image.Gray {
	l := a.b.photos()
	rand.Shuffle(len(l), func(i, j int) { l[i], l[j] = l[j], l[i] })
	if i := slices.Index(l, a.photo); i >= 0 { // the previous one only comes back if no other is readable
		l = append(slices.Delete(l, i, i+1), a.photo)
	}
	for _, c := range l {
		if g := fitPhoto(c); g != nil {
			a.photo = c
			return g
		}
	}
	return nil
}

// fitPhoto turns a photo to gray and fits it to the whole screen.
func fitPhoto(c string) *image.Gray {
	f, err := os.Open(c)
	if err != nil {
		logln("sleep photo", err)
		return nil
	}
	defer f.Close()
	i, _, err := image.Decode(f)
	if err != nil {
		logln("sleep photo", c, err)
		return nil
	}
	g := fillFrame(toGray(i), L, H)
	stretchContrast(g)
	brighten(g, 165)
	dither(g)
	return g
}

func (a *App) sleepScreen() {
	f := a.lastBook()
	if a.b.state.Screen == 3 {
		if g := a.sleepPhoto(); g != nil {
			a.t.blit(g, 0, 0, false)
			return
		}
	}
	if a.b.state.Screen == 2 {
		if _, ok := a.top().(*Reading); ok {
			return // the page stays on screen
		}
	}
	a.page()
	var shorts []*Passage
	for _, p := range a.b.passages {
		if n := len(p.Text); n > 40 && n < 420 {
			shorts = append(shorts, p)
		}
	}
	if f == nil && len(shorts) == 0 { // new e-reader: an empty screen would look like a failure
		a.txt(a.lit(22), 201, 272, "En veille", a.t.ink, 1)
		return
	}
	if f != nil && (a.b.state.Screen == 1 || len(shorts) == 0) { // no passage to show: the cover
		w, h := sizes[1].w, sizes[1].h
		if g := a.b.cover(f.Path, true); g != nil {
			a.t.blit(resize(g, w*2, h*2), (L-2*w)/2, (H-2*h)/2, a.nuitOn)
		} else {
			a.coverArt(f.Path, f.Title, 142, 180, true)
		}
		return
	}
	if len(shorts) > 0 {
		p := shorts[rand.IntN(len(shorts))]
		l := wrap(a.lit(23), p.clean(), float32(u(322)), 8)
		y := 113.0
		for _, s := range l {
			a.txt(a.lit(23), 40, y, s, a.t.ink, 0)
			y += 35
		}
		t, n := a.b.titleOf(p.Book)
		if a.b.records[p.Book] != nil && n != "" {
			t = n + ", " + t
		}
		a.txt(a.atk(14), 40, y+6, a.atk(14).truncate(t, float32(u(322))), a.t.average, 0)
	}
	if f != nil {
		a.coverArt(f.Path, f.Title, 40, 450, false)
		a.txt(a.lit(17), 94, 471, a.lit(17).truncate(f.Title, float32(u(270))), a.t.ink, 0)
		a.txt(a.atk(13), 94, 491, pct(a.b.progress(f.Path).Pct), a.t.average, 0)
	}
}
