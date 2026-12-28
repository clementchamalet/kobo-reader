package main

import (
	"fmt"
	"image"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	panelNone = iota
	panelMenu
	panelText
	panelLight
	panelPassage
	panelDefinition
	panelNote
)

// chap: a chapter read and laid out. ready closes when everything is available.
type chap struct {
	ready  chan struct{}
	blocks []Block
	pages  []Page
	flat   []rune // text where each position designates a character
}

type key struct{ c, p int }

type view struct {
	ready chan struct{}
	t     *Canvas
}

type Reading struct {
	f           *Record
	s           *Progress
	l           *Book
	c, p        int
	panel       int
	sel         *Passage
	underlining bool   // the finger is underlining
	anchor      [2]int // first word touched
	span        [2]int // range followed by the finger
	word        string
	defLines    []string
	defPage     int
	dragPos     float64 // position of the slider while it is held, otherwise < 0
	last        time.Time

	mentions []mention // the defined word, elsewhere
	note     []line    // footnote on display
	notePage int
	origin   *key // where the jump started: chapter and position
	turned   int  // pages turned since
	finished bool // the last page is on display

	mu     sync.Mutex
	chaps  map[int]*chap
	views  map[key]*view
	free   []*Canvas
	gen    int
	target key // page on screen or about to be: never recycled
	j      *fontSet
	pal    palette
	dark   bool
	marks  map[int][][2]int
	toc    []entry
}

func (a *App) read(f *Record) { a.readFrom(f, nil) }

func (a *App) readAt(f *Record, p *Passage) { a.readFrom(f, p) }

func (a *App) readFrom(f *Record, p *Passage) {
	s := a.b.progress(f.Path)
	if e := a.openReading(f); e != nil && p != nil { // the book is already open underneath
		if p.Start < 0 {
			e.locate(p)
		}
		e.countTime()
		e.panel = panelNone
		e.jump(func() { e.goTo(p.Chap, max(p.Start, 0)) })
		a.show(page)
		e.record(a)
		e.prepare(a)
		return
	}
	a.closeAll()
	if f.manga() {
		a.readManga(f, s)
		return
	}
	l, err := openBook(a.b.openPath(f))
	if err != nil {
		logln("open", f.Path, err)
		a.say("Ce livre ne s’ouvre pas")
		return
	}
	e := &Reading{f: f, s: s, l: l, dragPos: -1, last: time.Now(), chaps: map[int]*chap{}, views: map[key]*view{}, toc: l.rawToc}
	e.configure(a)
	chapter, pos := clamp(s.Chap, 0, len(l.spine)-1), s.Pos
	if s.File != "" { // position inherited from the Kobo software
		chapter, pos = e.legacyPosition(s)
		s.File = ""
	}
	if s.State == finished {
		chapter, pos = 0, 0
	}
	if p == nil && (s.State == finished || s.Start == 0 && s.Pct == 0) {
		s.Start = time.Now().Unix()
	}
	if p != nil {
		if s.State == inProgress && s.Chap+s.Pos > 0 {
			e.origin = &key{chapter, pos}
		}
		if p.Start < 0 {
			e.locate(p)
		}
		chapter, pos = p.Chap, max(p.Start, 0)
	} else {
		s.State = inProgress
	}
	s.Seen = time.Now().Unix()
	a.dirty = true
	e.goTo(chapter, pos)
	e.arrive()
	e.locateAll(a)
	a.stack = append(a.stack, e)
	a.show(page)
	e.prepare(a)
}

// configure applies the text and color settings; pages already drawn are forgotten.
func (e *Reading) configure(a *App) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.j != a.j {
		e.chaps = map[int]*chap{}
	}
	e.j, e.pal, e.dark = a.j, a.t.palette, a.nuitOn
	e.views = map[key]*view{}
	e.gen++
	e.marks = map[int][][2]int{}
	for _, p := range a.b.passages {
		if p.Book == e.f.Path && p.Start >= 0 {
			e.marks[p.Chap] = append(e.marks[p.Chap], [2]int{p.Start, p.End})
		}
	}
}

func (e *Reading) forget() {
	e.mu.Lock()
	e.views = map[key]*view{}
	e.gen++
	e.pal = palette{}
	e.mu.Unlock()
}

func (e *Reading) chapter(i int) *chap {
	e.mu.Lock()
	c := e.chaps[i]
	if c != nil {
		e.mu.Unlock()
		<-c.ready
		return c
	}
	c = &chap{ready: make(chan struct{})}
	e.chaps[i] = c
	j := e.j
	e.mu.Unlock()
	defer close(c.ready)
	b, err := e.l.chapter(i, "")
	if err != nil {
		logln("chapter", i, err)
	}
	c.blocks = b
	c.pages = j.compose(b, e.l.imageSize)
	c.flat = flatten(b, c.pages[len(c.pages)-1].end)
	return c
}

func flatten(bs []Block, n int) []rune {
	r := make([]rune, n)
	for i := range r {
		r[i] = '\n'
	}
	for i := range bs {
		p := bs[i].start
		for _, m := range bs[i].runs {
			for _, x := range m.text {
				if p < n {
					r[p] = x
				}
				p++
			}
		}
	}
	return r
}

func (e *Reading) goTo(c, pos int) {
	e.c = clamp(c, 0, len(e.l.spine)-1)
	e.p = pageOf(e.chapter(e.c).pages, pos)
}

func (e *Reading) neighbor(k key, dir int) (key, bool) {
	k.p += dir
	if k.p >= 0 && k.p < len(e.chapter(k.c).pages) {
		return k, true
	}
	k.c += dir
	if k.c < 0 || k.c >= len(e.l.spine) {
		return k, false
	}
	k.p = 0
	if dir < 0 {
		k.p = len(e.chapter(k.c).pages) - 1
	}
	return k, true
}

