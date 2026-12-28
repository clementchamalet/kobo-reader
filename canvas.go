package main

import (
	"image"
	"image/color"
	"math"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/vector"

	_ "embed"
)

// Screen of the Clara BW. Designs are drawn 402 units wide: u() converts.
const (
	L = 1072
	H = 1448
)

func u(v float64) int { return int(v*L/402 + 0.5) }

// Palette: four grays are enough. Pure white paper and pure black ink give the highest contrast of the panel.
type palette struct{ paper, ink, average, faint uint8 }

var (
	day   = palette{255, 0, 85, 170}
	night = palette{0, 221, 170, 68}
)

// Canvas is the image of the screen, one byte of gray per pixel.
type Canvas struct {
	*image.Gray
	palette
}

func newCanvas(p palette) *Canvas {
	t := &Canvas{image.NewGray(image.Rect(0, 0, L, H)), p}
	t.fill(t.Rect, p.paper)
	return t
}

func (t *Canvas) fill(r image.Rectangle, g uint8) {
	r = r.Intersect(t.Rect)
	if r.Empty() {
		return
	}
	line := t.Pix[t.PixOffset(r.Min.X, r.Min.Y):][:r.Dx()]
	for i := range line {
		line[i] = g
	}
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		copy(t.Pix[t.PixOffset(r.Min.X, y):], line)
	}
}

func (t *Canvas) frame(r image.Rectangle, e int, g uint8) {
	t.fill(image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+e), g)
	t.fill(image.Rect(r.Min.X, r.Max.Y-e, r.Max.X, r.Max.Y), g)
	t.fill(image.Rect(r.Min.X, r.Min.Y, r.Min.X+e, r.Max.Y), g)
	t.fill(image.Rect(r.Max.X-e, r.Min.Y, r.Max.X, r.Max.Y), g)
}

// blit places a gray image; at night it is darkened so as not to dazzle.
func (t *Canvas) blit(img *image.Gray, x, y int, dark bool) {
	r := img.Rect.Sub(img.Rect.Min).Add(image.Pt(x, y)).Intersect(t.Rect)
	for yy := r.Min.Y; yy < r.Max.Y; yy++ {
		s := img.Pix[(yy-y)*img.Stride+(r.Min.X-x):][:r.Dx()]
		d := t.Pix[t.PixOffset(r.Min.X, yy):][:r.Dx()]
		if !dark {
			copy(d, s)
			continue
		}
		for i, v := range s {
			d[i] = uint8(int(v) * 184 / 255)
		}
	}
}

// --- Fonts

//go:embed data/regular.ttf
var ttfRegular []byte

//go:embed data/italic.ttf
var ttfItalic []byte

//go:embed data/bold.ttf
var ttfBold []byte

//go:embed data/bold-italic.ttf
var ttfBoldItalic []byte

//go:embed data/title.ttf
var ttfTitle []byte

//go:embed data/interface.ttf
var ttfInterface []byte

type glyph struct {
	hidden *image.Alpha
	dx, dy int
}

// Font: a typeface at one size. Glyphs, advances and kerning are computed once, then cached.
type Font struct {
	mu       sync.Mutex
	f        *sfnt.Font
	ppem     fixed.Int26_6
	buffer   sfnt.Buffer
	indexes  map[rune]sfnt.GlyphIndex
	advances map[sfnt.GlyphIndex]float32
	pairs    map[uint32]float32
	images   map[uint32]glyph
}

func openFont(b []byte, size float64) *Font {
	f, err := sfnt.Parse(b)
	if err != nil {
		panic(err)
	}
	return &Font{f: f, ppem: fixed.Int26_6(size*64 + 0.5), indexes: map[rune]sfnt.GlyphIndex{}, advances: map[sfnt.GlyphIndex]float32{},
		pairs: map[uint32]float32{}, images: map[uint32]glyph{}}
}

func (p *Font) indexOf(r rune) sfnt.GlyphIndex {
	g, ok := p.indexes[r]
	if !ok {
		g, _ = p.f.GlyphIndex(&p.buffer, r)
		if g == 0 {
			switch r { // equivalents for characters missing from the font
			case '\u202f', '\u2009', '\u200a', '\u00a0', '\u2002', '\u2003':
				g, _ = p.f.GlyphIndex(&p.buffer, ' ')
			case '\u2011', '\u2010':
				g, _ = p.f.GlyphIndex(&p.buffer, '-')
			case '\u02bc':
				g, _ = p.f.GlyphIndex(&p.buffer, '’')
			}
		}
		p.indexes[r] = g
	}
	return g
}

func (p *Font) advance(r rune, g sfnt.GlyphIndex) float32 {
	a, ok := p.advances[g]
	if !ok {
		v, _ := p.f.GlyphAdvance(&p.buffer, g, p.ppem, font.HintingNone)
		a = float32(v) / 64
		p.advances[g] = a
	}
	if r == '\u202f' || r == '\u2009' {
		return a * 0.75
	}
	return a
}

func (p *Font) kerning(a, b sfnt.GlyphIndex) float32 {
	if e := p.indexOf(' '); a == e || b == e { // some fonts pull the space closer to the digit that follows
		return 0
	}
	k := uint32(a)<<16 | uint32(b)
	v, ok := p.pairs[k]
	if !ok {
		if c, err := p.f.Kern(&p.buffer, a, b, p.ppem, font.HintingNone); err == nil {
			v = float32(c) / 64
		}
		p.pairs[k] = v
	}
	return v
}

func invisible(r rune) bool {
	return r == '\u00ad' || r == '\u200b' || r == '\ufeff' || r == '\u200d' || r == '\u2060'
}

