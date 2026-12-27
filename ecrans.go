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

// --- Icônes, dessinées en traits

type pt struct{ x, y float64 }

func (a *App) ligneIcone(g uint8, e float64, ps ...pt) { a.t.tracer(g, e, ps) }

func (a *App) chevron(x, y float64, g uint8) {
	a.ligneIcone(g, 1.7, pt{x + 7, y - 8}, pt{x, y}, pt{x + 7, y + 8})
}
func (a *App) suite(x, y float64, g uint8) {
	a.ligneIcone(g, 1.4, pt{x - 5, y - 5}, pt{x, y}, pt{x - 5, y + 5})
}

func (a *App) loupe(x, y float64, g uint8) {
	a.t.cercle(g, 1.7, x-1.4, y-1.4, 6)
	a.ligneIcone(g, 1.7, pt{x + 3.2, y + 3.2}, pt{x + 8.2, y + 8.2})
}

func (a *App) reglagesIcone(x, y float64, g uint8) {
	a.ligneIcone(g, 1.6, pt{x - 8.5, y - 4.6}, pt{x, y - 4.6})
	a.ligneIcone(g, 1.6, pt{x + 5, y - 4.6}, pt{x + 8.5, y - 4.6})
	a.ligneIcone(g, 1.6, pt{x - 8.5, y + 4.6}, pt{x - 5, y + 4.6})
	a.ligneIcone(g, 1.6, pt{x, y + 4.6}, pt{x + 8.5, y + 4.6})
	a.t.cercle(g, 1.6, x+2.5, y-4.6, 2.4)
	a.t.cercle(g, 1.6, x-2.5, y+4.6, 2.4)
}

// --- Éléments communs

const marge, largeur = 27.0, 348.0

func (a *App) page() { a.t.remplir(a.t.Rect, a.t.papier) }

// Bandeau du haut, le même partout : à gauche de quoi revenir ou aller ailleurs, à droite la page.
const (
	yHaut = 24.0 // milieu du bandeau
	haut  = 48.0 // début du contenu
)

func (a *App) flecheRetour() {
	a.chevron(marge-1, yHaut, a.t.encre)
	a.zone(0, 0, 90, haut, a.retour)
}

func (a *App) icones() {
	a.loupe(marge+9, yHaut, a.t.encre)
	a.zone(0, 0, 62, haut, func() { a.rechercher() })
	a.txt(a.lit(27), marge+53, yHaut-2, "«", a.t.encre, 1)
	a.zone(62, 0, 42, haut, func() { a.ouvrir(a.carnet()) })
	a.reglagesIcone(marge+97, yHaut, a.t.encre)
	a.zone(104, 0, 56, haut, func() { a.ouvrir(&Reglages{}) })
}

// folio : la page où l'on est ; le toucher passe à la suivante.
func (a *App) folio(n, total int, suivante func()) { a.folioDe(marge+largeur, n, total, suivante) }

func (a *App) folioDe(x float64, n, total int, suivante func()) {
	if total > 1 {
		a.txt(a.atk(14), x, yHaut+1, fmt.Sprintf("%d / %d", n+1, total), a.t.moyen, 2)
		a.zone(x-73, 0, 100, haut, suivante)
	}
}

// plus : écrire, à droite sur la ligne de centre y.
func (a *App) plus(y float64, tap func()) {
	const x = marge + largeur - 8
	a.ligneIcone(a.t.encre, 1.7, pt{x - 8, y}, pt{x + 8, y})
	a.ligneIcone(a.t.encre, 1.7, pt{x, y - 8}, pt{x, y + 8})
	a.zone(348, y-20, 54, 42, tap)
}

func (a *App) couv(cle, titre string, x, y float64, grande bool) {
	i := 0
	if grande {
		i = 1
	}
	w, h := tailles[i].w, tailles[i].h
	r := image.Rect(u(x), u(y), u(x)+w, u(y)+h)
	if g := a.b.couverture(cle, grande); g != nil {
		a.t.coller(g, r.Min.X, r.Min.Y, a.nuitOn)
	} else {
		taille, inter := 7.1, 8.5
		if grande {
			taille, inter = 18, 21.5
		}
		p := a.lit(taille)
		for k, li := range envelopper(p, titre, float32(w-u(inter/1.6)), (h-u(6))/u(inter)) {
			a.txt(p, x+inter/3, y+inter*(float64(k)+0.95), li, a.t.encre, 0)
		}
	}
	a.t.cadre(r, max(1, u(0.7)), a.t.moyen)
}