// drawn guarantees that the page is ready, by drawing it here or waiting for whoever is drawing it.
func (e *Reading) drawn(k key) {
	e.mu.Lock()
	if v := e.views[k]; v != nil {
		e.mu.Unlock()
		<-v.ready
		return
	}
	v := &view{ready: make(chan struct{})}
	e.views[k] = v
	var t *Canvas
	if n := len(e.free); n > 0 {
		t, e.free = e.free[n-1], e.free[:n-1]
	} else {
		t = &Canvas{Gray: image.NewGray(image.Rect(0, 0, L, H))}
	}
	t.palette = e.pal
	marks, j := e.marks[k.c], e.j
	e.mu.Unlock()
	e.render(t, j, k, marks)
	v.t = t
	close(v.ready)
}

// prepare draws the next page in advance, then the previous one.
func (e *Reading) prepare(a *App) {
	e.mu.Lock()
	gen := e.gen
	e.mu.Unlock()
	k := key{e.c, e.p}
	go func() {
		keep := map[key]bool{k: true}
		for _, dir := range []int{1, -1} {
			v, ok := e.neighbor(k, dir)
			if !ok {
				continue
			}
			e.mu.Lock()
			expired := e.gen != gen
			e.mu.Unlock()
			if expired {
				return
			}
			e.drawn(v)
			keep[v] = true
		}
		if w, ok := e.neighbor(k, 1); ok { // and the next chapter, if it is close
			e.neighbor(w, 1)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.gen != gen {
			return
		}
		for c, v := range e.views {
			if keep[c] || c == e.target {
				continue
			}
			select {
			case <-v.ready:
				delete(e.views, c)
				if len(e.free) < 3 {
					e.free = append(e.free, v.t)
				}
			default:
			}
		}
		for c := range e.chaps {
			if abs(c-k.c) > 2 {
				delete(e.chaps, c)
			}
		}
	}()
}

func (e *Reading) pct(c, pos int) float64 {
	var before int64
	for i := 0; i < c; i++ {
		before += e.l.weight[i]
	}
	ch := e.chapter(c)
	portion := float64(pos) / float64(max(1, len(ch.flat)))
	return (float64(before) + portion*float64(e.l.weight[c])) / float64(e.l.total) * 100
}

func (e *Reading) pctPosition(p float64) (int, float64) {
	v := int64(p / 100 * float64(e.l.total))
	for i, w := range e.l.weight {
		if v < w || i == len(e.l.weight)-1 {
			return i, clamp(float64(v)/float64(w), 0, 1)
		}
		v -= w
	}
	return 0, 0
}

func (e *Reading) goToPct(p float64) {
	c, portion := e.pctPosition(p)
	e.goTo(c, int(portion*float64(len(e.chapter(c).flat))))
}

// legacyPosition finds "file.html#point(/1/4/174/2:0)" from the Kobo software, or else its percentage.
func (e *Reading) legacyPosition(s *Progress) (int, int) {
	name, point, _ := strings.Cut(s.File, "#")
	for i, n := range e.l.spine {
		if n != name && !strings.HasSuffix(n, "/"+name) && !strings.HasSuffix(name, "/"+n) {
			continue
		}
		point, ok := strings.CutPrefix(point, "point(")
		if !ok {
			return i, 0
		}
		point, _, _ = strings.Cut(point, ":")
		b, err := e.l.chapter(i, point)
		if err != nil {
			break
		}
		for k := range b {
			for _, x := range b[k].anchors {
				if x == bookmarkAnchor {
					return i, b[k].start
				}
			}
		}
		return i, 0
	}
	c, portion := e.pctPosition(s.Pct)
	return c, int(portion * float64(len(e.chapter(c).flat)))
}

// --- Drawing a page

func (e *Reading) render(t *Canvas, j *fontSet, k key, marks [][2]int) {
	t.fill(t.Rect, t.paper)
	pages := e.chapter(k.c).pages
	if k.p >= len(pages) {
		return
	}
	pg := &pages[k.p]
	for _, m := range marks {
		underline(t, pg, m[0], m[1])
	}
	for i := range pg.lines {
		li := &pg.lines[i]
		for n := range li.frags {
			f := &li.frags[n]
			t.write(f.p, f.x, li.base+f.top, f.t, t.ink)
		}
	}
	for _, y := range pg.rules {
		t.fill(image.Rect(L/2-u(20), y, L/2+u(20), y+2), t.average)
	}
	for _, v := range pg.images {
		im, err := e.l.readImage(v.name)
		if err != nil {
			continue
		}
		g := resize(toGray(im), v.r.Dx(), v.r.Dy())
		dither(g)
		t.blit(g, v.r.Min.X, v.r.Min.Y, e.dark)
	}
}

// footer: the book and the progress; after a jump, a way back. When tapped, the percentage becomes the time left in the chapter.
func (e *Reading) footer(a *App) {
	p, t, j := footSize(), a.t, e.j
	y := u(524) + int(p.ppem)*35/6400
	pos := e.pageStart()
	av := pct(e.pct(e.c, pos))
	if e.c == len(e.l.spine)-1 && e.p == len(e.chapter(e.c).pages)-1 {
		av = pct(100)
	}
	if a.b.state.TimeLeft {
		av = e.remaining(a)
	}
	l := p.width(av)
	t.write(p, float32(L-j.margin)-l, y, av, t.average)
	if e.panel == panelNone {
		a.zone(334, 507, 68, 36, func() { a.b.state.TimeLeft = !a.b.state.TimeLeft; a.dirty = true; a.show(menus) })
	}
	if e.origin == nil {
		t.write(p, float32(j.margin), y, p.truncate(e.f.Title, float32(L-2*j.margin)-l-60), t.average)
		return
	}
	x := float64(j.margin) * 402 / L
	a.iconLine(t.ink, 1.4, pt{x + 6, 518}, pt{x + 1, 523.5}, pt{x + 6, 529})
	t.write(p, float32(j.margin+u(13)), y, "Revenir à "+pct(e.pct(e.origin.c, e.origin.p)), t.ink)
	if e.panel == panelNone {
		a.zone(0, 503, 150, 40, func() {
			e.countTime()
			o := *e.origin
			e.origin = nil
			e.goTo(o.c, o.p)
			a.show(page)
			e.record(a)
			e.prepare(a)
		})
	}
}

// jump remembers the place being left; several jumps in a row lead back to the first one.
func (e *Reading) jump(f func()) {
	if e.origin == nil {
		e.origin = &key{e.c, e.pageStart()}
	}
	e.turned = 0
	f()
	e.arrive()
}

// arrive: back on the starting page, there is nothing left to offer.
func (e *Reading) arrive() {
	if o := e.origin; o != nil && o.c == e.c && pageOf(e.chapter(e.c).pages, o.p) == e.p {
		e.origin = nil
	}
}

const defaultSpeed = 20.0 // characters per second, before any measurement

// remaining estimates the time before the next entry of the table of contents, at the speed measured on previous pages.
func (e *Reading) remaining(a *App) string {
	pos := e.pageStart()
	ch := e.chapter(e.c)
	what := "du chapitre"
	end, inside := len(ch.flat), e.c
	nextPage := false
	for i := range e.toc {
		t := &e.toc[i]
		if t.chapter < e.c || nextPage && t.chapter > inside {
			continue
		}
		p := 0
		if t.chapter == e.c {
			if p = e.entryPosition(t); p <= pos {
				continue
			}
		}
		if !nextPage || t.chapter < inside || p < end {
			end, inside, nextPage = p, t.chapter, true
		}
	}
	n := float64(end - pos)
	if !nextPage {
		inside = len(e.l.spine)
		if len(e.toc) == 0 {
			what = "du livre"
		}
	}
	if inside > e.c { // the files in between, in proportion to their weight
		n = float64(len(ch.flat) - pos)
		for i := e.c + 1; i < inside; i++ {
			n += float64(e.l.weight[i]) * float64(len(ch.flat)) / float64(e.l.weight[e.c])
		}
	}
	v := a.b.state.Speed
	if v == 0 {
		v = defaultSpeed
	}
	m := int(n/v/60 + 0.5)
	if m < 1 {
		return "Moins d’une minute avant la fin " + what
	}
	return duration(m*60) + " avant la fin " + what
}

// trackSpeed keeps the reading speed up to date, ignoring pages flipped through and those where the reader stopped.
func (e *Reading) trackSpeed(a *App) {
	pg := &e.chapter(e.c).pages[e.p]
	n, d := float64(pg.end-pg.start), time.Since(e.last).Seconds()
	if n < 250 || d < 4 || n/d > 70 || n/d < 5 {
		return
	}
	v := &a.b.state.Speed
	if *v == 0 {
		*v = n / d
	} else {
		*v += (n/d - *v) / 20
	}
}

var footSize = sync.OnceValue(func() *Font { return openFont(ttfInterface, 13.0*L/402) })

func (f *fragment) xOf(pos int) float32 {
	n := pos - f.start
	if n <= 0 {
		return f.x
	}
	for i := range f.t {
		if n == 0 {
			return f.x + f.p.width(f.t[:i])
		}
		n--
	}
	return f.x + f.l
}

func underline(t *Canvas, pg *Page, start, end int) {
	for i := range pg.lines {
		li := &pg.lines[i]
		if li.end <= start || li.start >= end {
			continue
		}
		x0, x1 := float32(-1), float32(0)
		for n := range li.frags {
			f := &li.frags[n]
			following := li.end
			if n+1 < len(li.frags) {
				following = li.frags[n+1].start
			}
			if following <= start || f.start >= end {
				continue
			}
			if x0 < 0 {
				x0 = f.xOf(start)
			}
			x1 = f.xOf(end)
		}
		y := li.base + u(3.6)
		t.fill(image.Rect(int(x0), y, int(x1), y+u(1.6)), t.ink)
	}
}

// posAt gives the position of the character under the finger.
func (e *Reading) posAt(x, y int) (int, bool) {
	c := e.chapter(e.c)
	pg := &c.pages[e.p]
	better, dist := -1, e.j.height
	for i := range pg.lines {
		if d := abs(pg.lines[i].base - e.j.height/4 - y); d < dist {
			better, dist = i, d
		}
	}
	if better < 0 {
		return 0, false
	}
	fs := pg.lines[better].frags
	for i := range fs {
		f := &fs[i]
		if float32(x) < f.x+f.l || i == len(fs)-1 {
			n := len([]rune(f.t))
			return f.start + clamp(int((float32(x)-f.x)/f.l*float32(n)), 0, n-1), true
		}
	}
	return 0, false
}

func textBetween(t []rune, a, z int) string {
	return strings.TrimSpace(strings.ReplaceAll(string(t[clamp(a, 0, len(t)):clamp(z, 0, len(t))]), "\n", " "))
}

// locate finds a passage by its text, ignoring blanks and accents.
func (e *Reading) locate(p *Passage) bool {
	if p.Chap < 0 || p.Chap >= len(e.l.spine) {
		return false
	}
	shrink := func(t []rune) (string, []int) {
		var b strings.Builder
		var o []int
		for i, r := range t {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				r = unicode.ToLower(r)
				b.WriteRune(r)
				for range string(r) {
					o = append(o, i)
				}
				for k := len(string(r)); k > 1; k-- {
					o = append(o, i)
				}
			}
		}
		return b.String(), o
	}
	q, _ := shrink([]rune(p.Text))
	if q == "" {
		return false
	}
	for _, d := range []int{0, 1, -1, 2, -2} {
		if p.Chap+d < 0 || p.Chap+d >= len(e.l.spine) {
			continue
		}
		t, o := shrink(e.chapter(p.Chap + d).flat)
		if i := strings.Index(t, q); i >= 0 {
			p.Chap, p.Start, p.End = p.Chap+d, o[i], o[i+len(q)-1]+1
			return true
		}
	}
	return false
}

