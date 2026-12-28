package main

import (
	"archive/zip"
	"fmt"
	"image"
	"sync"
	"time"
)

// Manga: full-screen pages. A double page is read whole, then right half, then left half.
type Manga struct {
	f       *Record
	s       *Progress
	z       *zip.ReadCloser
	pages   []*zip.File
	i, d    int // page image, and view within the double page (0 whole, 1 right, 2 left)
	menu    bool
	dragPos int
	last    time.Time

	mu sync.Mutex
	pl map[int]*pageImages
}

type pageImages struct {
	ready chan struct{}
	n     int         // number of views: one, or three for a double page
	v     [3]*Canvas  // made on demand
	g     *image.Gray // original page image, kept for the two halves
	mu    sync.Mutex
}

func (a *App) readManga(f *Record, s *Progress) {
	z, err := zip.OpenReader(a.b.openPath(f))
	var ps []*zip.File
	if err == nil {
		ps = comicPages(&z.Reader)
	}
	if len(ps) == 0 {
		logln("comic", f.Path, err)
		a.say("Ce volume ne s’ouvre pas")
		return
	}
	e := &Manga{f: f, s: s, z: z, pages: ps, dragPos: -1, last: time.Now(), pl: map[int]*pageImages{}}
	if s.State != finished {
		if e.i = s.Pos; s.Pos == 0 && s.Pct > 0 && s.File != "" { // inherited from the Kobo software
			e.i = int(s.Pct / 100 * float64(len(ps)))
		}
	}
	s.File = ""
	e.i = clamp(e.i, 0, len(ps)-1)
	s.State, s.Seen = inProgress, time.Now().Unix()
	a.dirty = true
	a.stack = append(a.stack, e)
	a.show(clean)
	e.prepare(a)
}

func (e *Manga) load(i int) *pageImages {
	e.mu.Lock()
	p := e.pl[i]
	if p != nil {
		e.mu.Unlock()
		<-p.ready
		return p
	}
	p = &pageImages{ready: make(chan struct{})}
	e.pl[i] = p
	e.mu.Unlock()
	defer close(p.ready)
	im, err := readZip(e.pages[i])
	if err != nil {
		logln("page image", i, err)
		p.n, p.v[0] = 1, newCanvas(day)
		return p
	}
	g := toGray(im)
	p.n, p.v[0] = 1, fitPage(g)
	if g.Rect.Dx() > g.Rect.Dy() {
		p.n, p.g = 3, g
	}
	return p
}

func (p *pageImages) view(d int) *Canvas {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.v[d] == nil {
		w := p.g.Rect.Dx()
		if d == 1 {
			p.v[d] = fitPage(cropGray(p.g, w/2, w))
		} else {
			p.v[d] = fitPage(cropGray(p.g, 0, w/2))
		}
	}
	return p.v[d]
}

func cropGray(g *image.Gray, x0, x1 int) *image.Gray {
	return &image.Gray{Pix: g.Pix[x0:], Stride: g.Stride, Rect: image.Rect(0, 0, x1-x0, g.Rect.Dy())}
}

// fitPage enlarges the page image as much as the screen allows, centered on white.
func fitPage(g *image.Gray) *Canvas {
	w, h := g.Rect.Dx(), g.Rect.Dy()
	e := min(float64(L)/float64(w), float64(H)/float64(h))
	r := resize(g, min(L, int(float64(w)*e+0.5)), min(H, int(float64(h)*e+0.5)))
	dither(r)
	t := newCanvas(day)
	t.blit(r, (L-r.Rect.Dx())/2, (H-r.Rect.Dy())/2, false)
	return t
}

func (e *Manga) prepare(_ *App) {
	i, d := e.i, e.d
	go func() {
		if p := e.load(i); p.n > 1 && d < 2 { // the next half first
			p.view(d + 1)
		}
		for _, k := range []int{i + 1, i - 1, i + 2} {
			if k >= 0 && k < len(e.pages) {
				e.load(k)
			}
		}
		e.mu.Lock()
		for k := range e.pl {
			if k < i-1 || k > i+2 {
				delete(e.pl, k)
			}
		}
		e.mu.Unlock()
	}()
}

func (e *Manga) draw(a *App) {
	p := e.load(e.i)
	e.d = clamp(e.d, 0, p.n-1)
	copy(a.t.Pix, p.view(e.d).Pix)
	if !e.menu {
		a.zone(0, 0, 402, 543, func() { e.turn(a, 1) })
		a.zone(0, 0, 134, 543, func() { e.turn(a, -1) })
		a.zone(134, 135, 134, 270, func() { e.menu = true; a.show(menus) })
		return
	}
	a.zone(0, 0, 402, 543, func() { e.menu = false; a.show(pageImage) })
	a.t.fill(rect(0, 0, 402, 56), a.t.paper)
	a.rule(0, 54, 402, 2, a.t.ink)
	a.chevron(margin-1, 28, a.t.ink)
	a.zone(0, 0, 402, 56, func() {})
	a.zone(0, 0, 134, 56, a.home)
	y := a.sheet(90)
	i := e.i
	if e.dragPos >= 0 {
		i = e.dragPos
	}
	a.txt(a.atk(15), margin+width, y+26, fmt.Sprintf("%d / %d", i+1, len(e.pages)), a.t.ink, 2)
	n := float64(max(1, len(e.pages)-1))
	a.slider(margin, y+60, width, float64(i)/n, func(f float64, end bool) {
		e.dragPos = int(f*n + 0.5)
		if end {
			e.i, e.d, e.dragPos = e.dragPos, 0, -1
			e.record(a)
			a.show(pageImage)
			e.prepare(a)
			return
		}
		a.show(fast)
	})
}

func (e *Manga) turn(a *App, dir int) {
	e.s.ReadTime += int(min(time.Since(e.last), 2*time.Minute).Seconds())
	e.last = time.Now()
	n := e.load(e.i).n
	m := pageImage
	switch {
	case e.d+dir >= 0 && e.d+dir < n:
		e.d += dir
	case e.i+dir < 0:
		return
	case e.i+dir >= len(e.pages):
		e.s.State, e.s.Finished, e.s.Pct = finished, time.Now().Unix(), 100
		a.dirty = true
		a.stack[len(a.stack)-1] = &BookScreen{f: e.f}
		e.z.Close()
		a.show(clean)
		return
	default:
		e.i += dir
		e.d = 0
		if dir < 0 {
			e.d = e.load(e.i).n - 1
		}
	}
	if a.postpone() {
		e.record(a)
		return
	}
	if a.pages++; a.pages >= 6 { // solid blacks leave ghosts: clean more often than for text
		m = clean
	}
	a.behind = false
	a.show(m)
	e.record(a)
	e.prepare(a)
}

func (e *Manga) record(a *App) {
	e.s.Pos, e.s.Seen = e.i, time.Now().Unix()
	e.s.Pct = min(float64(e.i+1)/float64(len(e.pages))*100, 99)
	a.dirty = true
}

func (e *Manga) swipe(a *App, dir int) {
	if e.menu {
		e.menu = false
		a.show(pageImage)
		return
	}
	e.turn(a, dir)
}

func (e *Manga) close(a *App) { e.record(a); e.z.Close(); a.save() }
