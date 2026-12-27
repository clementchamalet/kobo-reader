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
	panAucun = iota
	panMenu
	panTexte
	panLumiere
	panPassage
	panDefinition
	panNote
)

// chap : un chapitre lu et mis en pages. pret se ferme quand tout est disponible.
type chap struct {
	pret  chan struct{}
	blocs []Bloc
	pages []Page
	plat  []rune // texte où chaque position désigne un caractère
}

type cle struct{ c, p int }

type vue struct {
	pret chan struct{}
	t    *Toile
}

type Lecture struct {
	f       *Fiche
	s       *Suivi
	l       *Livre
	c, p    int
	panneau int
	sel     *Passage
	trait   bool   // le doigt souligne
	ancre   [2]int // premier mot touché
	trace   [2]int // étendue suivie par le doigt
	mot     string
	defin   []string
	defPage int
	glisse  float64 // position du curseur pendant qu'on le tient, sinon < 0
	dernier time.Time

	mentions []mention // le mot défini, ailleurs
	note     []ligne   // note de bas de page affichée
	notePage int
	origine  *cle // d'où l'on a sauté : chapitre et position
	tournees int  // pages tournées depuis
	fini     bool // la dernière page est affichée

	mu     sync.Mutex
	chaps  map[int]*chap
	vues   map[cle]*vue
	libres []*Toile
	gen    int
	vise   cle // page à l'écran ou sur le point de l'être : jamais recyclée
	j      *jeu
	pal    palette
	sombre bool
	marq   map[int][][2]int
	toc    []entree
}

func (a *App) lire(f *Fiche) { a.lireVers(f, nil) }

func (a *App) lireA(f *Fiche, p *Passage) { a.lireVers(f, p) }

func (a *App) lireVers(f *Fiche, p *Passage) {
	s := a.b.suivi(f.Chemin)
	if e := a.ouvert(f); e != nil && p != nil { // le livre est déjà ouvert dessous
		if p.Debut < 0 {
			e.situer(p)
		}
		e.compter()
		e.panneau = panAucun
		e.sauter(func() { e.aller(p.Chap, max(p.Debut, 0)) })
		a.montrer(page)
		e.noter(a)
		e.preparer(a)
		return
	}
	a.toutFermer()
	if f.manga() {
		a.lireManga(f, s)
		return
	}
	l, err := ouvrirLivre(a.b.ouvrable(f))
	if err != nil {
		noter("ouverture", f.Chemin, err)
		a.dire("Ce livre ne s’ouvre pas")
		return
	}
	e := &Lecture{f: f, s: s, l: l, glisse: -1, dernier: time.Now(), chaps: map[int]*chap{}, vues: map[cle]*vue{}, toc: l.sommaireBrut}
	e.regler(a)
	chapitre, pos := borne(s.Chap, 0, len(l.epine)-1), s.Pos
	if s.Fichier != "" { // position héritée du logiciel Kobo
		chapitre, pos = e.heritage(s)
		s.Fichier = ""
	}
	if s.Etat == lu {
		chapitre, pos = 0, 0
	}
	if p == nil && (s.Etat == lu || s.Debut == 0 && s.Pct == 0) {
		s.Debut = time.Now().Unix()
	}
	if p != nil {
		if s.Etat == enCours && s.Chap+s.Pos > 0 {
			e.origine = &cle{chapitre, pos}
		}
		if p.Debut < 0 {
			e.situer(p)
		}
		chapitre, pos = p.Chap, max(p.Debut, 0)
	} else {
		s.Etat = enCours
	}
	s.Vu = time.Now().Unix()
	a.sale = true
	e.aller(chapitre, pos)
	e.arriver()
	e.situerTous(a)
	a.pile = append(a.pile, e)
	a.montrer(page)
	e.preparer(a)
}

// regler reprend les réglages de texte et de couleurs ; les pages déjà dessinées sont oubliées.
func (e *Lecture) regler(a *App) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.j != a.j {
		e.chaps = map[int]*chap{}
	}
	e.j, e.pal, e.sombre = a.j, a.t.palette, a.nuitOn
	e.vues = map[cle]*vue{}
	e.gen++
	e.marq = map[int][][2]int{}
	for _, p := range a.b.passages {
		if p.Livre == e.f.Chemin && p.Debut >= 0 {
			e.marq[p.Chap] = append(e.marq[p.Chap], [2]int{p.Debut, p.Fin})
		}
	}
}

func (e *Lecture) oublier() {
	e.mu.Lock()
	e.vues = map[cle]*vue{}
	e.gen++
	e.pal = palette{}
	e.mu.Unlock()
}

func (e *Lecture) chapitre(i int) *chap {
	e.mu.Lock()
	c := e.chaps[i]
	if c != nil {
		e.mu.Unlock()
		<-c.pret
		return c
	}
	c = &chap{pret: make(chan struct{})}
	e.chaps[i] = c
	j := e.j
	e.mu.Unlock()
	defer close(c.pret)
	b, err := e.l.chapitre(i, "")
	if err != nil {
		noter("chapitre", i, err)
	}
	c.blocs = b
	c.pages = j.composer(b, e.l.tailleImage)
	c.plat = aplatir(b, c.pages[len(c.pages)-1].fin)
	return c
}

func aplatir(bs []Bloc, n int) []rune {
	r := make([]rune, n)
	for i := range r {
		r[i] = '\n'
	}
	for i := range bs {
		p := bs[i].debut
		for _, m := range bs[i].morceaux {
			for _, x := range m.texte {
				if p < n {
					r[p] = x
				}
				p++
			}
		}
	}
	return r
}

func (e *Lecture) aller(c, pos int) {
	e.c = borne(c, 0, len(e.l.epine)-1)
	e.p = pageDe(e.chapitre(e.c).pages, pos)
}

func (e *Lecture) voisin(k cle, sens int) (cle, bool) {
	k.p += sens
	if k.p >= 0 && k.p < len(e.chapitre(k.c).pages) {
		return k, true
	}
	k.c += sens
	if k.c < 0 || k.c >= len(e.l.epine) {
		return k, false
	}
	k.p = 0
	if sens < 0 {
		k.p = len(e.chapitre(k.c).pages) - 1
	}
	return k, true
}