func (e *Reading) locateAll(a *App) {
	var l []*Passage
	for _, p := range a.b.passages {
		if p.Book == e.f.Path && p.Start < 0 {
			l = append(l, p)
		}
	}
	if len(l) == 0 {
		e.mergeAll(a)
		return
	}
	copies := make([]Passage, len(l))
	for i, p := range l {
		copies[i] = *p
	}
	go func() {
		n := 0
		for i := range copies {
			if e.locate(&copies[i]) {
				n++
			}
		}
		a.tasks <- func() {
			for i, p := range l {
				*p = copies[i]
			}
			if n > 0 {
				a.dirtyPassages = true
				if a.top() == Screen(e) && !a.asleep {
					e.configure(a)
					a.show(fast)
					e.prepare(a)
				}
			}
			e.mergeAll(a)
		}
	}()
}

// mergeAll merges, in the background, the neighboring passages already saved for this book.
func (e *Reading) mergeAll(a *App) {
	ends, chaps := map[int][]*Passage{}, []int{}
	for _, p := range a.b.passages {
		if p.Book == e.f.Path && p.Start >= 0 {
			for _, q := range ends[p.Chap] {
				if p.Start <= q.End+3 && q.Start <= p.End+3 {
					chaps = append(chaps, p.Chap)
					break
				}
			}
			ends[p.Chap] = append(ends[p.Chap], p)
		}
	}
	if len(chaps) == 0 {
		return
	}
	go func() {
		for _, c := range chaps {
			e.chapter(c)
		}
		a.tasks <- func() {
			if a.top() != Screen(e) || e.underlining {
				return
			}
			n := false
			for _, c := range chaps {
				n = e.mergeChapter(a, c) || n
			}
			if n && !a.asleep {
				e.configure(a)
				a.show(fast)
				e.prepare(a)
			}
		}
	}()
}