type rang struct {
	couv, titre, sous, valeur string
	sansCouv                  bool
	tap, tenir                func()
}

func (a *App) rangs(l []rang, y, h float64) {
	for i, r := range l {
		x, m := marge, y+h/2
		if !r.sansCouv {
			a.couv(r.couv, r.titre, x, m-28.5, false)
			x += 54
		}
		v := 14.0
		if r.valeur == versAilleurs {
			a.suite(marge+largeur-2, m, a.t.encre)
		} else {
			v = a.txt(a.atk(15), marge+largeur, m, r.valeur, a.t.encre, 2)
		}
		place := float32(u(marge + largeur - x - v - 14))
		p, q := a.lit(17), a.atk(13)
		yt := m - 8
		if r.sous == "" {
			yt = m
		}
		a.txt(p, x, yt, p.tronquer(r.titre, place), a.t.encre, 0)
		a.txt(q, x, m+11, q.tronquer(r.sous, place), a.t.moyen, 0)
		if i < len(l)-1 {
			a.trait(marge, y+h-0.5, largeur, 0.5, a.t.clair)
		}
		a.zones = append(a.zones, zone{r: rect(0, y, 402, h), tap: r.tap, tenir: r.tenir})
		y += h
	}
}

// --- Listes : bibliothèque, auteurs, mangas, carnet

type Liste struct {
	onglet int // sansOnglet : pas de barre en bas
	retour bool
	source func() []rang
	n      int // page
	total  int
	h      float64 // hauteur d'une ligne, si ce n'est pas celle d'un livre
	notes  bool
	vide   func() string
	plus   func() // nouvelle note
}

var nomsOnglets = [...]string{aLire: "À lire", enCours: "En cours", lu: "Lus", parAuteur: "Auteurs", ongletMangas: "Mangas", ongletNotes: "Notes"}

func (l *Liste) dessiner(a *App) {
	a.page()
	parPage, h := 6, 74.0
	if l.onglet < 0 { // la place des onglets fait un livre de plus
		parPage, h = 7, 70
	}
	if l.h > 0 {
		h = l.h
		parPage = int((497 - haut) / h)
	}
	tous := l.source()
	l.total = max(1, (len(tous)+parPage-1)/parPage)
	l.n = borne(l.n, 0, l.total-1)
	if l.retour {
		a.flecheRetour()
	} else {
		a.icones()
	}
	if l.plus != nil {
		a.folioDe(marge+largeur-32, l.n, l.total, func() { l.balayer(a, 1) })
		a.plus(yHaut, l.plus)
	} else {
		a.folio(l.n, l.total, func() { l.balayer(a, 1) })
	}
	debut := l.n * parPage
	a.rangs(tous[debut:min(len(tous), debut+parPage)], haut, h)
	if len(tous) == 0 {
		s := "Rien ici pour l’instant"
		if l.vide != nil {
			s = l.vide()
		}
		a.txt(a.atk(15), 201, 250, s, a.t.moyen, 1)
	}
	if l.onglet >= 0 {
		a.barre(l.onglet)
	}
}

func (l *Liste) balayer(a *App, sens int) {
	if l.total < 2 {
		return
	}
	l.n = (l.n + sens + l.total) % l.total
	a.montrer(page)
}

// onglets : ceux de la barre du bas. Mangas et Notes n'y sont que si les réglages les demandent.
func (a *App) onglets() []int {
	r := []int{enCours, aLire, lu, parAuteur}
	if a.b.etat.Mangas {
		r = append(r, ongletMangas)
	}
	if a.b.etat.Notes {
		r = append(r, ongletNotes)
	}
	return r
}

