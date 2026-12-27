package main

import (
	"image"
	"math"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Texte : les réglages de lecture.
type Texte struct {
	Police     int     `json:"police"`     // 0 Literata, 1 Atkinson Hyperlegible
	Taille     float64 `json:"taille"`     // en unités de maquette ; 15 = 9,5 pt
	Interligne float64 `json:"interligne"` // multiple de la taille
	Marges     int     `json:"marges"`     // en millimètres
}

const demiPoint = 0.5 / 72 * 300 * 402 / L // en unités de maquette

var texteDefaut = Texte{0, 19 * demiPoint, 1.5, 7}

// jeu : les polices nécessaires pour un réglage donné.
type jeu struct {
	Texte
	corps   [4]*Police // romain, italique, gras, gras italique
	petit   *Police
	titres  *Police
	titre2  *Police
	marge   int
	haut    int // première ligne
	hauteur int // d'une ligne
	lignes  int
	espace  float32
	tiret   float32
	mots    map[motCle]*mesure
	mu      sync.Mutex
}

type motCle struct {
	texte string
	style style
}

// mesure d'un mot : gardée en mémoire, car un roman réutilise sans cesse les mêmes mots.
type mesure struct {
	l       float32
	cesures []int // en octets
	fait    bool
}

const (
	hautTexte = 26.0
	basTexte  = 500.0
)

func nouveauJeu(t Texte) *jeu {
	j := &jeu{Texte: t, mots: map[motCle]*mesure{}}
	px := t.Taille * L / 402
	src := [4][]byte{ttfRomain, ttfItalique, ttfGras, ttfGrasItalique}
	if t.Police == 1 {
		src = [4][]byte{ttfInterface, ttfInterface, ttfInterface, ttfInterface}
	}
	for i, b := range src {
		if i > 0 && t.Police == 1 {
			j.corps[i] = j.corps[0]
		} else {
			j.corps[i] = ouvrirPolice(b, px)
		}
	}
	j.petit = ouvrirPolice(src[0], px*0.66)
	j.titres = ouvrirPolice(ttfTitre, px*1.33)
	j.titre2 = ouvrirPolice(ttfTitre, px*1.12)
	j.marge = int(float64(t.Marges) * 300 / 25.4)
	j.hauteur = int(px*t.Interligne + 0.5)
	j.haut = u(hautTexte)
	j.lignes = u(basTexte-hautTexte) / j.hauteur
	j.espace, j.tiret = j.corps[0].largeur(" "), j.corps[0].largeur("-")
	return j
}

func (j *jeu) police(s style) *Police {
	if s&exposant != 0 {
		return j.petit
	}
	return j.corps[s&3]
}

func (j *jeu) mesurer(p *Police, t string, s style) *mesure {
	k := motCle{t, s}
	if m := j.mots[k]; m != nil {
		return m
	}
	m := &mesure{l: p.largeur(t)}
	j.mots[k] = m
	return m
}

// fragment : une suite de lettres de même style, placée sur une ligne.
type fragment struct {
	x     float32
	l     float32
	t     string
	p     *Police
	haut  int // décalage vertical (exposants)
	debut int
	lien  string
}

type ligne struct {
	base  int
	frags []fragment
	debut int
	fin   int
	src   int  // ligne de la note, pour la corriger
	gris  bool // tâche faite
}

type vignette struct {
	r   image.Rectangle
	nom string
}

// Page prête à dessiner. debut et fin sont des positions dans le chapitre.
type Page struct {
	lignes []ligne
	images []vignette
	filets []int
	debut  int
	fin    int
}

// piece : l'unité de coupure. colle = pas d'espace avant (changement de style au milieu d'un mot).
type piece struct {
	t     string
	s     style
	p     *Police
	l     float32
	debut int
	colle bool
	lien  string
}

// composer met un chapitre en pages.
func (j *jeu) composer(blocs []Bloc, taille func(string) image.Point) []Page {
	j.mu.Lock()
	defer j.mu.Unlock()
	haut := j.haut
	max := haut + j.lignes*j.hauteur
	var pages []Page
	var cour Page
	y := haut
	vide := func() bool { return len(cour.lignes)+len(cour.images)+len(cour.filets) == 0 }
	tourner := func(debut int) {
		if !vide() {
			cour.fin = debut
			pages = append(pages, cour)
		}
		cour, y = Page{debut: debut}, haut
	}
	for i := range blocs {
		b := &blocs[i]
		if b.saut {
			tourner(b.debut)
		}
		switch b.genre {
		case filet:
			if y+j.hauteur <= max && !vide() {
				cour.filets = append(cour.filets, y+j.hauteur/2)
				y += j.hauteur
			}
			continue
		case figure:
			t := taille(b.image)
			if t.X < 24 || t.Y < 24 {
				continue
			}
			large, hautMax := L-2*j.marge, j.lignes*j.hauteur
			e := math.Min(float64(large)/float64(t.X), float64(hautMax)/float64(t.Y))
			e = math.Min(e, 2)
			w, h := int(float64(t.X)*e), int(float64(t.Y)*e)
			if y+h > max {
				tourner(b.debut)
			}
			cour.images = append(cour.images, vignette{image.Rect((L-w)/2, y, (L-w)/2+w, y+h), b.image})
			y += (h + j.hauteur - 1) / j.hauteur * j.hauteur // le texte retombe sur la grille
			continue
		}
		lignes := j.couper(b)
		h, avant, apres := j.hauteur, 0, 0
		if b.genre == titre {
			h, avant, apres = j.hauteur, j.hauteur, j.hauteur
			if b.niveau <= 2 {
				h = j.hauteur * 5 / 4
			}
			if i > 0 && blocs[i-1].genre == titre {
				avant = 0
			}
			if i+1 < len(blocs) && blocs[i+1].genre == titre {
				apres = j.hauteur / 2
			}
			if b.note {
				avant, apres = j.hauteur*3/4, j.hauteur/4
			}
		}
		if vide() {
			avant = 0
		}
		besoin := avant + len(lignes)*h
		if b.genre == titre { // un titre ne reste jamais seul en bas de page
			besoin += apres + 2*j.hauteur
			if y+besoin > max && !vide() {
				tourner(b.debut)
				avant = 0
			}
		}
		y += avant
		for k := range lignes {
			reste := len(lignes) - k
			tient := (max - y) / h
			if tient < 1 || (b.genre == paragraphe && len(lignes) > 2 && !vide() &&
				(k == 0 && tient == 1 || reste == 2 && tient == 1)) { // ni veuve ni orpheline
				tourner(lignes[k].debut)
			}
			li := lignes[k]
			li.base = y + int(float64(h)*0.5+float64(j.hauteur)/j.Interligne*0.34)
			cour.lignes = append(cour.lignes, li)
			y += h
		}
		y += apres
		if b.respire && y > haut {
			if b.note {
				y += j.hauteur / 2
			} else {
				y += j.hauteur
			}
		}
		if b.genre == titre && !b.note { // retour sur la grille de lignes
			y = haut + (y-haut+j.hauteur-1)/j.hauteur*j.hauteur
		}
	}
	fin := 0
	if n := len(blocs); n > 0 {
		fin = blocs[n-1].debut + utf8.RuneCountInString(blocs[n-1].texte()) + 1
	}
	if !vide() || len(pages) == 0 {
		cour.fin = fin
		pages = append(pages, cour)
	}
	pages[0].debut = 0
	pages[len(pages)-1].fin = fin
	return pages
}

func (j *jeu) pieces(b *Bloc) []piece {
	var res []piece
	pos := b.debut
	colle := true
	for _, m := range b.morceaux {
		p := j.police(m.style)
		if b.genre == titre && m.style&exposant == 0 {
			p = j.titre2
			if b.niveau <= 3 {
				p = j.titres
			}
		}
		t := m.texte
		for len(t) > 0 {
			if t[0] == ' ' {
				colle, t = false, t[1:]
				pos++
				continue
			}
			n := strings.IndexByte(t, ' ')
			if n < 0 {
				n = len(t)
			}
			mot := t[:n]
			var l float32
			if b.genre == titre {
				l = p.largeur(mot)
			} else {
				l = j.mesurer(p, mot, m.style).l
			}
			res = append(res, piece{mot, m.style, p, l, pos, colle, m.lien})
			pos += utf8.RuneCountInString(mot)
			t, colle = t[n:], true
		}
	}
	return res
}

// couperMot cherche la plus longue moitié gauche qui tient dans place.
func (j *jeu) couperMot(c piece, place float32) (int, float32) {
	m := j.mesurer(c.p, c.t, c.s)
	if !m.fait {
		m.fait = true
		deb := 0
		for deb < len(c.t) {
			r, n := utf8.DecodeRuneInString(c.t[deb:])
			if !unicode.IsLetter(r) { // on saute guillemets et apostrophes, et on coupe après un trait d'union
				deb += n
				if (r == '-' || r == '—' || r == '–') && deb > 2 && deb < len(c.t)-2 {
					m.cesures = append(m.cesures, deb)
				}
				continue
			}
			fin := deb
			for fin < len(c.t) {
				r, n := utf8.DecodeRuneInString(c.t[fin:])
				if !unicode.IsLetter(r) {
					break
				}
				fin += n
			}
			for _, k := range cesureFR.points(c.t[deb:fin]) {
				o := deb
				for ; k > 0; k-- {
					_, n := utf8.DecodeRuneInString(c.t[o:])
					o += n
				}
				m.cesures = append(m.cesures, o)
			}
			deb = fin
		}
	}
	for i := len(m.cesures) - 1; i >= 0; i-- {
		o := m.cesures[i]
		l := c.p.largeur(c.t[:o])
		if !strings.HasSuffix(c.t[:o], "-") {
			l += j.tiret
		}
		if l <= place {
			return o, l
		}
	}
	return 0, 0
}

func (j *jeu) couper(b *Bloc) []ligne {
	ps := j.pieces(b)
	x0 := float32(j.marge) + float32(b.cite)*float32(u(18))
	xPuce := x0 + float32(b.retrait*u(18))
	x0 = xPuce
	if b.puce != "" {
		x0 += max(float32(u(18)), j.corps[0].largeur(b.puce+" "))
	}
	droiteX := float32(L-j.marge) - float32(b.cite)*float32(u(18))
	esp := j.espace
	if b.genre == titre {
		esp *= 1.3
	}
	var res []ligne
	i := 0
	cesuresSuite := 0
	for i < len(ps) {
		debX := x0
		if len(res) == 0 && b.alinea {
			debX += float32(u(18))
		}
		place := droiteX - debX
		var l float32
		k, blancs := i, 0
		var reste *piece
		coupe := false
		for k < len(ps) {
			// un mot est une suite de pièces collées
			fin, lm := k+1, ps[k].l
			for fin < len(ps) && ps[fin].colle {
				lm += ps[fin].l
				fin++
			}
			e := esp
			if k == i {
				e = 0
			}
			// les espaces peuvent se resserrer d'un huitième pour garder un mot de plus
			serre := float32(0)
			if b.align == justifie && b.genre == paragraphe {
				serre = float32(blancs+1) * esp / 8
			}
			if l+e+lm <= place+serre {
				l += e + lm
				if k != i {
					blancs++
				}
				k = fin
				continue
			}
			// césure : seulement si la ligne serait trop lâche, et jamais trois de suite
			lache := blancs == 0 || b.align == justifie && (place-l)/float32(max(blancs, 1)) > esp*0.6
			if b.genre == paragraphe && fin == k+1 && lache && cesuresSuite < 2 {
				if o, lo := j.couperMot(ps[k], place-l-e); o > 0 {
					c := ps[k]
					g, d := c, c
					g.t = c.t[:o]
					if !strings.HasSuffix(g.t, "-") {
						g.t += "-"
					}
					g.l = lo
					d.t, d.colle = c.t[o:], false
					d.debut += utf8.RuneCountInString(c.t[:o])
					d.l = c.p.largeur(d.t)
					ps[k] = g
					reste = &d
					l += e + lo
					if k != i {
						blancs++
					}
					k, coupe = k+1, true
					break
				}
			}
			if k == i { // mot plus long que la ligne : on coupe où l'on peut
				c := ps[k]
				o := 0
				for n := range c.t {
					if n > 0 && c.p.largeur(c.t[:n]) > place {
						break
					}
					o = n
				}
				if o > 0 {
					d := c
					d.t, d.colle, d.debut = c.t[o:], false, c.debut+utf8.RuneCountInString(c.t[:o])
					d.l = c.p.largeur(d.t)
					ps[k].t, ps[k].l = c.t[:o], c.p.largeur(c.t[:o])
					reste = &d
				}
				l, k = ps[k].l, k+1
			}
			break
		}
		if coupe {
			cesuresSuite++
		} else {
			cesuresSuite = 0
		}
		derniere := k >= len(ps) && reste == nil
		ecart := esp
		x := debX
		switch {
		case b.align == centre:
			x = x0 + (droiteX-x0-l)/2
		case b.align == droite:
			x = droiteX - l
		case b.align == justifie && b.genre == paragraphe && blancs > 0 && (!derniere || l > place):
			ecart += (place - l) / float32(blancs)
		}
		li := ligne{debut: ps[i].debut, src: b.src, gris: b.puce == "☑"}
		for n := i; n < k; n++ {
			c := &ps[n]
			if n > i && !c.colle {
				x += ecart
			}
			dy := 0
			if c.s&exposant != 0 {
				dy = -int(j.Taille * L / 402 * 0.32)
			}
			li.frags = append(li.frags, fragment{x, c.l, c.t, c.p, dy, c.debut, c.lien})
			x += c.l
			li.fin = c.debut + utf8.RuneCountInString(strings.TrimSuffix(c.t, "-"))
		}
		if len(res) == 0 && b.puce != "" {
			li.frags = append(li.frags, fragment{x: xPuce, t: b.puce, p: j.corps[0], debut: li.debut})
		}
		res = append(res, li)
		i = k
		if reste != nil {
			i = k - 1
			ps[i] = *reste
		}
	}
	return res
}

// pageDe renvoie l'indice de la page qui contient la position.
func pageDe(ps []Page, pos int) int {
	bas, haut := 0, len(ps)-1
	for bas < haut {
		m := (bas + haut + 1) / 2
		if ps[m].debut <= pos {
			bas = m
		} else {
			haut = m - 1
		}
	}
	return bas
}