// mergeChapter joins the passages of a chapter that overlap or are only separated by blanks.
func (e *Reading) mergeChapter(a *App, c int) bool {
	t := e.chapter(c).flat
	var l []*Passage
	for _, p := range a.b.passages {
		if p.Book == e.f.Path && p.Chap == c && p.Start >= 0 && p.End <= len(t) {
			l = append(l, p)
		}
	}
	sort.SliceStable(l, func(i, j int) bool { return l[i].Start < l[j].Start })
	n := false
	for i, k := 0, 1; k < len(l); k++ {
		p, q := l[i], l[k]
		if q.Start > p.End && strings.TrimSpace(string(t[p.End:q.Start])) != "" {
			i = k
			continue
		}
		p.End, p.Date = max(p.End, q.End), max(p.Date, q.Date)
		if len(p.Sent)+len(q.Sent) > 0 { // the note already contains parts of it
			p.Sent = append(slices.Clone(p.Sent), q.Sent...)
		}
		p.Text = textBetween(t, p.Start, p.End)
		a.b.remove(q)
		n, a.dirtyPassages = true, true
	}
	return n
}

// --- Screen

func (e *Reading) draw(a *App) {
	if e.pal != a.t.palette || e.j != a.j {
		pos := e.pageStart()
		e.configure(a)
		e.goTo(e.c, pos)
	}
	k := key{e.c, e.p}
	e.mu.Lock()
	e.target = k
	e.mu.Unlock()
	e.drawn(k)
	e.mu.Lock()
	copy(a.t.Pix, e.views[k].t.Pix)
	e.mu.Unlock()
	if e.underlining {
		underline(a.t, &e.chapter(e.c).pages[e.p], e.span[0], e.span[1])
	}
	e.footer(a)
	footer := slices.Clone(a.zones)
	close := func() { e.panel = panelNone; a.show(menus) }
	if e.panel != panelNone {
		a.zone(0, 0, 402, 543, close)
	}
	switch e.panel {
	case panelNone:
		a.zone(0, 0, 402, 543, func() { e.turn(a, 1) })
		a.zone(0, 0, 134, 543, func() { e.turn(a, -1) })
		a.zone(134, 135, 134, 270, func() { e.panel = panelMenu; a.show(menus) })
		e.noteRefs(a)
		a.zones = append(a.zones, footer...)
	case panelMenu:
		e.menu(a)
	case panelText:
		e.setText(a)
	case panelLight:
		e.setLight(a)
	case panelPassage:
		e.passageBar(a)
	case panelDefinition:
		e.definition(a)
	case panelNote:
		e.footnote(a)
	}
}

// noteRefs makes the footnote marks of the page tappable.
func (e *Reading) noteRefs(a *App) {
	pg := &e.chapter(e.c).pages[e.p]
	for i := range pg.lines {
		li := &pg.lines[i]
		for n := range li.frags {
			f := &li.frags[n]
			if f.link == "" {
				continue
			}
			w := max(int(f.l)+u(22), u(38))
			x, y := int(f.x+f.l/2), li.base-e.j.height/3
			a.zones = append(a.zones, zone{r: image.Rect(x-w/2, y-u(17), x+w/2, y+u(17)), tap: func() { e.openNote(a, f.link, f.t) }})
		}
	}
}

func (e *Reading) openNote(a *App, link, ref string) {
	bs := e.l.footnote(link, ref)
	if len(bs) == 0 { // dead link: the page turns, as anywhere else
		e.turn(a, 1)
		return
	}
	bs[0].runs = append([]textRun{{text: strings.Trim(ref, "[]()"), style: superscript}, {text: "\u00a0"}}, bs[0].runs...)
	j := a.noteFonts()
	e.note, e.notePage = nil, 0
	j.mu.Lock()
	for i := range bs {
		e.note = append(e.note, j.cut(&bs[i])...)
	}
	j.mu.Unlock()
	e.panel = panelNote
	a.show(menus)
}