func (a *App) barre(actif int) {
	l := a.onglets()
	w := 374.0 / float64(len(l))
	a.trait(14, 497, 374, 0.5, a.t.clair)
	for i, o := range l {
		x := 14 + w*float64(i)
		g := a.t.moyen
		if o == actif {
			g = a.t.encre
			a.trait(x, 496.5, w, 3, g)
		}
		a.txt(a.atk(14), x+w/2, 521, nomsOnglets[o], g, 1)
		a.zone(x, 490, w, 53, func() {
			if o == ongletNotes {
				a.ouvrirNotes()
				return
			}
			quitte := actif == ongletNotes && a.aSynchroniser()
			a.pile = []Ecran{a.bibliotheque(o)}
			a.montrer(menus)
			if quitte { // ce qui vient d'être écrit part
				a.synchroniser()
			}
		})
	}
}

func (a *App) rangLivre(f *Fiche, avecEtat bool) rang {
	s := a.b.suivi(f.Chemin)
	r := rang{couv: f.Chemin, titre: f.Titre, sous: f.nom, tap: func() { a.lire(f) }, tenir: func() { a.ouvrir(&FicheLivre{f: f}) }}
	switch s.Etat {
	case enCours:
		r.valeur = pct(s.Pct)
	case lu:
		r.valeur = moisAnnee(s.Fini)
	}
	if avecEtat {
		r.sous = [...]string{"À lire", "En cours", "Lu"}[s.Etat]
	}
	return r
}

func (a *App) rangsDe(fs []*Fiche, avecEtat bool) []rang {
	r := make([]rang, len(fs))
	for i, f := range fs {
		r[i] = a.rangLivre(f, avecEtat)
	}
	return r
}

func (a *App) bibliotheque(o int) Ecran {
	l := &Liste{onglet: o}
	switch o {
	case ongletMangas:
		l.source = a.rangsSeries
	case parAuteur:
		l.source = func() (r []rang) {
			for _, x := range a.b.auteurs() {
				r = append(r, a.rangAuteur(x))
			}
			return r
		}
	default:
		l.source = func() []rang { return a.rangsDe(a.b.parEtat(o), false) }
	}
	return l
}

func (a *App) rangAuteur(x *auteur) rang {
	var d []string
	if x.n[enCours] > 0 {
		d = append(d, fmt.Sprint(x.n[enCours], " en cours"))
	}
	if x.n[aLire] > 0 {
		d = append(d, fmt.Sprint(x.n[aLire], " à lire"))
	}
	if x.n[lu] > 0 {
		d = append(d, pluriel(x.n[lu], "lu", "lus"))
	}
	ouvrir := func() {
		a.ouvrir(&Liste{onglet: parAuteur, retour: true, source: func() []rang {
			for _, y := range a.b.auteurs() {
				if y.cle == x.cle {
					return a.rangsDe(y.liste, true)
				}
			}
			return nil
		}})
	}
	couv := x.liste[0].Chemin
	for _, f := range x.liste {
		if a.b.couverture(f.Chemin, false) != nil {
			couv = f.Chemin
			break
		}
	}
	return rang{couv: couv, titre: x.nom, sous: strings.Join(d, ", "), valeur: strconv.Itoa(len(x.liste)), tap: ouvrir}
}

func (a *App) rangsSeries() (r []rang) {
	m := a.b.series()
	cles := make([]string, 0, len(m))
	for k := range m {
		cles = append(cles, k)
	}
	sort.Strings(cles)
	for _, k := range cles {
		v := m[k]
		s := a.b.suivi(v[0].Chemin)
		x := rang{couv: v[0].Chemin, titre: v[0].Serie, sous: pluriel(len(v), "volume", "volumes")}
		if s.Etat == enCours {
			x.sous += fmt.Sprintf(", en cours : vol. %d", v[0].Volume)
			x.valeur = pct(s.Pct)
		}
		x.tap = func() {
			a.ouvrir(&Liste{onglet: ongletMangas, retour: true, source: func() []rang { return a.rangsDe(a.b.series()[k], true) }})
		}
		r = append(r, x)
	}
	return r
}

// --- Dernière page, quand on tourne après la fin d'un livre

type Fin struct{ e *Lecture }

