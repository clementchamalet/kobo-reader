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

// Écran de la Clara BW. Les maquettes sont dessinées sur 402 unités de large : u() convertit.
const (
	L = 1072
	H = 1448
)

func u(v float64) int { return int(v*L/402 + 0.5) }

// Palette : quatre gris suffisent. Papier blanc pur et encre noire pure donnent le contraste maximal du panneau.
type palette struct{ papier, encre, moyen, clair uint8 }

var (
	jour = palette{255, 0, 85, 170}
	nuit = palette{0, 221, 170, 68}
)

// Toile est l'image de l'écran, un octet de gris par pixel.
type Toile struct {
	*image.Gray
	palette
}

func nouvelleToile(p palette) *Toile {
	t := &Toile{image.NewGray(image.Rect(0, 0, L, H)), p}
	t.remplir(t.Rect, p.papier)
	return t
}

func (t *Toile) remplir(r image.Rectangle, g uint8) {
	r = r.Intersect(t.Rect)
	if r.Empty() {
		return
	}
	ligne := t.Pix[t.PixOffset(r.Min.X, r.Min.Y):][:r.Dx()]
	for i := range ligne {
		ligne[i] = g
	}
	for y := r.Min.Y + 1; y < r.Max.Y; y++ {
		copy(t.Pix[t.PixOffset(r.Min.X, y):], ligne)
	}
}

func (t *Toile) cadre(r image.Rectangle, e int, g uint8) {
	t.remplir(image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+e), g)
	t.remplir(image.Rect(r.Min.X, r.Max.Y-e, r.Max.X, r.Max.Y), g)
	t.remplir(image.Rect(r.Min.X, r.Min.Y, r.Min.X+e, r.Max.Y), g)
	t.remplir(image.Rect(r.Max.X-e, r.Min.Y, r.Max.X, r.Max.Y), g)
}

// coller pose une image grise ; la nuit elle est assombrie pour ne pas éblouir.
func (t *Toile) coller(img *image.Gray, x, y int, sombre bool) {
	r := img.Rect.Sub(img.Rect.Min).Add(image.Pt(x, y)).Intersect(t.Rect)
	for yy := r.Min.Y; yy < r.Max.Y; yy++ {
		s := img.Pix[(yy-y)*img.Stride+(r.Min.X-x):][:r.Dx()]
		d := t.Pix[t.PixOffset(r.Min.X, yy):][:r.Dx()]
		if !sombre {
			copy(d, s)
			continue
		}
		for i, v := range s {
			d[i] = uint8(int(v) * 184 / 255)
		}
	}
}

// --- Polices

//go:embed donnees/romain.ttf
var ttfRomain []byte

//go:embed donnees/italique.ttf
var ttfItalique []byte

//go:embed donnees/gras.ttf
var ttfGras []byte

//go:embed donnees/gras-italique.ttf
var ttfGrasItalique []byte

//go:embed donnees/titre.ttf
var ttfTitre []byte

//go:embed donnees/interface.ttf
var ttfInterface []byte

type glyphe struct {
	masque *image.Alpha
	dx, dy int
}

// Police : une fonte à une taille. Glyphes, avances et crénages sont calculés une fois puis gardés en mémoire.
type Police struct {
	mu      sync.Mutex
	f       *sfnt.Font
	ppem    fixed.Int26_6
	tampon  sfnt.Buffer
	indices map[rune]sfnt.GlyphIndex
	avances map[sfnt.GlyphIndex]float32
	paires  map[uint32]float32
	images  map[uint32]glyphe
}

func ouvrirPolice(b []byte, taille float64) *Police {
	f, err := sfnt.Parse(b)
	if err != nil {
		panic(err)
	}
	return &Police{f: f, ppem: fixed.Int26_6(taille*64 + 0.5), indices: map[rune]sfnt.GlyphIndex{}, avances: map[sfnt.GlyphIndex]float32{},
		paires: map[uint32]float32{}, images: map[uint32]glyphe{}}
}