// walk gives the position of each glyph and returns the total width.
func (p *Font) walk(s string, do func(g sfnt.GlyphIndex, x float32)) float32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var x float32
	var before sfnt.GlyphIndex
	for i, r := range s {
		if invisible(r) {
			continue
		}
		g := p.indexOf(r)
		if i > 0 && before != 0 {
			x += p.kerning(before, g)
		}
		if do != nil {
			do(g, x)
		}
		x += p.advance(r, g)
		before = g
	}
	return x
}

func (p *Font) width(s string) float32 { return p.walk(s, nil) }

// image renders a glyph at four possible positions within the pixel: spacing stays even at 300 ppi.
func (p *Font) image(g sfnt.GlyphIndex, q int) glyph {
	k := uint32(g)<<2 | uint32(q)
	if im, ok := p.images[k]; ok {
		return im
	}
	segs, err := p.f.LoadGlyph(&p.buffer, g, p.ppem, nil)
	if err != nil || len(segs) == 0 {
		p.images[k] = glyph{}
		return glyph{}
	}
	b := segs.Bounds()
	x0, y0 := b.Min.X.Floor()-1, b.Min.Y.Floor()-1
	w, h := b.Max.X.Ceil()-x0+2, b.Max.Y.Ceil()-y0+2
	rast := vector.NewRasterizer(w, h)
	dx, dy := float32(-x0)+float32(q)/4, float32(-y0)
	pt := func(v fixed.Point26_6) (float32, float32) { return float32(v.X)/64 + dx, float32(v.Y)/64 + dy }
	for _, s := range segs {
		ax, ay := pt(s.Args[0])
		switch s.Op {
		case sfnt.SegmentOpMoveTo:
			rast.ClosePath()
			rast.MoveTo(ax, ay)
		case sfnt.SegmentOpLineTo:
			rast.LineTo(ax, ay)
		case sfnt.SegmentOpQuadTo:
			bx, by := pt(s.Args[1])
			rast.QuadTo(ax, ay, bx, by)
		case sfnt.SegmentOpCubeTo:
			bx, by := pt(s.Args[1])
			cx, cy := pt(s.Args[2])
			rast.CubeTo(ax, ay, bx, by, cx, cy)
		}
	}
	rast.ClosePath()
	m := image.NewAlpha(image.Rect(0, 0, w, h))
	rast.Draw(m, m.Rect, image.NewUniform(color.Opaque), image.Point{})
	im := glyph{m, x0, y0}
	p.images[k] = im
	return im
}

// write draws s with its baseline at y and returns its width.
func (t *Canvas) write(p *Font, x float32, y int, s string, ink uint8) float32 {
	return p.walk(s, func(g sfnt.GlyphIndex, dx float32) {
		px := x + dx
		ix := int(px)
		q := int((px - float32(ix)) * 4)
		im := p.image(g, q)
		if im.hidden == nil {
			return
		}
		ox, oy := ix+im.dx, y+im.dy
		r := im.hidden.Rect.Add(image.Pt(ox, oy)).Intersect(t.Rect)
		for yy := r.Min.Y; yy < r.Max.Y; yy++ {
			s := im.hidden.Pix[(yy-oy)*im.hidden.Stride+(r.Min.X-ox):][:r.Dx()]
			d := t.Pix[t.PixOffset(r.Min.X, yy):][:r.Dx()]
			for i, a := range s {
				switch a {
				case 0:
				case 255:
					d[i] = ink
				default:
					v := uint32(d[i])*uint32(255-a) + uint32(ink)*uint32(a) + 128
					d[i] = uint8((v + v>>8) >> 8)
				}
			}
		}
	})
}

// truncate shortens s with "…" to fit in max pixels.
func (p *Font) truncate(s string, max float32) string {
	if p.width(s) <= max {
		return s
	}
	r := []rune(s)
	bottom, top := 0, len(r)
	for bottom < top {
		m := (bottom + top + 1) / 2
		if p.width(string(r[:m])+"…") <= max {
			bottom = m
		} else {
			top = m - 1
		}
	}
	for bottom > 0 && (r[bottom-1] == ' ' || r[bottom-1] == ',') {
		bottom--
	}
	return string(r[:bottom]) + "…"
}

// stroke draws a polyline with round ends; coordinates and thickness in design units.
func (t *Canvas) stroke(g uint8, e float64, ps []pt) {
	for i := 1; i < len(ps); i++ {
		a, b := ps[i-1], ps[i]
		t.paint(g, min(a.x, b.x)-e, min(a.y, b.y)-e, max(a.x, b.x)+e, max(a.y, b.y)+e, func(x, y float64) float64 {
			dx, dy := b.x-a.x, b.y-a.y
			k := clamp(((x-a.x)*dx+(y-a.y)*dy)/(dx*dx+dy*dy), 0, 1)
			return math.Hypot(x-a.x-k*dx, y-a.y-k*dy) - e/2
		})
	}
}

func (t *Canvas) circle(g uint8, e, cx, cy, r float64) {
	t.paint(g, cx-r-e, cy-r-e, cx+r+e, cy+r+e, func(x, y float64) float64 {
		return math.Abs(math.Hypot(x-cx, y-cy)-r) - e/2
	})
}

// paint fills the shape given by its signed distance, with a smooth edge.
func (t *Canvas) paint(g uint8, x0, y0, x1, y1 float64, dist func(x, y float64) float64) {
	const k = 402.0 / L
	for y := max(0, u(y0)); y < min(H, u(y1)); y++ {
		for x := max(0, u(x0)); x < min(L, u(x1)); x++ {
			a := clamp(0.5-dist((float64(x)+0.5)*k, (float64(y)+0.5)*k)/k, 0, 1)
			if a > 0 {
				p := &t.Pix[y*L+x]
				*p = uint8(float64(*p)*(1-a) + float64(g)*a + 0.5)
			}
		}
	}
}