func (x *Fin) dessiner(a *App) {
	a.page()
	f, s := x.e.f, x.e.s
	a.zone(0, 0, 134, 483, func() { x.balayer(a, -1) })
	a.couv(f.Chemin, f.Titre, marge, 52, true)
	p, q := a.lit(20), a.atk(14)
	y := 66.0
	for _, l := range envelopper(p, f.Titre, float32(u(210)), 4) {
		a.txt(p, 165, y, l, a.t.encre, 0)
		y += 26
	}
	a.txt(q, 165, y+2, q.tronquer(f.Auteur, float32(u(210))), a.t.moyen, 0)
	var debut time.Time
	if s.Debut > 0 {
		debut = time.Unix(s.Debut, 0)
	}
	a.txt(a.atk(15), 165, 201, periode(debut, time.Unix(s.Fini, 0)), a.t.encre, 0)
	if s.Temps >= 60 {
		a.txt(a.atk(15), 165, 224, duree(s.Temps)+" de lecture", a.t.encre, 0)
	}
	a.t.remplir(rect(0, 483, 402, 60), a.t.encre)
	a.txt(a.lit(18), 201, 513, "Terminer", a.t.papier, 1)
	a.zone(0, 483, 402, 60, a.accueil)
}

// balayer en arrière revient à la dernière page du livre.
func (x *Fin) balayer(a *App, sens int) {
	if sens > 0 {
		return
	}
	a.pile = a.pile[:len(a.pile)-1]
	x.e.fini = false
	x.e.dernier = time.Now()
	x.e.s.Etat = enCours
	x.e.noter(a)
	a.montrer(page)
}

// --- Fiche d'un livre

type FicheLivre struct {
	f      *Fiche
	certif bool // suppression demandée une première fois
}

func (e *FicheLivre) dessiner(a *App) {
	a.page()
	f, s := e.f, a.b.suivi(e.f.Chemin)
	titre := f.Titre
	if f.manga() {
		titre = f.Serie + " " + strconv.Itoa(f.Volume)
	}
	a.flecheRetour()
	a.couv(f.Chemin, f.Titre, marge, 52, true)
	y := 66.0
	for _, l := range envelopper(a.lit(20), titre, float32(u(210)), 3) {
		a.txt(a.lit(20), 165, y, l, a.t.encre, 0)
		y += 26
	}
	a.txt(a.atk(14), 165, y+2, a.atk(14).tronquer(f.nom, float32(u(210))), a.t.moyen, 0)
	if s.Etat == enCours {
		a.txt(a.lit(30), 165, 205, pct(s.Pct), a.t.encre, 0)
	}
	marquer := "Marquer comme lu"
	if s.Etat == lu {
		marquer = "Remettre à lire"
	}
	supp := "Supprimer de la liseuse"
	if e.certif {
		supp = "Toucher encore pour supprimer"
	}
	ps := a.b.passagesDe(f.Chemin)
	a.lignes(252, 56, []choix{
		{"Temps de lecture", duree(s.Temps), nil},
		{"Passages", strconv.Itoa(len(ps)), func() {
			if len(ps) > 0 {
				a.ouvrir(a.passagesLivre(f.Chemin))
			}
		}},
		{marquer, "", func() {
			if s.Etat == lu {
				s.Etat, s.Chap, s.Pos, s.Pct, s.Fichier, s.Debut = aLire, 0, 0, 0, "", 0
			} else {
				s.Etat, s.Fini, s.Pct = lu, time.Now().Unix(), 100
			}
			a.sale = true
			a.montrer(menus)
		}},
		{supp, "", func() {
			if !e.certif {
				e.certif = true
				a.montrer(menus)
				return
			}
			if err := supprimer(a.b, f); err != nil {
				noter("suppression", err)
				a.dire("Suppression impossible")
				return
			}
			a.sale, a.saleBib = true, true
			a.retour()
		}},
	})
	a.t.remplir(rect(0, 483, 402, 60), a.t.encre)
	bouton := "Commencer"
	if s.Etat == enCours {
		bouton = "Reprendre"
	} else if s.Etat == lu {
		bouton = "Relire"
	}
	a.txt(a.lit(18), 201, 513, bouton, a.t.papier, 1)
	a.zone(0, 483, 402, 60, func() { a.pile = a.pile[:len(a.pile)-1]; a.lire(f) })
}