func (p *Police) indice(r rune) sfnt.GlyphIndex {
	g, ok := p.indices[r]
	if !ok {
		g, _ = p.f.GlyphIndex(&p.tampon, r)
		if g == 0 {
			switch r { // équivalents pour les caractères absents de la fonte
			case '\u202f', '\u2009', '\u200a', '\u00a0', '\u2002', '\u2003':
				g, _ = p.f.GlyphIndex(&p.tampon, ' ')
			case '\u2011', '\u2010':
				g, _ = p.f.GlyphIndex(&p.tampon, '-')
			case '\u02bc':
				g, _ = p.f.GlyphIndex(&p.tampon, '’')
			}
		}
		p.indices[r] = g
	}
	return g
}

func (p *Police) avance(r rune, g sfnt.GlyphIndex) float32 {
	a, ok := p.avances[g]
	if !ok {
		v, _ := p.f.GlyphAdvance(&p.tampon, g, p.ppem, font.HintingNone)
		a = float32(v) / 64
		p.avances[g] = a
	}
	if r == '\u202f' || r == '\u2009' {
		return a * 0.75
	}
	return a
}

func (p *Police) crenage(a, b sfnt.GlyphIndex) float32 {
	if e := p.indice(' '); a == e || b == e { // certaines fontes rapprochent l'espace du chiffre qui suit
		return 0
	}
	k := uint32(a)<<16 | uint32(b)
	v, ok := p.paires[k]
	if !ok {
		if c, err := p.f.Kern(&p.tampon, a, b, p.ppem, font.HintingNone); err == nil {
			v = float32(c) / 64
		}
		p.paires[k] = v
	}
	return v
}

func invisible(r rune) bool {
	return r == '\u00ad' || r == '\u200b' || r == '\ufeff' || r == '\u200d' || r == '\u2060'
}

// parcourir donne la position de chaque glyphe et renvoie la largeur totale.
func (p *Police) parcourir(s string, faire func(g sfnt.GlyphIndex, x float32)) float32 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var x float32
	var avant sfnt.GlyphIndex
	for i, r := range s {
		if invisible(r) {
			continue
		}
		g := p.indice(r)
		if i > 0 && avant != 0 {
			x += p.crenage(avant, g)
		}
		if faire != nil {
			faire(g, x)
		}
		x += p.avance(r, g)
		avant = g
	}
	return x
}

func (p *Police) largeur(s string) float32 { return p.parcourir(s, nil) }

// image rend un glyphe avec quatre positions possibles au sein du pixel : l'espacement reste régulier à 300 ppp.
func (p *Police) image(g sfnt.GlyphIndex, q int) glyphe {
	k := uint32(g)<<2 | uint32(q)
	if im, ok := p.images[k]; ok {
		return im
	}
	segs, err := p.f.LoadGlyph(&p.tampon, g, p.ppem, nil)
	if err != nil || len(segs) == 0 {
		p.images[k] = glyphe{}
		return glyphe{}
	}
	b := segs.Bounds()
	x0, y0 := b.Min.X.Floor()-1, b.Min.Y.Floor()-1
	w, h := b.Max.X.Ceil()-x0+2, b.Max.Y.Ceil()-y0+2
	ras := vector.NewRasterizer(w, h)
	dx, dy := float32(-x0)+float32(q)/4, float32(-y0)
	pt := func(v fixed.Point26_6) (float32, float32) { return float32(v.X)/64 + dx, float32(v.Y)/64 + dy }
	for _, s := range segs {
		ax, ay := pt(s.Args[0])
		switch s.Op {
		case sfnt.SegmentOpMoveTo:
			ras.ClosePath()
			ras.MoveTo(ax, ay)
		case sfnt.SegmentOpLineTo:
			ras.LineTo(ax, ay)
		case sfnt.SegmentOpQuadTo:
			bx, by := pt(s.Args[1])
			ras.QuadTo(ax, ay, bx, by)
		case sfnt.SegmentOpCubeTo:
			bx, by := pt(s.Args[1])
			cx, cy := pt(s.Args[2])
			ras.CubeTo(ax, ay, bx, by, cx, cy)
		}
	}
	ras.ClosePath()
	m := image.NewAlpha(image.Rect(0, 0, w, h))
	ras.Draw(m, m.Rect, image.NewUniform(color.Opaque), image.Point{})
	im := glyphe{m, x0, y0}
	p.images[k] = im
	return im
}