func (e *Reading) footnote(a *App) {
	j := a.noteFonts()
	spacing := float64(j.height) * 402 / L
	n := max(3, int(290/spacing))
	pages := (len(e.note) + n - 1) / n
	e.notePage %= pages
	ls := e.note[e.notePage*n : min(len(e.note), e.notePage*n+n)]
	footer := 0.0
	if pages > 1 {
		footer = 22
	}
	h := spacing*float64(min(len(e.note), n)) + 30 + footer
	y := e.sheet(a, h)
	for k := range ls {
		ls[k].base = int(float64(j.height) * (float64(k) + 0.72))
	}
	a.drawLines(j, ls, u(y+14))
	if pages > 1 {
		a.txt(a.atk(13), margin+width, 527, fmt.Sprintf("%d / %d", e.notePage+1, pages), a.t.average, 2)
		a.zone(0, y, 402, h, func() { e.notePage++; a.show(menus) })
	}
}

func (e *Reading) pageStart() int { return e.chapter(e.c).pages[e.p].start }

func (a *App) sheet(h float64) float64 {
	y := 543 - h
	a.t.fill(rect(0, y, 402, h), a.t.paper)
	a.rule(0, y, 402, 2, a.t.ink)
	a.zone(0, y, 402, h, func() {})
	return y
}

// sheet is a panel laid over the page; the line of text it would cut in half disappears.
func (e *Reading) sheet(a *App, h float64) float64 {
	e.clearCut(a, 543-h)
	return a.sheet(h)
}

func (e *Reading) clearCut(a *App, y float64) {
	for _, li := range e.chapter(e.c).pages[e.p].lines {
		if h, b := li.base-e.j.height*6/10, li.base+e.j.height*3/10; h < u(y) && b > u(y) {
			a.t.fill(image.Rect(0, h, L, b), a.t.paper)
		}
	}
}

// slider: pos between 0 and 1.
func (a *App) slider(x, y, w, pos float64, f func(float64, bool)) {
	a.rule(x, y, w, 0.8, a.t.ink)
	a.t.fill(rect(x+pos*(w-6), y-9, 6, 19), a.t.ink)
	a.zones = append(a.zones, zone{r: rect(x, y-20, w, 40), drag: f})
}

type action struct {
	name string
	tap  func()
}

// actions spreads words over the width, the first on the left and the last on the right.
func (a *App) actions(y float64, l []action, inactive int) {
	p := a.atk(14.5)
	total := 0.0
	w := make([]float64, len(l))
	for i, x := range l {
		w[i] = float64(p.width(x.name)) * 402 / L
		total += w[i]
	}
	empty := (width - total) / float64(max(1, len(l)-1))
	x := margin
	for i, c := range l {
		g := a.t.ink
		if i == inactive {
			g = a.t.average
		}
		a.txt(p, x, y, c.name, g, 0)
		if c.tap != nil {
			a.zone(x-empty/2, y-25, w[i]+empty, 50, c.tap)
		}
		x += w[i] + empty
	}
}

func (e *Reading) menu(a *App) {
	e.clearCut(a, 56)
	a.t.fill(rect(0, 0, 402, 56), a.t.paper)
	a.rule(0, 54, 402, 2, a.t.ink)
	a.zone(0, 0, 402, 56, func() {})
	a.chevron(margin-1, 28, a.t.ink)
	a.zone(0, 0, 134, 56, a.home)

	y := e.sheet(a, 136)
	pos := e.pct(e.c, e.pageStart())
	title := e.chapterTitle(e.c, e.pageStart())
	if e.dragPos >= 0 {
		pos = e.dragPos
		c, portion := e.pctPosition(pos)
		title = e.approxTitle(c, portion)
	}
	if title == "" {
		title = e.f.Title
	}
	p := a.lit(18)
	a.txt(p, margin, y+29, p.truncate(title, float32(u(290))), a.t.ink, 0)
	a.txt(a.atk(15), margin+width, y+30, pct(pos), a.t.ink, 2)
	a.slider(margin, y+62, width, pos/100, func(f float64, end bool) {
		e.dragPos = f * 100
		if end {
			e.countTime()
			e.jump(func() { e.goToPct(e.dragPos) })
			e.dragPos = -1
			a.show(page)
			e.prepare(a)
			return
		}
		a.show(fast)
	})
	a.actions(y+105, []action{
		{"Sommaire", func() { a.open(&TocScreen{e: e}) }},
		{"Passages", func() { a.open(a.bookPassages(e.f.Path)) }},
		{"Texte", func() { e.panel = panelText; a.show(menus) }},
		{"Lumière", func() { e.panel = panelLight; a.show(menus) }},
	}, -1)
}

func decimalComma(v float64, d int) string {
	return strings.Replace(strconv.FormatFloat(v, 'f', d, 64), ".", ",", 1)
}