type choix struct {
	nom, valeur string
	tap         func()
}

const versAilleurs = ">"

func (a *App) lignes(y, h float64, l []choix) {
	for i, c := range l {
		a.txt(a.lit(16), marge, y+h/2, c.nom, a.t.encre, 0)
		if c.valeur == versAilleurs {
			a.suite(marge+largeur-2, y+h/2, a.t.encre)
		} else {
			a.txt(a.atk(15), marge+largeur, y+h/2, c.valeur, a.t.encre, 2)
		}
		if i < len(l)-1 {
			a.trait(marge, y+h-0.5, largeur, 0.5, a.t.clair)
		}
		if c.tap != nil {
			a.zone(0, y, 402, h, c.tap)
		}
		y += h
	}
}

// --- Réglages

type Reglages struct{ espace string }

func (e *Reglages) dessiner(a *App) {
	a.page()
	a.flecheRetour()
	s := &a.b.etat
	if e.espace == "" {
		var f syscall.Statfs_t
		if syscall.Statfs(a.b.racine, &f) == nil {
			t, l := float64(f.Blocks)*float64(f.Bsize), float64(f.Bavail)*float64(f.Bsize)
			e.espace = strings.Replace(fmt.Sprintf("%.1f Go sur %.0f", (t-l)/1e9, t/1e9), ".", ",", 1)
		}
	}
	ecrans := []int{0, 1, 2}
	if len(a.b.photos()) > 0 {
		ecrans = append(ecrans, 3)
	}
	tour := func(v *int, l ...int) func() {
		return func() {
			i := 0
			for k, x := range l {
				if x == *v {
					i = (k + 1) % len(l)
				}
			}
			*v = l[i]
			a.sale = true
			a.montrer(menus)
		}
	}
	bat, branche := a.ap.batterie()
	b := strconv.Itoa(bat) + " %"
	if branche {
		b += ", en charge"
	}
	drapeau := filepath.Join(a.b.dossier, "demarrage")
	auDemarrage := "Logiciel Kobo"
	if _, err := os.Stat(drapeau); err == nil {
		auDemarrage = "Liseuse"
	}
	catalogue := a.reseau.catalogue.date()
	if a.reseau.maj {
		catalogue = "Mise à jour"
	}
	panneau := func(p int) func() {
		return func() {
			if l := a.dernierLivre(); l != nil {
				a.pile = a.pile[:1]
				a.lire(l)
				if x, ok := a.haut().(*Lecture); ok {
					x.panneau = p
					a.montrer(menus)
				}
			} else {
				a.dire("Ouvre d’abord un livre")
			}
		}
	}
	ouiNon := func(b bool) string {
		if b {
			return "Oui"
		}
		return "Non"
	}
	// section montre ou masque un onglet ; dessous, la liste repart de l'accueil, qui existe toujours.
	section := func(v *bool) func() {
		return func() {
			*v = !*v
			a.sale = true
			a.pile = []Ecran{a.bibliotheque(enCours), e}
			a.montrer(menus)
		}
	}
	wifi := a.reseau.connecte()
	if wifi == "" {
		wifi = versAilleurs
	}
	l := []choix{
		{"Lumière", versAilleurs, panneau(panLumiere)},
		{"Texte", versAilleurs, panneau(panTexte)},
		{"Mise en veille", strconv.Itoa(s.Veille) + " min", tour(&s.Veille, 5, 10, 15, 30, 60)},
		{"Écran de veille", [...]string{"Passage", "Couverture", "Page en cours", "Photo"}[borne(s.Ecran, 0, 3)], tour(&s.Ecran, ecrans...)},
		{"Nettoyer l’écran", [...]string{"À chaque chapitre", "Toutes les 20 pages", "Jamais"}[borne(s.Nettoyage, 0, 2)], tour(&s.Nettoyage, 0, 1, 2)},
		{"Wi-Fi", wifi, a.ouvrirWifi},
		{"Catalogue de livres", catalogue, a.reseau.actualiser},
		{"Mangas", ouiNon(s.Mangas), section(&s.Mangas)},
		{"Notes", ouiNon(s.Notes), section(&s.Notes)},
	}
	if s.Notes {
		a.coffre.charger()
		l = append(l, choix{"Synchronisation", a.coffre.resume(), func() { a.synchroniser(); a.montrer(menus) }})
	}
	l = append(l, []choix{
		{"Au démarrage", auDemarrage, func() {
			if os.Remove(drapeau) != nil {
				if err := os.WriteFile(drapeau, nil, 0o644); err != nil {
					noter("démarrage", err)
				}
			}
			a.montrer(menus)
		}},
		{"Stockage", e.espace, nil},
		{"Batterie", b, nil},
		{"Revenir au logiciel Kobo", versAilleurs, a.quitter},
	}...)
	a.lignes(haut, hauteurReglage(len(l)), l)
}