// ecrire dessine s avec sa ligne de base en y et renvoie sa largeur.
func (t *Toile) ecrire(p *Police, x float32, y int, s string, encre uint8) float32 {
	return p.parcourir(s, func(g sfnt.GlyphIndex, dx float32) {
		px := x + dx
		ix := int(px)
		q := int((px - float32(ix)) * 4)
		im := p.image(g, q)
		if im.masque == nil {
			return
		}
		ox, oy := ix+im.dx, y+im.dy
		r := im.masque.Rect.Add(image.Pt(ox, oy)).Intersect(t.Rect)
		for yy := r.Min.Y; yy < r.Max.Y; yy++ {
			s := im.masque.Pix[(yy-oy)*im.masque.Stride+(r.Min.X-ox):][:r.Dx()]
			d := t.Pix[t.PixOffset(r.Min.X, yy):][:r.Dx()]
			for i, a := range s {
				switch a {
				case 0:
				case 255:
					d[i] = encre
				default:
					v := uint32(d[i])*uint32(255-a) + uint32(encre)*uint32(a) + 128
					d[i] = uint8((v + v>>8) >> 8)
				}
			}
		}
	})
}

// tronquer raccourcit s avec « … » pour tenir dans max pixels.
func (p *Police) tronquer(s string, max float32) string {
	if p.largeur(s) <= max {
		return s
	}
	r := []rune(s)
	bas, haut := 0, len(r)
	for bas < haut {
		m := (bas + haut + 1) / 2
		if p.largeur(string(r[:m])+"…") <= max {
			bas = m
		} else {
			haut = m - 1
		}
	}
	for bas > 0 && (r[bas-1] == ' ' || r[bas-1] == ',') {
		bas--
	}
	return string(r[:bas]) + "…"
}

// tracer dessine une ligne brisée à bouts ronds ; coordonnées et épaisseur en unités de maquette.
func (t *Toile) tracer(g uint8, e float64, ps []pt) {
	for i := 1; i < len(ps); i++ {
		a, b := ps[i-1], ps[i]
		t.peindre(g, min(a.x, b.x)-e, min(a.y, b.y)-e, max(a.x, b.x)+e, max(a.y, b.y)+e, func(x, y float64) float64 {
			dx, dy := b.x-a.x, b.y-a.y
			k := borne(((x-a.x)*dx+(y-a.y)*dy)/(dx*dx+dy*dy), 0, 1)
			return math.Hypot(x-a.x-k*dx, y-a.y-k*dy) - e/2
		})
	}
}

func (t *Toile) cercle(g uint8, e, cx, cy, r float64) {
	t.peindre(g, cx-r-e, cy-r-e, cx+r+e, cy+r+e, func(x, y float64) float64 {
		return math.Abs(math.Hypot(x-cx, y-cy)-r) - e/2
	})
}

// peindre remplit la forme donnée par sa distance signée, avec un bord lissé.
func (t *Toile) peindre(g uint8, x0, y0, x1, y1 float64, dist func(x, y float64) float64) {
	const k = 402.0 / L
	for y := max(0, u(y0)); y < min(H, u(y1)); y++ {
		for x := max(0, u(x0)); x < min(L, u(x1)); x++ {
			a := borne(0.5-dist((float64(x)+0.5)*k, (float64(y)+0.5)*k)/k, 0, 1)
			if a > 0 {
				p := &t.Pix[y*L+x]
				*p = uint8(float64(*p)*(1-a) + float64(g)*a + 0.5)
			}
		}
	}
}