func (e *Reading) setText(a *App) {
	t := &a.b.state.Text
	y := e.sheet(a, 204) + 8
	change := func(f func(dir float64)) [2]func() {
		do := func(s float64) func() {
			return func() {
				before := *t
				f(s)
				if *t == before {
					return
				}
				a.dirty = true
				a.j = newFontSet(*t)
				a.show(menus)
				e.prepare(a)
			}
		}
		return [2]func(){do(-1), do(1)}
	}
	for i, r := range []struct {
		name, value, minus, plus string
		f                        [2]func()
	}{
		{"Police", [...]string{"Literata", "Atkinson"}[t.Font], "‹", "›", change(func(s float64) { t.Font = 1 - t.Font })},
		{"Taille", decimalComma(t.Size/halfPixel/2, 1) + " pt", "−", "+", change(func(s float64) { t.Size = clamp(t.Size+s*halfPixel, 14*halfPixel, 30*halfPixel) })},
		{"Interligne", decimalComma(t.LineSpacing, 1), "−", "+", change(func(s float64) { t.LineSpacing = clamp(float64(int(t.LineSpacing*10+s+0.5))/10, 1.2, 2) })},
		{"Marges", strconv.Itoa(t.Margins) + " mm", "−", "+", change(func(s float64) { t.Margins = clamp(t.Margins+int(s), 3, 14) })},
	} {
		yc := y + 47*float64(i) + 23.5
		a.txt(a.lit(16), margin, yc, r.name, a.t.ink, 0)
		a.txt(a.atk(21), margin+width-6, yc, r.plus, a.t.ink, 2)
		a.txt(a.atk(15), margin+width-62, yc, r.value, a.t.ink, 1)
		a.txt(a.atk(21), margin+width-120, yc, r.minus, a.t.ink, 0)
		a.zone(margin+width-145, yc-23, 83, 47, r.f[0])
		a.zone(margin+width-62, yc-23, 89, 47, r.f[1])
		if i < 3 {
			a.rule(margin, yc+23, width, 0.5, a.t.faint)
		}
	}
}

func (e *Reading) setLight(a *App) {
	l := &a.b.state.Light
	y := e.sheet(a, 181)
	for i, r := range []struct {
		name string
		v    *int
	}{{"Intensité", &l.Brightness}, {"Chaleur", &l.Warmth}} {
		yc := y + 38 + 46*float64(i)
		a.txt(a.lit(16), margin, yc, r.name, a.t.ink, 0)
		a.txt(a.atk(15), margin+width, yc, strconv.Itoa(*r.v)+"\u00a0%", a.t.ink, 2)
		a.slider(119, yc, 198, float64(*r.v)/100, func(f float64, end bool) {
			*r.v = int(f*100 + 0.5)
			a.ap.light(l.Brightness, l.Warmth)
			a.dirty = true
			a.show(fast)
		})
	}
	for i, m := range [...]string{"Jour", "Nuit", "Auto"} {
		x := margin + 116*float64(i)
		g := a.t.ink
		if i == l.Mode {
			a.t.fill(rect(x, y+116, 116, 48), g)
			g = a.t.paper
		}
		a.txt(a.atk(14.5), x+58, y+140, m, g, 1)
		a.zone(x, y+112, 116, 56, func() {
			before := a.nuitOn
			l.Mode = i
			a.dirty = true
			a.applyLight()
			if before != a.nuitOn {
				a.show(clean)
				e.prepare(a)
			} else {
				a.show(menus)
			}
		})
	}
}

func (e *Reading) passageBar(a *App) {
	y := e.sheet(a, 56)
	a.actions(y+29, []action{
		{"Définir", func() { e.define(a) }},
		{"Retirer", func() {
			a.b.remove(e.sel)
			a.dirtyPassages = true
			e.panel = panelNone
			e.configure(a)
			a.show(menus)
			e.prepare(a)
		}},
	}, -1)
}

func (e *Reading) define(a *App) {
	e.defLines, e.defPage = a.dict.search(e.word), 0
	e.mentions = a.mentions(e.word, func(p *Passage) bool {
		return p.Book == e.f.Path && p.Chap == e.c && p.Start < e.anchor[1] && e.anchor[0] < p.End
	})
	e.panel = panelDefinition
	a.show(menus)
}

func (e *Reading) definition(a *App) {
	p := a.atk(15)
	var l []string
	for _, d := range e.defLines {
		l = append(l, wrap(p, d, float32(u(width)), 40)...)
	}
	if len(l) == 0 {
		l = []string{"Mot absent du dictionnaire."}
	}
	const n = 9
	pages := (len(l) + n - 1) / n
	e.defPage %= pages
	l = l[e.defPage*n : min(len(l), e.defPage*n+n)]
	bottom := 0.0
	if len(e.mentions) > 0 {
		bottom = 46
	}
	height := n
	if pages == 1 {
		height = len(l)
	}
	y := e.sheet(a, 64+22*float64(height)+bottom)
	defer func() {
		if bottom > 0 {
			a.rule(margin, 543-bottom-4, width, 0.5, a.t.faint)
			where := "Dans mes livres"
			if a.b.state.Notes {
				where += " et mes notes"
			}
			a.txt(a.atk(15), margin, 518, where, a.t.ink, 0)
			a.next(margin+width-2, 518, a.t.ink)
			a.zone(0, 543-bottom-4, 402, bottom+4, func() { a.open(&Mentions{word: e.word, l: e.mentions}) })
		}
	}()
	a.txt(a.lit(20), margin, y+28, e.word, a.t.ink, 0)
	if pages > 1 {
		a.txt(a.atk(13), margin+width, y+29, fmt.Sprintf("%d / %d", e.defPage+1, pages), a.t.average, 2)
		a.zone(0, y, 402, 543-y, func() { e.defPage++; a.show(menus) })
	}
	for i, s := range l {
		a.txt(p, margin, y+58+22*float64(i), s, a.t.ink, 0)
	}
}

