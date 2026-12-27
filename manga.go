package main

import (
	"archive/zip"
	"fmt"
	"image"
	"sync"
	"time"
)

// Manga : planches plein écran. Une double page se lit entière, puis moitié droite, puis moitié gauche.
type Manga struct {
	f       *Fiche
	s       *Suivi
	z       *zip.ReadCloser
	pages   []*zip.File
	i, d    int // planche, et vue dans la double page (0 entière, 1 droite, 2 gauche)
	menu    bool
	glisse  int
	dernier time.Time

	mu sync.Mutex
	pl map[int]*planches
}

type planches struct {
	pret chan struct{}
	n    int         // nombre de vues : une, ou trois pour une double page
	v    [3]*Toile   // faites à la demande
	g    *image.Gray // planche d'origine, gardée pour les deux moitiés
	mu   sync.Mutex
}

func (a *App) lireManga(f *Fiche, s *Suivi) {
	z, err := zip.OpenReader(a.b.ouvrable(f))
	var ps []*zip.File
	if err == nil {
		ps = pagesBD(&z.Reader)
	}
	if len(ps) == 0 {
		noter("bd", f.Chemin, err)
		a.dire("Ce volume ne s’ouvre pas")
		return
	}
	e := &Manga{f: f, s: s, z: z, pages: ps, glisse: -1, dernier: time.Now(), pl: map[int]*planches{}}
	if s.Etat != lu {
		if e.i = s.Pos; s.Pos == 0 && s.Pct > 0 && s.Fichier != "" { // hérité du logiciel Kobo
			e.i = int(s.Pct / 100 * float64(len(ps)))
		}
	}
	s.Fichier = ""
	e.i = borne(e.i, 0, len(ps)-1)
	s.Etat, s.Vu = enCours, time.Now().Unix()
	a.sale = true
	a.pile = append(a.pile, e)
	a.montrer(propre)
	e.preparer(a)
}

func (e *Manga) charger(i int) *planches {
	e.mu.Lock()
	p := e.pl[i]
	if p != nil {
		e.mu.Unlock()
		<-p.pret
		return p
	}
	p = &planches{pret: make(chan struct{})}
	e.pl[i] = p
	e.mu.Unlock()
	defer close(p.pret)
	im, err := lireZip(e.pages[i])
	if err != nil {
		noter("planche", i, err)
		p.n, p.v[0] = 1, nouvelleToile(jour)
		return p
	}
	g := enGris(im)
	p.n, p.v[0] = 1, cadrer(g)
	if g.Rect.Dx() > g.Rect.Dy() {
		p.n, p.g = 3, g
	}
	return p
}

func (p *planches) vue(d int) *Toile {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.v[d] == nil {
		w := p.g.Rect.Dx()
		if d == 1 {
			p.v[d] = cadrer(couperGris(p.g, w/2, w))
		} else {
			p.v[d] = cadrer(couperGris(p.g, 0, w/2))
		}
	}
	return p.v[d]
}

func couperGris(g *image.Gray, x0, x1 int) *image.Gray {
	return &image.Gray{Pix: g.Pix[x0:], Stride: g.Stride, Rect: image.Rect(0, 0, x1-x0, g.Rect.Dy())}
}

// cadrer agrandit la planche au maximum de l'écran, centrée sur blanc.
func cadrer(g *image.Gray) *Toile {
	w, h := g.Rect.Dx(), g.Rect.Dy()
	e := min(float64(L)/float64(w), float64(H)/float64(h))
	r := redimensionner(g, min(L, int(float64(w)*e+0.5)), min(H, int(float64(h)*e+0.5)))
	tramer(r)
	t := nouvelleToile(jour)
	t.coller(r, (L-r.Rect.Dx())/2, (H-r.Rect.Dy())/2, false)
	return t
}

func (e *Manga) preparer(_ *App) {
	i, d := e.i, e.d
	go func() {
		if p := e.charger(i); p.n > 1 && d < 2 { // la moitié suivante d'abord
			p.vue(d + 1)
		}
		for _, k := range []int{i + 1, i - 1, i + 2} {
			if k >= 0 && k < len(e.pages) {
				e.charger(k)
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

func (e *Manga) dessiner(a *App) {
	p := e.charger(e.i)
	e.d = borne(e.d, 0, p.n-1)
	copy(a.t.Pix, p.vue(e.d).Pix)
	if !e.menu {
		a.zone(0, 0, 402, 543, func() { e.tourner(a, 1) })
		a.zone(0, 0, 134, 543, func() { e.tourner(a, -1) })
		a.zone(134, 135, 134, 270, func() { e.menu = true; a.montrer(menus) })
		return
	}
	a.zone(0, 0, 402, 543, func() { e.menu = false; a.montrer(planche) })
	a.t.remplir(rect(0, 0, 402, 56), a.t.papier)
	a.trait(0, 54, 402, 2, a.t.encre)
	a.chevron(marge-1, 28, a.t.encre)
	a.zone(0, 0, 402, 56, func() {})
	a.zone(0, 0, 134, 56, a.accueil)
	y := a.feuille(90)
	i := e.i
	if e.glisse >= 0 {
		i = e.glisse
	}
	a.txt(a.atk(15), marge+largeur, y+26, fmt.Sprintf("%d / %d", i+1, len(e.pages)), a.t.encre, 2)
	n := float64(max(1, len(e.pages)-1))
	a.curseur(marge, y+60, largeur, float64(i)/n, func(f float64, fin bool) {
		e.glisse = int(f*n + 0.5)
		if fin {
			e.i, e.d, e.glisse = e.glisse, 0, -1
			e.noter(a)
			a.montrer(planche)
			e.preparer(a)
			return
		}
		a.montrer(vif)
	})
}

func (e *Manga) tourner(a *App, sens int) {
	e.s.Temps += int(min(time.Since(e.dernier), 2*time.Minute).Seconds())
	e.dernier = time.Now()
	n := e.charger(e.i).n
	m := planche
	switch {
	case e.d+sens >= 0 && e.d+sens < n:
		e.d += sens
	case e.i+sens < 0:
		return
	case e.i+sens >= len(e.pages):
		e.s.Etat, e.s.Fini, e.s.Pct = lu, time.Now().Unix(), 100
		a.sale = true
		a.pile[len(a.pile)-1] = &FicheLivre{f: e.f}
		e.z.Close()
		a.montrer(propre)
		return
	default:
		e.i += sens
		e.d = 0
		if sens < 0 {
			e.d = e.charger(e.i).n - 1
		}
	}
	if a.differer() {
		e.noter(a)
		return
	}
	if a.pages++; a.pages >= 6 { // les aplats noirs laissent des traces : nettoyage plus fréquent que pour du texte
		m = propre
	}
	a.retard = false
	a.montrer(m)
	e.noter(a)
	e.preparer(a)
}

func (e *Manga) noter(a *App) {
	e.s.Pos, e.s.Vu = e.i, time.Now().Unix()
	e.s.Pct = min(float64(e.i+1)/float64(len(e.pages))*100, 99)
	a.sale = true
}

func (e *Manga) balayer(a *App, sens int) {
	if e.menu {
		e.menu = false
		a.montrer(planche)
		return
	}
	e.tourner(a, sens)
}

func (e *Manga) fermer(a *App) { e.noter(a); e.z.Close(); a.enregistrer() }