// hauteurReglage : les lignes se serrent pour tenir sur un seul écran.
func hauteurReglage(n int) float64 { return min(40.9, 495/float64(n)) }

func (a *App) dernierLivre() *Fiche {
	if l := a.b.parEtat(enCours); len(l) > 0 {
		return l[0]
	}
	return nil
}

// --- Passages

func (a *App) carnet() Ecran {
	return &Liste{onglet: sansOnglet, retour: true, source: func() (r []rang) {
		n, date := map[string]int{}, map[string]int64{}
		for _, p := range a.b.passages {
			n[p.Livre]++
			date[p.Livre] = max(date[p.Livre], p.Date)
		}
		cles := make([]string, 0, len(n))
		for c := range n {
			cles = append(cles, c)
		}
		sort.Slice(cles, func(i, j int) bool {
			if date[cles[i]] != date[cles[j]] {
				return date[cles[i]] > date[cles[j]]
			}
			return cles[i] < cles[j]
		})
		for _, c := range cles {
			titre, nom := a.b.nomme(c)
			r = append(r, rang{couv: c, titre: titre, sous: nom, valeur: strconv.Itoa(n[c]), tap: func() { a.ouvrir(a.passagesLivre(c)) }})
		}
		return r
	}}
}

// nomme donne le titre d'un livre même s'il n'est plus sur la liseuse.
func (b *Biblio) nomme(c string) (string, string) {
	if f := b.fiches[c]; f != nil {
		return f.Titre, f.nom
	}
	t, _ := b.identite(c)
	return t, "Plus sur la liseuse"
}

// propre retire la ponctuation qu'une sélection a pu prendre à la phrase d'avant.
func (p *Passage) propre() string { return strings.TrimLeft(p.Texte, " .,;:!?…»)\u00a0\u202f") }

type Passages struct {
	livre  string
	n      int
	debuts []int // premier passage de chaque page
}

func (a *App) passagesLivre(c string) Ecran { return &Passages{livre: c} }

func (e *Passages) dessiner(a *App) {
	a.page()
	ps := a.b.passagesDe(e.livre)
	a.zone(0, 0, 402, 543, func() { e.balayer(a, 1) })
	a.zone(0, 0, 134, 543, func() { e.balayer(a, -1) })
	a.flecheRetour()
	f := a.b.fiches[e.livre]
	p := a.lit(16.5)
	const maxi = 18 // une page entière
	bloc := func(q *Passage) ([]string, float64) {
		l := envelopper(p, q.propre(), float32(u(largeur-32)), maxi)
		return l, float64(len(l))*25 + 29
	}
	e.debuts = e.debuts[:0]
	y := 999.0
	for i, q := range ps {
		_, h := bloc(q)
		if y+h > 535 {
			e.debuts, y = append(e.debuts, i), haut
		}
		y += h
	}
	if len(e.debuts) == 0 {
		return
	}
	e.n = borne(e.n, 0, len(e.debuts)-1)
	fin := len(ps)
	if e.n+1 < len(e.debuts) {
		fin = e.debuts[e.n+1]
	}
	y = haut
	for _, q := range ps[e.debuts[e.n]:fin] {
		l, h := bloc(q)
		if y > haut {
			a.trait(marge, y, largeur, 0.5, a.t.clair)
		}
		for i, s := range l {
			a.txt(p, marge, y+26.5+25*float64(i), s, a.t.encre, 0)
		}
		if f != nil { // la flèche ouvre le livre à cet endroit ; ailleurs, on feuillette
			a.suite(marge+largeur-2, y+h/2, a.t.encre)
			a.zone(334, y, 68, h, func() { a.lireA(f, q) })
		}
		y += h
	}
	a.folio(e.n, len(e.debuts), func() { e.balayer(a, 1) })
}