// held: a long press underlines from the first word touched to the one it reaches. Without dragging, it designates a word.
func (e *Reading) held(a *App, x, y int, end bool) {
	if e.panel != panelNone {
		return
	}
	t := e.chapter(e.c).flat
	pos, ok := e.posAt(x, y)
	if !e.underlining {
		if end || !ok {
			return
		}
		e.word, e.anchor = wordAt(t, pos), wholeWord(t, pos)
		e.underlining, e.span = true, e.anchor
		a.show(fast)
		return
	}
	if ok {
		m := wholeWord(t, pos)
		if n := [2]int{min(m[0], e.anchor[0]), max(m[1], e.anchor[1])}; n != e.span {
			e.span = n
			if !end {
				a.show(fast)
			}
		}
	}
	if !end {
		return
	}
	e.underlining = false
	if e.span == e.anchor {
		for _, p := range a.b.passages {
			if p.Book == e.f.Path && p.Chap == e.c && p.Start < e.anchor[1] && e.anchor[0] < p.End {
				e.sel, e.panel = p, panelPassage
				a.show(menus)
				return
			}
		}
		e.define(a)
		return
	}
	a.b.passages = append(a.b.passages, &Passage{Book: e.f.Path, Chap: e.c, Start: e.span[0], End: e.span[1],
		Text: textBetween(t, e.span[0], e.span[1]), Date: time.Now().Unix(), Where: place(e.f.Title, e.chapterTitle(e.c, e.span[0]))})
	a.dirtyPassages = true
	e.mergeChapter(a, e.c)
	e.configure(a)
	a.show(fast)
	e.prepare(a)
}

// wholeWord: the word under the finger with its punctuation, including the one a space separates from it.
func wholeWord(t []rune, pos int) [2]int {
	blank := func(i int) bool { return t[i] == ' ' || t[i] == '\n' || t[i] == '\t' }
	for pos > 0 && blank(pos) {
		pos--
	}
	a, z := pos, pos
	for a > 0 && !blank(a-1) {
		a--
	}
	for z < len(t) && !blank(z) {
		z++
	}
	for a > 1 && t[a-1] == ' ' && strings.ContainsRune("«“—–", t[a-2]) {
		a -= 2
	}
	for z+1 < len(t) && t[z] == ' ' && strings.ContainsRune(":;!?»”", t[z+1]) {
		z += 2
		for z < len(t) && !blank(z) {
			z++
		}
	}
	return [2]int{a, z}
}

func wordAt(t []rune, pos int) string {
	letter := func(i int) bool { return i >= 0 && i < len(t) && (unicode.IsLetter(t[i]) || t[i] == '-') }
	a, z := pos, pos
	for letter(a - 1) {
		a--
	}
	for letter(z) {
		z++
	}
	g := strings.ToLower(string(t[a:z]))
	switch { // the few words joined by an apostrophe
	case g == "aujourd" || g == "quelqu" || g == "presqu" || g == "prud":
		for z++; letter(z); z++ {
		}
	case g == "hui" || g == "homme" && a > 4 && t[a-2] == 'd' && t[a-3] == 'u':
		for a--; letter(a - 1); a-- {
		}
	}
	return strings.Trim(strings.ReplaceAll(string(t[a:min(z, len(t))]), "’", "'"), "-")
}

func (e *Reading) swipe(a *App, dir int) {
	if e.panel == panelNone {
		e.turn(a, dir)
	} else {
		e.panel = panelNone
		a.show(menus)
	}
}

// countTime adds the time spent on the page; beyond two minutes, the book is assumed to have been put down.
func (e *Reading) countTime() {
	e.s.ReadTime += int(min(time.Since(e.last), 2*time.Minute).Seconds())
	e.last = time.Now()
}

func (e *Reading) turn(a *App, dir int) {
	v, ok := e.neighbor(key{e.c, e.p}, dir)
	if dir > 0 {
		e.trackSpeed(a)
	}
	e.countTime()
	if !ok {
		if dir > 0 {
			e.s.State, e.s.Finished, e.s.Pct = finished, time.Now().Unix(), 100
			if e.s.Start == 0 { // started before the date was recorded: at the latest on the day of the first passage
				for _, p := range a.b.passagesOf(e.f.Path) {
					if e.s.Start == 0 || p.Date < e.s.Start {
						e.s.Start = p.Date
					}
				}
			}
			a.dirty, e.finished, e.origin = true, true, nil
			a.open(&EndScreen{e})
		}
		return
	}
	m := page
	a.pages++
	n := a.b.state.Cleanup
	if n == 0 && v.c != e.c && a.pages > 10 || n == 1 && a.pages >= 20 {
		m = clean
	}
	e.c, e.p = v.c, v.p
	if e.turned++; e.turned > 10 { // ten pages further, the book is really being read
		e.origin = nil
	}
	e.arrive()
	if a.postpone() {
		return
	}
	a.behind = false
	a.show(m)
	e.record(a)
	e.prepare(a)
}

func (e *Reading) record(a *App) {
	e.s.Chap, e.s.Pos = e.c, e.pageStart()
	e.s.Pct = min(e.pct(e.c, e.s.Pos), 99)
	e.s.Seen = time.Now().Unix()
	if e.s.State == toRead {
		e.s.State = inProgress
	}
	a.dirty = true
}

func (e *Reading) pause(a *App) {
	e.underlining = false
	if e.finished {
		return
	}
	e.countTime()
	if e.s.State != finished || e.c+e.p > 0 {
		if e.s.State == finished {
			e.s.State = inProgress
		}
		e.record(a)
	}
}

func (e *Reading) close(a *App) {
	e.pause(a)
	e.l.close()
	a.save()
}

// --- Table of contents

var reNumber = regexp.MustCompile(`(?i)^(?:chapitre|chapter|chap\.?|livre|partie)?\s*(\d{1,3}|[ivxlc]{1,7}|premier|première)\.?$`)

// parseNumber recognizes "V", "Chapitre 12", "Chapitre premier".
func parseNumber(s string) int {
	m := reNumber.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0
	}
	v := strings.ToLower(m[1])
	if strings.HasPrefix(v, "premi") {
		return 1
	}
	if n, err := strconv.Atoi(v); err == nil {
		return n
	}
	val := map[byte]int{'i': 1, 'v': 5, 'x': 10, 'l': 50, 'c': 100}
	n := 0
	for i := range len(v) {
		if i+1 < len(v) && val[v[i]] < val[v[i+1]] {
			n -= val[v[i]]
		} else {
			n += val[v[i]]
		}
	}
	return n
}