// dessinee garantit que la page est prête, en la dessinant ici ou en attendant celui qui la dessine.
func (e *Lecture) dessinee(k cle) {
	e.mu.Lock()
	if v := e.vues[k]; v != nil {
		e.mu.Unlock()
		<-v.pret
		return
	}
	v := &vue{pret: make(chan struct{})}
	e.vues[k] = v
	var t *Toile
	if n := len(e.libres); n > 0 {
		t, e.libres = e.libres[n-1], e.libres[:n-1]
	} else {
		t = &Toile{Gray: image.NewGray(image.Rect(0, 0, L, H))}
	}
	t.palette = e.pal
	marques, j := e.marq[k.c], e.j
	e.mu.Unlock()
	e.rendre(t, j, k, marques)
	v.t = t
	close(v.pret)
}

// preparer dessine d'avance la page suivante puis la précédente.
func (e *Lecture) preparer(a *App) {
	e.mu.Lock()
	gen := e.gen
	e.mu.Unlock()
	k := cle{e.c, e.p}
	go func() {
		garder := map[cle]bool{k: true}
		for _, sens := range []int{1, -1} {
			v, ok := e.voisin(k, sens)
			if !ok {
				continue
			}
			e.mu.Lock()
			perime := e.gen != gen
			e.mu.Unlock()
			if perime {
				return
			}
			e.dessinee(v)
			garder[v] = true
		}
		if w, ok := e.voisin(k, 1); ok { // et le chapitre d'après, s'il approche
			e.voisin(w, 1)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.gen != gen {
			return
		}
		for c, v := range e.vues {
			if garder[c] || c == e.vise {
				continue
			}
			select {
			case <-v.pret:
				delete(e.vues, c)
				if len(e.libres) < 3 {
					e.libres = append(e.libres, v.t)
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

func (e *Lecture) pct(c, pos int) float64 {
	var avant int64
	for i := 0; i < c; i++ {
		avant += e.l.poids[i]
	}
	ch := e.chapitre(c)
	part := float64(pos) / float64(max(1, len(ch.plat)))
	return (float64(avant) + part*float64(e.l.poids[c])) / float64(e.l.total) * 100
}

func (e *Lecture) positionPct(p float64) (int, float64) {
	v := int64(p / 100 * float64(e.l.total))
	for i, w := range e.l.poids {
		if v < w || i == len(e.l.poids)-1 {
			return i, borne(float64(v)/float64(w), 0, 1)
		}
		v -= w
	}
	return 0, 0
}

func (e *Lecture) allerPct(p float64) {
	c, part := e.positionPct(p)
	e.aller(c, int(part*float64(len(e.chapitre(c).plat))))
}

// heritage retrouve « fichier.html#point(/1/4/174/2:0) » du logiciel Kobo, à défaut son pourcentage.
func (e *Lecture) heritage(s *Suivi) (int, int) {
	nom, point, _ := strings.Cut(s.Fichier, "#")
	for i, n := range e.l.epine {
		if n != nom && !strings.HasSuffix(n, "/"+nom) && !strings.HasSuffix(nom, "/"+n) {
			continue
		}
		point, ok := strings.CutPrefix(point, "point(")
		if !ok {
			return i, 0
		}
		point, _, _ = strings.Cut(point, ":")
		b, err := e.l.chapitre(i, point)
		if err != nil {
			break
		}
		for k := range b {
			for _, x := range b[k].ancres {
				if x == ancreRepere {
					return i, b[k].debut
				}
			}
		}
		return i, 0
	}
	c, part := e.positionPct(s.Pct)
	return c, int(part * float64(len(e.chapitre(c).plat)))
}

// --- Dessin d'une page

func (e *Lecture) rendre(t *Toile, j *jeu, k cle, marques [][2]int) {
	t.remplir(t.Rect, t.papier)
	pages := e.chapitre(k.c).pages
	if k.p >= len(pages) {
		return
	}
	pg := &pages[k.p]
	for _, m := range marques {
		souligner(t, pg, m[0], m[1])
	}
	for i := range pg.lignes {
		li := &pg.lignes[i]
		for n := range li.frags {
			f := &li.frags[n]
			t.ecrire(f.p, f.x, li.base+f.haut, f.t, t.encre)
		}
	}
	for _, y := range pg.filets {
		t.remplir(image.Rect(L/2-u(20), y, L/2+u(20), y+2), t.moyen)
	}
	for _, v := range pg.images {
		im, err := e.l.lireImage(v.nom)
		if err != nil {
			continue
		}
		g := redimensionner(enGris(im), v.r.Dx(), v.r.Dy())
		tramer(g)
		t.coller(g, v.r.Min.X, v.r.Min.Y, e.sombre)
	}
}

// pied : le livre et l'avancement ; après un saut, de quoi revenir. Le pourcentage touché devient le temps avant la fin du chapitre.
func (e *Lecture) pied(a *App) {
	p, t, j := piedPolice(), a.t, e.j
	y := u(524) + int(p.ppem)*35/6400
	pos := e.debutPage()
	av := pct(e.pct(e.c, pos))
	if e.c == len(e.l.epine)-1 && e.p == len(e.chapitre(e.c).pages)-1 {
		av = pct(100)
	}
	if a.b.etat.Reste {
		av = e.reste(a)
	}
	l := p.largeur(av)
	t.ecrire(p, float32(L-j.marge)-l, y, av, t.moyen)
	if e.panneau == panAucun {
		a.zone(334, 507, 68, 36, func() { a.b.etat.Reste = !a.b.etat.Reste; a.sale = true; a.montrer(menus) })
	}
	if e.origine == nil {
		t.ecrire(p, float32(j.marge), y, p.tronquer(e.f.Titre, float32(L-2*j.marge)-l-60), t.moyen)
		return
	}
	x := float64(j.marge) * 402 / L
	a.ligneIcone(t.encre, 1.4, pt{x + 6, 518}, pt{x + 1, 523.5}, pt{x + 6, 529})
	t.ecrire(p, float32(j.marge+u(13)), y, "Revenir à "+pct(e.pct(e.origine.c, e.origine.p)), t.encre)
	if e.panneau == panAucun {
		a.zone(0, 503, 150, 40, func() {
			e.compter()
			o := *e.origine
			e.origine = nil
			e.aller(o.c, o.p)
			a.montrer(page)
			e.noter(a)
			e.preparer(a)
		})
	}
}

// sauter retient l'endroit que l'on quitte ; plusieurs sauts de suite ramènent au premier.
func (e *Lecture) sauter(f func()) {
	if e.origine == nil {
		e.origine = &cle{e.c, e.debutPage()}
	}
	e.tournees = 0
	f()
	e.arriver()
}

// arriver : revenu à la page de départ, il n'y a plus rien à proposer.
func (e *Lecture) arriver() {
	if o := e.origine; o != nil && o.c == e.c && pageDe(e.chapitre(e.c).pages, o.p) == e.p {
		e.origine = nil
	}
}

const vitesseDefaut = 20.0 // caractères par seconde, avant d'avoir mesuré

// reste estime le temps avant l'entrée suivante du sommaire, à la vitesse mesurée sur les pages précédentes.
func (e *Lecture) reste(a *App) string {
	pos := e.debutPage()
	ch := e.chapitre(e.c)
	quoi := "du chapitre"
	fin, dans := len(ch.plat), e.c
	suivante := false
	for i := range e.toc {
		t := &e.toc[i]
		if t.chapitre < e.c || suivante && t.chapitre > dans {
			continue
		}
		p := 0
		if t.chapitre == e.c {
			if p = e.positionEntree(t); p <= pos {
				continue
			}
		}
		if !suivante || t.chapitre < dans || p < fin {
			fin, dans, suivante = p, t.chapitre, true
		}
	}
	n := float64(fin - pos)
	if !suivante {
		dans = len(e.l.epine)
		if len(e.toc) == 0 {
			quoi = "du livre"
		}
	}
	if dans > e.c { // les fichiers entre les deux, à proportion de leur poids
		n = float64(len(ch.plat) - pos)
		for i := e.c + 1; i < dans; i++ {
			n += float64(e.l.poids[i]) * float64(len(ch.plat)) / float64(e.l.poids[e.c])
		}
	}
	v := a.b.etat.Vitesse
	if v == 0 {
		v = vitesseDefaut
	}
	m := int(n/v/60 + 0.5)
	if m < 1 {
		return "Moins d’une minute avant la fin " + quoi
	}
	return duree(m*60) + " avant la fin " + quoi
}

// chronometrer tient à jour la vitesse de lecture, sans compter les pages feuilletées ni celles où l'on s'est arrêté.
func (e *Lecture) chronometrer(a *App) {
	pg := &e.chapitre(e.c).pages[e.p]
	n, d := float64(pg.fin-pg.debut), time.Since(e.dernier).Seconds()
	if n < 250 || d < 4 || n/d > 70 || n/d < 5 {
		return
	}
	v := &a.b.etat.Vitesse
	if *v == 0 {
		*v = n / d
	} else {
		*v += (n/d - *v) / 20
	}
}

var piedPolice = sync.OnceValue(func() *Police { return ouvrirPolice(ttfInterface, 13.0*L/402) })

func (f *fragment) xDe(pos int) float32 {
	n := pos - f.debut
	if n <= 0 {
		return f.x
	}
	for i := range f.t {
		if n == 0 {
			return f.x + f.p.largeur(f.t[:i])
		}
		n--
	}
	return f.x + f.l
}

func souligner(t *Toile, pg *Page, debut, fin int) {
	for i := range pg.lignes {
		li := &pg.lignes[i]
		if li.fin <= debut || li.debut >= fin {
			continue
		}
		x0, x1 := float32(-1), float32(0)
		for n := range li.frags {
			f := &li.frags[n]
			suivant := li.fin
			if n+1 < len(li.frags) {
				suivant = li.frags[n+1].debut
			}
			if suivant <= debut || f.debut >= fin {
				continue
			}
			if x0 < 0 {
				x0 = f.xDe(debut)
			}
			x1 = f.xDe(fin)
		}
		y := li.base + u(3.6)
		t.remplir(image.Rect(int(x0), y, int(x1), y+u(1.6)), t.encre)
	}
}

// posA donne la position du caractère sous le doigt.
func (e *Lecture) posA(x, y int) (int, bool) {
	c := e.chapitre(e.c)
	pg := &c.pages[e.p]
	mieux, dist := -1, e.j.hauteur
	for i := range pg.lignes {
		if d := abs(pg.lignes[i].base - e.j.hauteur/4 - y); d < dist {
			mieux, dist = i, d
		}
	}
	if mieux < 0 {
		return 0, false
	}
	fs := pg.lignes[mieux].frags
	for i := range fs {
		f := &fs[i]
		if float32(x) < f.x+f.l || i == len(fs)-1 {
			n := len([]rune(f.t))
			return f.debut + borne(int((float32(x)-f.x)/f.l*float32(n)), 0, n-1), true
		}
	}
	return 0, false
}

func texteEntre(t []rune, a, z int) string {
	return strings.TrimSpace(strings.ReplaceAll(string(t[borne(a, 0, len(t)):borne(z, 0, len(t))]), "\n", " "))
}

// situer retrouve un passage par son texte, sans tenir compte des blancs ni des accents.
func (e *Lecture) situer(p *Passage) bool {
	if p.Chap < 0 || p.Chap >= len(e.l.epine) {
		return false
	}
	reduire := func(t []rune) (string, []int) {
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
	q, _ := reduire([]rune(p.Texte))
	if q == "" {
		return false
	}
	for _, d := range []int{0, 1, -1, 2, -2} {
		if p.Chap+d < 0 || p.Chap+d >= len(e.l.epine) {
			continue
		}
		t, o := reduire(e.chapitre(p.Chap + d).plat)
		if i := strings.Index(t, q); i >= 0 {
			p.Chap, p.Debut, p.Fin = p.Chap+d, o[i], o[i+len(q)-1]+1
			return true
		}
	}
	return false
}

func (e *Lecture) situerTous(a *App) {
	var l []*Passage
	for _, p := range a.b.passages {
		if p.Livre == e.f.Chemin && p.Debut < 0 {
			l = append(l, p)
		}
	}
	if len(l) == 0 {
		e.lierTous(a)
		return
	}
	copies := make([]Passage, len(l))
	for i, p := range l {
		copies[i] = *p
	}
	go func() {
		n := 0
		for i := range copies {
			if e.situer(&copies[i]) {
				n++
			}
		}
		a.taches <- func() {
			for i, p := range l {
				*p = copies[i]
			}
			if n > 0 {
				a.salePass = true
				if a.haut() == Ecran(e) && !a.endormi {
					e.regler(a)
					a.montrer(vif)
					e.preparer(a)
				}
			}
			e.lierTous(a)
		}
	}()
}

// lierTous relie, en tâche de fond, les passages voisins déjà enregistrés de ce livre.
func (e *Lecture) lierTous(a *App) {
	fins, chaps := map[int][]*Passage{}, []int{}
	for _, p := range a.b.passages {
		if p.Livre == e.f.Chemin && p.Debut >= 0 {
			for _, q := range fins[p.Chap] {
				if p.Debut <= q.Fin+3 && q.Debut <= p.Fin+3 {
					chaps = append(chaps, p.Chap)
					break
				}
			}
			fins[p.Chap] = append(fins[p.Chap], p)
		}
	}
	if len(chaps) == 0 {
		return
	}
	go func() {
		for _, c := range chaps {
			e.chapitre(c)
		}
		a.taches <- func() {
			if a.haut() != Ecran(e) || e.trait {
				return
			}
			n := false
			for _, c := range chaps {
				n = e.lier(a, c) || n
			}
			if n && !a.endormi {
				e.regler(a)
				a.montrer(vif)
				e.preparer(a)
			}
		}
	}()
}

// lier réunit les passages d'un chapitre qui se chevauchent ou ne sont séparés que par des blancs.
func (e *Lecture) lier(a *App, c int) bool {
	t := e.chapitre(c).plat
	var l []*Passage
	for _, p := range a.b.passages {
		if p.Livre == e.f.Chemin && p.Chap == c && p.Debut >= 0 && p.Fin <= len(t) {
			l = append(l, p)
		}
	}
	sort.SliceStable(l, func(i, j int) bool { return l[i].Debut < l[j].Debut })
	n := false
	for i, k := 0, 1; k < len(l); k++ {
		p, q := l[i], l[k]
		if q.Debut > p.Fin && strings.TrimSpace(string(t[p.Fin:q.Debut])) != "" {
			i = k
			continue
		}
		p.Fin, p.Date = max(p.Fin, q.Fin), max(p.Date, q.Date)
		if len(p.Envoye)+len(q.Envoye) > 0 { // la fiche en contient déjà des morceaux
			p.Envoye = append(slices.Clone(p.Envoye), q.Envoye...)
		}
		p.Texte = texteEntre(t, p.Debut, p.Fin)
		a.b.retirer(q)
		n, a.salePass = true, true
	}
	return n
}

// --- Écran

func (e *Lecture) dessiner(a *App) {
	if e.pal != a.t.palette || e.j != a.j {
		pos := e.debutPage()
		e.regler(a)
		e.aller(e.c, pos)
	}
	k := cle{e.c, e.p}
	e.mu.Lock()
	e.vise = k
	e.mu.Unlock()
	e.dessinee(k)
	e.mu.Lock()
	copy(a.t.Pix, e.vues[k].t.Pix)
	e.mu.Unlock()
	if e.trait {
		souligner(a.t, &e.chapitre(e.c).pages[e.p], e.trace[0], e.trace[1])
	}
	e.pied(a)
	pied := slices.Clone(a.zones)
	fermer := func() { e.panneau = panAucun; a.montrer(menus) }
	if e.panneau != panAucun {
		a.zone(0, 0, 402, 543, fermer)
	}
	switch e.panneau {
	case panAucun:
		a.zone(0, 0, 402, 543, func() { e.tourner(a, 1) })
		a.zone(0, 0, 134, 543, func() { e.tourner(a, -1) })
		a.zone(134, 135, 134, 270, func() { e.panneau = panMenu; a.montrer(menus) })
		e.appels(a)
		a.zones = append(a.zones, pied...)
	case panMenu:
		e.menu(a)
	case panTexte:
		e.reglerTexte(a)
	case panLumiere:
		e.reglerLumiere(a)
	case panPassage:
		e.barrePassage(a)
	case panDefinition:
		e.definition(a)
	case panNote:
		e.noteDeBas(a)
	}
}

// appels rend touchables les appels de note de la page.
func (e *Lecture) appels(a *App) {
	pg := &e.chapitre(e.c).pages[e.p]
	for i := range pg.lignes {
		li := &pg.lignes[i]
		for n := range li.frags {
			f := &li.frags[n]
			if f.lien == "" {
				continue
			}
			w := max(int(f.l)+u(22), u(38))
			x, y := int(f.x+f.l/2), li.base-e.j.hauteur/3
			a.zones = append(a.zones, zone{r: image.Rect(x-w/2, y-u(17), x+w/2, y+u(17)), tap: func() { e.ouvrirNote(a, f.lien, f.t) }})
		}
	}
}

func (e *Lecture) ouvrirNote(a *App, lien, appel string) {
	bs := e.l.noteDeBas(lien, appel)
	if len(bs) == 0 { // lien mort : la page se tourne, comme partout ailleurs
		e.tourner(a, 1)
		return
	}
	bs[0].morceaux = append([]morceau{{texte: strings.Trim(appel, "[]()"), style: exposant}, {texte: "\u00a0"}}, bs[0].morceaux...)
	j := a.jeuNotes()
	e.note, e.notePage = nil, 0
	j.mu.Lock()
	for i := range bs {
		e.note = append(e.note, j.couper(&bs[i])...)
	}
	j.mu.Unlock()
	e.panneau = panNote
	a.montrer(menus)
}

func (e *Lecture) noteDeBas(a *App) {
	j := a.jeuNotes()
	inter := float64(j.hauteur) * 402 / L
	n := max(3, int(290/inter))
	pages := (len(e.note) + n - 1) / n
	e.notePage %= pages
	ls := e.note[e.notePage*n : min(len(e.note), e.notePage*n+n)]
	pied := 0.0
	if pages > 1 {
		pied = 22
	}
	h := inter*float64(min(len(e.note), n)) + 30 + pied
	y := e.feuille(a, h)
	for k := range ls {
		ls[k].base = int(float64(j.hauteur) * (float64(k) + 0.72))
	}
	a.dessinerLignes(j, ls, u(y+14))
	if pages > 1 {
		a.txt(a.atk(13), marge+largeur, 527, fmt.Sprintf("%d / %d", e.notePage+1, pages), a.t.moyen, 2)
		a.zone(0, y, 402, h, func() { e.notePage++; a.montrer(menus) })
	}
}

func (e *Lecture) debutPage() int { return e.chapitre(e.c).pages[e.p].debut }

func (a *App) feuille(h float64) float64 {
	y := 543 - h
	a.t.remplir(rect(0, y, 402, h), a.t.papier)
	a.trait(0, y, 402, 2, a.t.encre)
	a.zone(0, y, 402, h, func() {})
	return y
}

// feuille est un panneau posé sur la page ; la ligne de texte qu'il couperait en deux disparaît.
func (e *Lecture) feuille(a *App, h float64) float64 {
	e.effacerCoupee(a, 543-h)
	return a.feuille(h)
}

func (e *Lecture) effacerCoupee(a *App, y float64) {
	for _, li := range e.chapitre(e.c).pages[e.p].lignes {
		if h, b := li.base-e.j.hauteur*6/10, li.base+e.j.hauteur*3/10; h < u(y) && b > u(y) {
			a.t.remplir(image.Rect(0, h, L, b), a.t.papier)
		}
	}
}

// curseur : pos entre 0 et 1.
func (a *App) curseur(x, y, w, pos float64, f func(float64, bool)) {
	a.trait(x, y, w, 0.8, a.t.encre)
	a.t.remplir(rect(x+pos*(w-6), y-9, 6, 19), a.t.encre)
	a.zones = append(a.zones, zone{r: rect(x, y-20, w, 40), glisser: f})
}

type action struct {
	nom string
	tap func()
}

// actions répartit des mots sur la largeur, le premier à gauche et le dernier à droite.
func (a *App) actions(y float64, l []action, inactif int) {
	p := a.atk(14.5)
	total := 0.0
	w := make([]float64, len(l))
	for i, x := range l {
		w[i] = float64(p.largeur(x.nom)) * 402 / L
		total += w[i]
	}
	vide := (largeur - total) / float64(max(1, len(l)-1))
	x := marge
	for i, c := range l {
		g := a.t.encre
		if i == inactif {
			g = a.t.moyen
		}
		a.txt(p, x, y, c.nom, g, 0)
		if c.tap != nil {
			a.zone(x-vide/2, y-25, w[i]+vide, 50, c.tap)
		}
		x += w[i] + vide
	}
}

func (e *Lecture) menu(a *App) {
	e.effacerCoupee(a, 56)
	a.t.remplir(rect(0, 0, 402, 56), a.t.papier)
	a.trait(0, 54, 402, 2, a.t.encre)
	a.zone(0, 0, 402, 56, func() {})
	a.chevron(marge-1, 28, a.t.encre)
	a.zone(0, 0, 134, 56, a.accueil)

	y := e.feuille(a, 136)
	pos := e.pct(e.c, e.debutPage())
	titre := e.titreChapitre(e.c, e.debutPage())
	if e.glisse >= 0 {
		pos = e.glisse
		c, part := e.positionPct(pos)
		titre = e.titreApprox(c, part)
	}
	if titre == "" {
		titre = e.f.Titre
	}
	p := a.lit(18)
	a.txt(p, marge, y+29, p.tronquer(titre, float32(u(290))), a.t.encre, 0)
	a.txt(a.atk(15), marge+largeur, y+30, pct(pos), a.t.encre, 2)
	a.curseur(marge, y+62, largeur, pos/100, func(f float64, fin bool) {
		e.glisse = f * 100
		if fin {
			e.compter()
			e.sauter(func() { e.allerPct(e.glisse) })
			e.glisse = -1
			a.montrer(page)
			e.preparer(a)
			return
		}
		a.montrer(vif)
	})
	a.actions(y+105, []action{
		{"Sommaire", func() { a.ouvrir(&Sommaire{e: e}) }},
		{"Passages", func() { a.ouvrir(a.passagesLivre(e.f.Chemin)) }},
		{"Texte", func() { e.panneau = panTexte; a.montrer(menus) }},
		{"Lumière", func() { e.panneau = panLumiere; a.montrer(menus) }},
	}, -1)
}

func virgule(v float64, d int) string {
	return strings.Replace(strconv.FormatFloat(v, 'f', d, 64), ".", ",", 1)
}

func (e *Lecture) reglerTexte(a *App) {
	t := &a.b.etat.Texte
	y := e.feuille(a, 204) + 8
	changer := func(f func(sens float64)) [2]func() {
		faire := func(s float64) func() {
			return func() {
				avant := *t
				f(s)
				if *t == avant {
					return
				}
				a.sale = true
				a.j = nouveauJeu(*t)
				a.montrer(menus)
				e.preparer(a)
			}
		}
		return [2]func(){faire(-1), faire(1)}
	}
	for i, r := range []struct {
		nom, valeur, moins, plus string
		f                        [2]func()
	}{
		{"Police", [...]string{"Literata", "Atkinson"}[t.Police], "‹", "›", changer(func(s float64) { t.Police = 1 - t.Police })},
		{"Taille", virgule(t.Taille/demiPoint/2, 1) + " pt", "−", "+", changer(func(s float64) { t.Taille = borne(t.Taille+s*demiPoint, 14*demiPoint, 30*demiPoint) })},
		{"Interligne", virgule(t.Interligne, 1), "−", "+", changer(func(s float64) { t.Interligne = borne(float64(int(t.Interligne*10+s+0.5))/10, 1.2, 2) })},
		{"Marges", strconv.Itoa(t.Marges) + " mm", "−", "+", changer(func(s float64) { t.Marges = borne(t.Marges+int(s), 3, 14) })},
	} {
		yc := y + 47*float64(i) + 23.5
		a.txt(a.lit(16), marge, yc, r.nom, a.t.encre, 0)
		a.txt(a.atk(21), marge+largeur-6, yc, r.plus, a.t.encre, 2)
		a.txt(a.atk(15), marge+largeur-62, yc, r.valeur, a.t.encre, 1)
		a.txt(a.atk(21), marge+largeur-120, yc, r.moins, a.t.encre, 0)
		a.zone(marge+largeur-145, yc-23, 83, 47, r.f[0])
		a.zone(marge+largeur-62, yc-23, 89, 47, r.f[1])
		if i < 3 {
			a.trait(marge, yc+23, largeur, 0.5, a.t.clair)
		}
	}
}

func (e *Lecture) reglerLumiere(a *App) {
	l := &a.b.etat.Lumiere
	y := e.feuille(a, 181)
	for i, r := range []struct {
		nom string
		v   *int
	}{{"Intensité", &l.Intensite}, {"Chaleur", &l.Chaleur}} {
		yc := y + 38 + 46*float64(i)
		a.txt(a.lit(16), marge, yc, r.nom, a.t.encre, 0)
		a.txt(a.atk(15), marge+largeur, yc, strconv.Itoa(*r.v)+"\u00a0%", a.t.encre, 2)
		a.curseur(119, yc, 198, float64(*r.v)/100, func(f float64, fin bool) {
			*r.v = int(f*100 + 0.5)
			a.ap.lumiere(l.Intensite, l.Chaleur)
			a.sale = true
			a.montrer(vif)
		})
	}
	for i, m := range [...]string{"Jour", "Nuit", "Auto"} {
		x := marge + 116*float64(i)
		g := a.t.encre
		if i == l.Mode {
			a.t.remplir(rect(x, y+116, 116, 48), g)
			g = a.t.papier
		}
		a.txt(a.atk(14.5), x+58, y+140, m, g, 1)
		a.zone(x, y+112, 116, 56, func() {
			avant := a.nuitOn
			l.Mode = i
			a.sale = true
			a.appliquerLumiere()
			if avant != a.nuitOn {
				a.montrer(propre)
				e.preparer(a)
			} else {
				a.montrer(menus)
			}
		})
	}
}

func (e *Lecture) barrePassage(a *App) {
	y := e.feuille(a, 56)
	a.actions(y+29, []action{
		{"Définir", func() { e.definir(a) }},
		{"Retirer", func() {
			a.b.retirer(e.sel)
			a.salePass = true
			e.panneau = panAucun
			e.regler(a)
			a.montrer(menus)
			e.preparer(a)
		}},
	}, -1)
}

func (e *Lecture) definir(a *App) {
	e.defin, e.defPage = a.dico.chercher(e.mot), 0
	e.mentions = a.mentions(e.mot, func(p *Passage) bool {
		return p.Livre == e.f.Chemin && p.Chap == e.c && p.Debut < e.ancre[1] && e.ancre[0] < p.Fin
	})
	e.panneau = panDefinition
	a.montrer(menus)
}

func (e *Lecture) definition(a *App) {
	p := a.atk(15)
	var l []string
	for _, d := range e.defin {
		l = append(l, envelopper(p, d, float32(u(largeur)), 40)...)
	}
	if len(l) == 0 {
		l = []string{"Mot absent du dictionnaire."}
	}
	const n = 9
	pages := (len(l) + n - 1) / n
	e.defPage %= pages
	l = l[e.defPage*n : min(len(l), e.defPage*n+n)]
	bas := 0.0
	if len(e.mentions) > 0 {
		bas = 46
	}
	hauteur := n
	if pages == 1 {
		hauteur = len(l)
	}
	y := e.feuille(a, 64+22*float64(hauteur)+bas)
	defer func() {
		if bas > 0 {
			a.trait(marge, 543-bas-4, largeur, 0.5, a.t.clair)
			ou := "Dans mes livres"
			if a.b.etat.Notes {
				ou += " et mes notes"
			}
			a.txt(a.atk(15), marge, 518, ou, a.t.encre, 0)
			a.suite(marge+largeur-2, 518, a.t.encre)
			a.zone(0, 543-bas-4, 402, bas+4, func() { a.ouvrir(&Mentions{mot: e.mot, l: e.mentions}) })
		}
	}()
	a.txt(a.lit(20), marge, y+28, e.mot, a.t.encre, 0)
	if pages > 1 {
		a.txt(a.atk(13), marge+largeur, y+29, fmt.Sprintf("%d / %d", e.defPage+1, pages), a.t.moyen, 2)
		a.zone(0, y, 402, 543-y, func() { e.defPage++; a.montrer(menus) })
	}
	for i, s := range l {
		a.txt(p, marge, y+58+22*float64(i), s, a.t.encre, 0)
	}
}

// tenu : le doigt posé longtemps souligne du premier mot touché jusqu'à celui qu'il atteint. Sans glisser, il désigne un mot.
func (e *Lecture) tenu(a *App, x, y int, fin bool) {
	if e.panneau != panAucun {
		return
	}
	t := e.chapitre(e.c).plat
	pos, ok := e.posA(x, y)
	if !e.trait {
		if fin || !ok {
			return
		}
		e.mot, e.ancre = motA(t, pos), motEntier(t, pos)
		e.trait, e.trace = true, e.ancre
		a.montrer(vif)
		return
	}
	if ok {
		m := motEntier(t, pos)
		if n := [2]int{min(m[0], e.ancre[0]), max(m[1], e.ancre[1])}; n != e.trace {
			e.trace = n
			if !fin {
				a.montrer(vif)
			}
		}
	}
	if !fin {
		return
	}
	e.trait = false
	if e.trace == e.ancre {
		for _, p := range a.b.passages {
			if p.Livre == e.f.Chemin && p.Chap == e.c && p.Debut < e.ancre[1] && e.ancre[0] < p.Fin {
				e.sel, e.panneau = p, panPassage
				a.montrer(menus)
				return
			}
		}
		e.definir(a)
		return
	}
	a.b.passages = append(a.b.passages, &Passage{Livre: e.f.Chemin, Chap: e.c, Debut: e.trace[0], Fin: e.trace[1],
		Texte: texteEntre(t, e.trace[0], e.trace[1]), Date: time.Now().Unix(), Ou: lieu(e.f.Titre, e.titreChapitre(e.c, e.trace[0]))})
	a.salePass = true
	e.lier(a, e.c)
	e.regler(a)
	a.montrer(vif)
	e.preparer(a)
}

// motEntier : le mot sous le doigt avec sa ponctuation, y compris celle qu'une espace en sépare.
func motEntier(t []rune, pos int) [2]int {
	blanc := func(i int) bool { return t[i] == ' ' || t[i] == '\n' || t[i] == '\t' }
	for pos > 0 && blanc(pos) {
		pos--
	}
	a, z := pos, pos
	for a > 0 && !blanc(a-1) {
		a--
	}
	for z < len(t) && !blanc(z) {
		z++
	}
	for a > 1 && t[a-1] == ' ' && strings.ContainsRune("«“—–", t[a-2]) {
		a -= 2
	}
	for z+1 < len(t) && t[z] == ' ' && strings.ContainsRune(":;!?»”", t[z+1]) {
		z += 2
		for z < len(t) && !blanc(z) {
			z++
		}
	}
	return [2]int{a, z}
}

func motA(t []rune, pos int) string {
	lettre := func(i int) bool { return i >= 0 && i < len(t) && (unicode.IsLetter(t[i]) || t[i] == '-') }
	a, z := pos, pos
	for lettre(a - 1) {
		a--
	}
	for lettre(z) {
		z++
	}
	g := strings.ToLower(string(t[a:z]))
	switch { // les rares mots soudés par une apostrophe
	case g == "aujourd" || g == "quelqu" || g == "presqu" || g == "prud":
		for z++; lettre(z); z++ {
		}
	case g == "hui" || g == "homme" && a > 4 && t[a-2] == 'd' && t[a-3] == 'u':
		for a--; lettre(a - 1); a-- {
		}
	}
	return strings.Trim(strings.ReplaceAll(string(t[a:min(z, len(t))]), "’", "'"), "-")
}

func (e *Lecture) balayer(a *App, sens int) {
	if e.panneau == panAucun {
		e.tourner(a, sens)
	} else {
		e.panneau = panAucun
		a.montrer(menus)
	}
}

// compter ajoute le temps passé sur la page ; au-delà de deux minutes, on suppose que le livre était posé.
func (e *Lecture) compter() {
	e.s.Temps += int(min(time.Since(e.dernier), 2*time.Minute).Seconds())
	e.dernier = time.Now()
}

func (e *Lecture) tourner(a *App, sens int) {
	v, ok := e.voisin(cle{e.c, e.p}, sens)
	if sens > 0 {
		e.chronometrer(a)
	}
	e.compter()
	if !ok {
		if sens > 0 {
			e.s.Etat, e.s.Fini, e.s.Pct = lu, time.Now().Unix(), 100
			if e.s.Debut == 0 { // commencé avant que la date soit notée : au plus tard le jour du premier passage
				for _, p := range a.b.passagesDe(e.f.Chemin) {
					if e.s.Debut == 0 || p.Date < e.s.Debut {
						e.s.Debut = p.Date
					}
				}
			}
			a.sale, e.fini, e.origine = true, true, nil
			a.ouvrir(&Fin{e})
		}
		return
	}
	m := page
	a.pages++
	n := a.b.etat.Nettoyage
	if n == 0 && v.c != e.c && a.pages > 10 || n == 1 && a.pages >= 20 {
		m = propre
	}
	e.c, e.p = v.c, v.p
	if e.tournees++; e.tournees > 10 { // dix pages plus loin, on lit pour de bon
		e.origine = nil
	}
	e.arriver()
	if a.differer() {
		return
	}
	a.retard = false
	a.montrer(m)
	e.noter(a)
	e.preparer(a)
}

func (e *Lecture) noter(a *App) {
	e.s.Chap, e.s.Pos = e.c, e.debutPage()
	e.s.Pct = min(e.pct(e.c, e.s.Pos), 99)
	e.s.Vu = time.Now().Unix()
	if e.s.Etat == aLire {
		e.s.Etat = enCours
	}
	a.sale = true
}

func (e *Lecture) pause(a *App) {
	e.trait = false
	if e.fini {
		return
	}
	e.compter()
	if e.s.Etat != lu || e.c+e.p > 0 {
		if e.s.Etat == lu {
			e.s.Etat = enCours
		}
		e.noter(a)
	}
}

func (e *Lecture) fermer(a *App) {
	e.pause(a)
	e.l.fermer()
	a.enregistrer()
}

// --- Sommaire

var reNumero = regexp.MustCompile(`(?i)^(?:chapitre|chapter|chap\.?|livre|partie)?\s*(\d{1,3}|[ivxlc]{1,7}|premier|première)\.?$`)

// numero reconnaît « V », « Chapitre 12 », « Chapitre premier ».
func numero(s string) int {
	m := reNumero.FindStringSubmatch(strings.TrimSpace(s))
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

func (e *Lecture) positionEntree(t *entree) int {
	if t.ancre == "" || t.debut > 0 {
		return t.debut
	}
	for _, b := range e.chapitre(t.chapitre).blocs {
		for _, x := range b.ancres {
			if x == t.ancre {
				t.debut = b.debut
				return b.debut
			}
		}
	}
	return 0
}

// entreeCourante : la dernière entrée du sommaire qui précède la position.
func (e *Lecture) entreeCourante(c, pos int) int {
	r := -1
	for i := range e.toc {
		t := &e.toc[i]
		if t.chapitre < c || t.chapitre == c && (pos < 0 || e.positionEntree(t) <= pos) {
			if r < 0 || t.chapitre > e.toc[r].chapitre || t.chapitre == e.toc[r].chapitre && t.debut >= e.toc[r].debut {
				r = i
			}
		}
	}
	return r
}

func (e *Lecture) nomEntree(i int) string {
	if i < 0 {
		return ""
	}
	t := e.toc[i]
	if numero(t.titre) > 0 {
		for k := i - 1; k >= 0; k-- {
			if e.toc[k].niveau < t.niveau {
				return e.toc[k].titre + ", " + t.titre
			}
		}
	}
	return t.titre
}

func (e *Lecture) titreChapitre(c, pos int) string { return e.nomEntree(e.entreeCourante(c, pos)) }

// titreApprox ne charge aucun chapitre : utilisé pendant que le curseur glisse.
func (e *Lecture) titreApprox(c int, _ float64) string { return e.nomEntree(e.entreeCourante(c, -1)) }

type Sommaire struct {
	e     *Lecture
	n     int
	pages [][]rangee
	pret  bool
}

// rangee : une ligne de titre, ou jusqu'à dix numéros.
type rangee struct {
	ids  []int
	nums bool
	h    float64
}

func (s *Sommaire) preparer(a *App) {
	e := s.e
	var l []rangee
	for i := 0; i < len(e.toc); {
		k := i
		for k < len(e.toc) && numero(e.toc[k].titre) > 0 && e.toc[k].niveau == e.toc[i].niveau {
			k++
		}
		if k-i < 4 {
			l = append(l, rangee{ids: []int{i}, h: 38})
			i++
			continue
		}
		for ; i < k; i += 10 {
			var ids []int
			for x := i; x < min(k, i+10); x++ {
				ids = append(ids, x)
			}
			l = append(l, rangee{ids: ids, nums: true, h: 32})
		}
		i = k
	}
	y := 999.0
	cour := e.entreeCourante(e.c, e.debutPage())
	s.pages = nil
	for _, r := range l {
		if y+r.h > 535 {
			s.pages, y = append(s.pages, nil), haut
		}
		d := len(s.pages) - 1
		s.pages[d] = append(s.pages[d], r)
		y += r.h
		if cour >= r.ids[0] && cour <= r.ids[len(r.ids)-1] {
			s.n = d
		}
	}
	s.pret = true
}

func (s *Sommaire) dessiner(a *App) {
	e := s.e
	a.page()
	a.flecheRetour()
	if !s.pret {
		if len(e.toc) < 3 && len(e.l.epine) > 3 { // sommaire absent : on le déduit des titres
			a.txt(a.atk(15), 201, 250, "Lecture des chapitres", a.t.moyen, 1)
			go func() {
				t := e.l.sommaireDeduit()
				a.taches <- func() {
					if len(t) > len(e.toc) {
						e.toc = t
					}
					s.preparer(a)
					if a.haut() == Ecran(s) {
						a.montrer(menus)
					}
				}
			}()
			s.pret = true
			return
		}
		s.preparer(a)
	}
	if len(s.pages) == 0 {
		return
	}
	s.n = borne(s.n, 0, len(s.pages)-1)
	cour := e.entreeCourante(e.c, e.debutPage())
	aller := func(i int) func() {
		return func() {
			e.compter()
			t := &e.toc[i]
			e.sauter(func() { e.aller(t.chapitre, e.positionEntree(t)) })
			e.panneau = panAucun
			a.pile = a.pile[:len(a.pile)-1]
			a.montrer(page)
			e.noter(a)
			e.preparer(a)
		}
	}
	y := haut
	for _, r := range s.pages[s.n] {
		if r.nums {
			w := (largeur + 16) / 10
			for k, i := range r.ids {
				x := marge - 8 + w*float64(k)
				g := a.t.encre
				if i == cour {
					a.t.remplir(rect(x, y+1.5, w, 29), g)
					g = a.t.papier
				}
				a.txt(a.atk(14.5), x+w/2, y+16, strconv.Itoa(numero(e.toc[i].titre)), g, 1)
				a.zone(x, y, w, r.h, aller(i))
			}
		} else {
			i := r.ids[0]
			x := marge + 16*float64(min(e.toc[i].niveau, 3))
			p := a.lit(16)
			if e.toc[i].niveau == 0 {
				p = a.lit(17)
			}
			a.txt(p, x, y+20, p.tronquer(e.toc[i].titre, float32(u(marge+largeur-x))), a.t.encre, 0)
			if i == cour {
				a.trait(marge-10, y+10, 3, 20, a.t.encre)
			}
			a.zone(0, y, 402, r.h, aller(i))
		}
		y += r.h
	}
	a.folio(s.n, len(s.pages), func() { s.balayer(a, 1) })
}

func (s *Sommaire) balayer(a *App, sens int) {
	if n := len(s.pages); n > 1 {
		s.n = (s.n + sens + n) % n
		a.montrer(page)
	}
}

// sommaireDeduit prend le premier titre de chaque fichier.
func (l *Livre) sommaireDeduit() (r []entree) {
	for i := range l.epine {
		b, err := l.chapitre(i, "")
		if err != nil {
			continue
		}
		for k := range b {
			if b[k].genre == titre {
				r = append(r, entree{titre: b[k].texte(), chapitre: i, debut: b[k].debut})
			}
		}
	}
	return r
}