func (e *Passages) balayer(a *App, sens int) {
	if n := len(e.debuts); n > 1 {
		e.n = (e.n + sens + n) % n
		a.montrer(page)
	}
}

// --- Recherche

type Recherche struct {
	q       string
	k       Clavier
	enLigne []*Trouvaille // livres à télécharger
	etat    string
	cherche bool // des sources n'ont pas encore répondu
	gen     int
	n       int
	total   int
}

var clavierLettres = [...]string{"azertyuiop", "qsdfghjklm", "wxcvbn’"}
var clavierChiffres = [...]string{"1234567890", "-:;,.!?()", "éèàçù"}

func (a *App) rechercher() {
	a.ouvrir(&Recherche{})
	a.reseau.catalogue.chauffer()
}

func (e *Recherche) changer(q string) {
	e.q, e.enLigne, e.etat, e.cherche, e.n = q, nil, "", false, 0
	e.gen++
}

func (e *Recherche) dessiner(a *App) {
	a.page()
	a.flecheRetour()
	p := a.lit(20)
	x := marge + 30
	if e.q == "" {
		a.txt(p, x+5, yHaut, "Titre, auteur, passage", a.t.clair, 0)
	}
	w := a.txt(p, x, yHaut, e.q, a.t.encre, 0)
	a.trait(x+w+2, yHaut-11, 1.6, 22, a.t.encre)
	a.trait(marge, haut, largeur, 2, a.t.encre)

	var l []rang
	if e.enLigne != nil || e.etat != "" {
		for _, t := range e.enLigne {
			v := "Recevoir"
			if t.etat != "" {
				v = t.etat
			} else if a.b.fiches[t.fichier()] != nil {
				v = recu
			}
			l = append(l, rang{sansCouv: true, titre: t.Titre, sous: t.sous(), valeur: v, tap: func() { a.reseau.demander(e, t) }})
		}
	} else {
		l = e.locaux(a)
	}
	e.total = max(1, (len(l)+3)/4)
	e.n = borne(e.n, 0, e.total-1)
	visibles := l[e.n*4 : min(len(l), e.n*4+4)]
	a.rangs(visibles, 53, 74)
	if e.etat != "" && len(l) == 0 {
		a.txt(a.atk(15), 201, 210, e.etat, a.t.moyen, 1)
	}
	a.folio(e.n, e.total, func() { e.balayer(a, 1) })

	e.k.dessiner(a, func(s string) { e.changer(e.q + s); a.montrer(menus) }, func() {
		if r := []rune(e.q); len(r) > 0 {
			e.changer(string(r[:len(r)-1]))
			a.montrer(menus)
		}
	}, func() { e.changer(""); a.montrer(menus) }, false, false, func() { a.reseau.chercher(e) })
	if e.cherche {
		a.txt(a.atk(15), marge+largeur, 519, "Patiente", a.t.moyen, 2)
	} else {
		a.txt(a.atk(15), marge+largeur, 519, "En ligne", a.t.encre, 2)
	}
}

func (e *Recherche) balayer(a *App, sens int) {
	if e.total > 1 {
		e.n = (e.n + sens + e.total) % e.total
		a.montrer(menus)
	}
}