func (e *Reading) entryPosition(t *entry) int {
	if t.anchor == "" || t.start > 0 {
		return t.start
	}
	for _, b := range e.chapter(t.chapter).blocks {
		for _, x := range b.anchors {
			if x == t.anchor {
				t.start = b.start
				return b.start
			}
		}
	}
	return 0
}

// currentEntry: the last entry of the table of contents before the position.
func (e *Reading) currentEntry(c, pos int) int {
	r := -1
	for i := range e.toc {
		t := &e.toc[i]
		if t.chapter < c || t.chapter == c && (pos < 0 || e.entryPosition(t) <= pos) {
			if r < 0 || t.chapter > e.toc[r].chapter || t.chapter == e.toc[r].chapter && t.start >= e.toc[r].start {
				r = i
			}
		}
	}
	return r
}

func (e *Reading) entryName(i int) string {
	if i < 0 {
		return ""
	}
	t := e.toc[i]
	if parseNumber(t.title) > 0 {
		for k := i - 1; k >= 0; k-- {
			if e.toc[k].level < t.level {
				return e.toc[k].title + ", " + t.title
			}
		}
	}
	return t.title
}

func (e *Reading) chapterTitle(c, pos int) string { return e.entryName(e.currentEntry(c, pos)) }

// approxTitle loads no chapter: used while the slider moves.
func (e *Reading) approxTitle(c int, _ float64) string { return e.entryName(e.currentEntry(c, -1)) }

type TocScreen struct {
	e     *Reading
	n     int
	pages [][]tocRow
	ready bool
}

// tocRow: a title line, or up to ten numbers.
type tocRow struct {
	ids  []int
	nums bool
	h    float64
}

func (s *TocScreen) prepare(a *App) {
	e := s.e
	var l []tocRow
	for i := 0; i < len(e.toc); {
		k := i
		for k < len(e.toc) && parseNumber(e.toc[k].title) > 0 && e.toc[k].level == e.toc[i].level {
			k++
		}
		if k-i < 4 {
			l = append(l, tocRow{ids: []int{i}, h: 38})
			i++
			continue
		}
		for ; i < k; i += 10 {
			var ids []int
			for x := i; x < min(k, i+10); x++ {
				ids = append(ids, x)
			}
			l = append(l, tocRow{ids: ids, nums: true, h: 32})
		}
		i = k
	}
	y := 999.0
	cur := e.currentEntry(e.c, e.pageStart())
	s.pages = nil
	for _, r := range l {
		if y+r.h > 535 {
			s.pages, y = append(s.pages, nil), top
		}
		d := len(s.pages) - 1
		s.pages[d] = append(s.pages[d], r)
		y += r.h
		if cur >= r.ids[0] && cur <= r.ids[len(r.ids)-1] {
			s.n = d
		}
	}
	s.ready = true
}

func (s *TocScreen) draw(a *App) {
	e := s.e
	a.page()
	a.backArrow()
	if !s.ready {
		if len(e.toc) < 3 && len(e.l.spine) > 3 { // no table of contents: infer it from the titles
			a.txt(a.atk(15), 201, 250, "Lecture des chapitres", a.t.average, 1)
			go func() {
				t := e.l.inferToc()
				a.tasks <- func() {
					if len(t) > len(e.toc) {
						e.toc = t
					}
					s.prepare(a)
					if a.top() == Screen(s) {
						a.show(menus)
					}
				}
			}()
			s.ready = true
			return
		}
		s.prepare(a)
	}
	if len(s.pages) == 0 {
		return
	}
	s.n = clamp(s.n, 0, len(s.pages)-1)
	cur := e.currentEntry(e.c, e.pageStart())
	goTo := func(i int) func() {
		return func() {
			e.countTime()
			t := &e.toc[i]
			e.jump(func() { e.goTo(t.chapter, e.entryPosition(t)) })
			e.panel = panelNone
			a.stack = a.stack[:len(a.stack)-1]
			a.show(page)
			e.record(a)
			e.prepare(a)
		}
	}
	y := top
	for _, r := range s.pages[s.n] {
		if r.nums {
			w := (width + 16) / 10
			for k, i := range r.ids {
				x := margin - 8 + w*float64(k)
				g := a.t.ink
				if i == cur {
					a.t.fill(rect(x, y+1.5, w, 29), g)
					g = a.t.paper
				}
				a.txt(a.atk(14.5), x+w/2, y+16, strconv.Itoa(parseNumber(e.toc[i].title)), g, 1)
				a.zone(x, y, w, r.h, goTo(i))
			}
		} else {
			i := r.ids[0]
			x := margin + 16*float64(min(e.toc[i].level, 3))
			p := a.lit(16)
			if e.toc[i].level == 0 {
				p = a.lit(17)
			}
			a.txt(p, x, y+20, p.truncate(e.toc[i].title, float32(u(margin+width-x))), a.t.ink, 0)
			if i == cur {
				a.rule(margin-10, y+10, 3, 20, a.t.ink)
			}
			a.zone(0, y, 402, r.h, goTo(i))
		}
		y += r.h
	}
	a.folio(s.n, len(s.pages), func() { s.swipe(a, 1) })
}

func (s *TocScreen) swipe(a *App, dir int) {
	if n := len(s.pages); n > 1 {
		s.n = (s.n + dir + n) % n
		a.show(page)
	}
}

// inferToc takes the first title of each file.
func (l *Book) inferToc() (r []entry) {
	for i := range l.spine {
		b, err := l.chapter(i, "")
		if err != nil {
			continue
		}
		for k := range b {
			if b[k].kind == title {
				r = append(r, entry{title: b[k].text(), chapter: i, start: b[k].start})
			}
		}
	}
	return r
}