func (e *Recherche) locaux(a *App) (r []rang) {
	q := strings.Fields(sansAccent(e.q))
	if len(q) == 0 || len(e.q) < 2 {
		return nil
	}
	contient := func(s string) bool {
		s = sansAccent(s)
		for _, m := range q {
			if !strings.Contains(s, m) {
				return false
			}
		}
		return true
	}
	for _, x := range a.b.auteurs() {
		if contient(x.nom) {
			g := a.rangAuteur(x)
			g.sous, g.valeur = "Auteur", pluriel(len(x.liste), "livre", "livres")
			r = append(r, g)
		}
	}
	for _, etat := range []int{enCours, aLire, lu} {
		for _, f := range a.b.parEtat(etat) {
			if contient(f.Titre + " " + f.Auteur) {
				r = append(r, a.rangLivre(f, true))
			}
		}
	}
	if a.b.etat.Mangas {
		for _, g := range a.rangsSeries() {
			if contient(g.titre) {
				r = append(r, g)
			}
		}
	}
	if len(e.q) > 3 {
		for _, p := range a.b.passages {
			if len(r) > 60 {
				break
			}
			if contient(p.Texte) {
				t, _ := a.b.nomme(p.Livre)
				f := a.b.fiches[p.Livre]
				r = append(r, rang{couv: p.Livre, titre: p.Texte, sous: "Passage, " + t, tap: func() {
					if f != nil {
						a.lireA(f, p)
					}
				}})
			}
		}
	}
	return r
}

// --- Écran de veille

// photoVeille tire au hasard une photo de veille, jamais deux fois de suite la même s'il y en a plusieurs.
func (a *App) photoVeille() *image.Gray {
	l := a.b.photos()
	rand.Shuffle(len(l), func(i, j int) { l[i], l[j] = l[j], l[i] })
	if i := slices.Index(l, a.photo); i >= 0 { // la précédente ne revient que si aucune autre n'est lisible
		l = append(slices.Delete(l, i, i+1), a.photo)
	}
	for _, c := range l {
		if g := cadrerPhoto(c); g != nil {
			a.photo = c
			return g
		}
	}
	return nil
}

// cadrerPhoto met une photo en gris sur tout l'écran.
func cadrerPhoto(c string) *image.Gray {
	f, err := os.Open(c)
	if err != nil {
		noter("photo de veille", err)
		return nil
	}
	defer f.Close()
	i, _, err := image.Decode(f)
	if err != nil {
		noter("photo de veille", c, err)
		return nil
	}
	g := remplirCadre(enGris(i), L, H)
	contraster(g)
	eclaircir(g, 165)
	tramer(g)
	return g
}

func (a *App) ecranVeille() {
	f := a.dernierLivre()
	if a.b.etat.Ecran == 3 {
		if g := a.photoVeille(); g != nil {
			a.t.coller(g, 0, 0, false)
			return
		}
	}
	if a.b.etat.Ecran == 2 {
		if _, ok := a.haut().(*Lecture); ok {
			return // la page reste affichée
		}
	}
	a.page()
	var courts []*Passage
	for _, p := range a.b.passages {
		if n := len(p.Texte); n > 40 && n < 420 {
			courts = append(courts, p)
		}
	}
	if f == nil && len(courts) == 0 { // liseuse neuve : un écran vide ferait croire à une panne
		a.txt(a.lit(22), 201, 272, "En veille", a.t.encre, 1)
		return
	}
	if f != nil && (a.b.etat.Ecran == 1 || len(courts) == 0) { // sans passage à montrer, la couverture
		w, h := tailles[1].w, tailles[1].h
		if g := a.b.couverture(f.Chemin, true); g != nil {
			a.t.coller(redimensionner(g, w*2, h*2), (L-2*w)/2, (H-2*h)/2, a.nuitOn)
		} else {
			a.couv(f.Chemin, f.Titre, 142, 180, true)
		}
		return
	}
	if len(courts) > 0 {
		p := courts[rand.IntN(len(courts))]
		l := envelopper(a.lit(23), p.propre(), float32(u(322)), 8)
		y := 113.0
		for _, s := range l {
			a.txt(a.lit(23), 40, y, s, a.t.encre, 0)
			y += 35
		}
		t, n := a.b.nomme(p.Livre)
		if a.b.fiches[p.Livre] != nil && n != "" {
			t = n + ", " + t
		}
		a.txt(a.atk(14), 40, y+6, a.atk(14).tronquer(t, float32(u(322))), a.t.moyen, 0)
	}
	if f != nil {
		a.couv(f.Chemin, f.Titre, 40, 450, false)
		a.txt(a.lit(17), 94, 471, a.lit(17).tronquer(f.Titre, float32(u(270))), a.t.encre, 0)
		a.txt(a.atk(13), 94, 491, pct(a.b.suivi(f.Chemin).Pct), a.t.moyen, 0)
	}
}
