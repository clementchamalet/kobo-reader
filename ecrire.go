package main

import (
	"image"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Edition : une modification faite sur la liseuse. Elle désigne ce qu'elle change par son contenu, pas par sa place, pour être
// rejouée telle quelle sur la version la plus récente de la note.
type Edition struct {
	Genre   string `json:"genre"`
	Chemin  string `json:"chemin"`
	Avant   string `json:"avant,omitempty"` // ligne d'origine, exacte
	Rang    int    `json:"rang,omitempty"`  // si plusieurs lignes sont identiques
	Apres   string `json:"apres,omitempty"`
	Section string `json:"section,omitempty"` // titre sous lequel poser une tâche
}

const (
	edCase  = "case"  // cocher ou décocher
	edLigne = "ligne" // corriger un paragraphe
	edTache = "tache" // nouvelle tâche
	edFin   = "fin"   // nouveau paragraphe à la fin
	edCreer = "creer" // nouvelle note
)

var reCase = regexp.MustCompile(`^(\s*(?:>\s?)*\s*[-*+]\s+\[)(.)(\])`)

// corpsTache : le texte d'une tâche sans sa case ni les dates et rappels ajoutés derrière.
func corpsTache(l string) string {
	l = reCase.ReplaceAllString(l, "")
	if i := strings.IndexAny(l, "📅⏰🔁⏳🛫✅"); i >= 0 {
		l = l[:i]
	}
	return lettres(l)
}

func placer(ls []string, i int, neuf ...string) string {
	return strings.Join(slices.Insert(ls, i, neuf...), "\n")
}

// jouer applique la modification à un texte. La rejouer une seconde fois ne change plus rien.
func (e *Edition) jouer(t string) string {
	ls := strings.Split(t, "\n")
	neuf := strings.Split(e.Apres, "\n")
	deja := e.Apres != "" && strings.Contains("\n"+t+"\n", "\n"+e.Apres+"\n")
	switch e.Genre {
	case edCase, edLigne:
		k, n := -1, 0
		for i, l := range ls {
			if l == e.Avant {
				if k = i; n == e.Rang {
					break
				}
				n++
			}
		}
		if k >= 0 {
			if e.Genre == edLigne && e.Apres == "" { // vidé : la ligne s'en va
				return strings.Join(slices.Delete(ls, k, k+1), "\n")
			}
			ls[k] = e.Apres
			return strings.Join(ls, "\n")
		}
		if e.Genre == edCase { // la tâche a reçu une date entre-temps, ou n'existe plus
			m, v := reCase.FindStringSubmatch(e.Apres), corpsTache(e.Avant)
			for i, l := range ls {
				if m != nil && v != "" && reCase.MatchString(l) && corpsTache(l) == v {
					ls[i] = reCase.ReplaceAllString(l, "${1}"+m[2]+"${3}")
					break
				}
			}
			return strings.Join(ls, "\n")
		}
		if deja || e.Apres == "" {
			return t
		}
		return finir(ls, e.Apres) // modifiée ailleurs aussi : les deux versions restent
	case edTache:
		if deja {
			return t
		}
		debut := 0
		if e.Section != "" {
			debut = slices.Index(ls, e.Section) + 1
		}
		for i := debut; i < len(ls); i++ {
			if reCase.MatchString(ls[i]) {
				return placer(ls, i, neuf...)
			}
			if debut > 0 && reTitreMd.MatchString(ls[i]) {
				break
			}
		}
		if debut > 0 {
			return placer(ls, debut, neuf...)
		}
		return finir(ls, e.Apres)
	case edFin:
		if deja {
			return t
		}
		return finir(ls, e.Apres)
	}
	return t
}

// finir ajoute un paragraphe avant le pied de la note : le dernier « --- », s'il n'a plus que des mots-clés, dates et liens après lui.
func finir(ls []string, p string) string {
	pied := len(ls)
	for i := len(ls) - 1; i > 0; i-- {
		if reFiletMd.MatchString(ls[i]) {
			pied = i
			break
		}
	}
	corps := strings.TrimRight(strings.Join(ls[:pied], "\n"), " \n")
	if corps != "" {
		corps += "\n\n"
	}
	corps += p + "\n"
	if pied < len(ls) {
		corps += "\n" + strings.Join(ls[pied:], "\n")
	}
	return corps
}

// rejouer applique toutes les modifications et rend les notes qui en sortent, sans toucher à la table d'origine.
func rejouer(notes map[string]*Note, eds []Edition) map[string]*Note {
	if len(eds) == 0 {
		return notes
	}
	r := maps.Clone(notes)
	if r == nil {
		r = map[string]*Note{}
	}
	ici := map[string]string{} // où sont passées les notes déplacées, ou créées sous un autre nom
	for i := range eds {
		e := &eds[i]
		p := e.Chemin
		if q := ici[p]; q != "" {
			p = q
		}
		if e.Genre == edCreer {
			if n := r[p]; n != nil && n.Texte != e.Apres {
				base := strings.TrimSuffix(p, ".md")
				for k := 2; r[p] != nil && r[p].Texte != e.Apres; k++ {
					p = base + " " + string(rune('0'+k)) + ".md"
				}
				ici[e.Chemin] = p
			}
			r[p] = &Note{Texte: e.Apres}
			continue
		}
		if r[p] == nil {
			for q := range r {
				if cleNote(q) == cleNote(p) {
					p = q
					ici[e.Chemin] = q
					break
				}
			}
		}
		n := r[p]
		if n == nil { // supprimée ailleurs : ce qui a été écrit ici n'est pas perdu pour autant
			if e.Genre != edCase && e.Apres != "" {
				r[p] = &Note{Texte: e.Apres + "\n"}
			}
			continue
		}
		if t := e.jouer(n.Texte); t != n.Texte {
			r[p] = &Note{Texte: t}
		}
	}
	return r
}

// messageNotes résume les notes modifiées pour le commit.
func messageNotes(l []string) string {
	var noms []string
	for _, p := range l {
		noms = append(noms, nomNote(p))
	}
	if len(noms) > 3 {
		return "✏️ liseuse: " + pluriel(len(noms), "note", "notes")
	}
	return "✏️ liseuse: " + strings.Join(noms, ", ")
}

// modifier enregistre une modification et la montre aussitôt ; elle partira avec le prochain échange.
func (a *App) modifier(e Edition) {
	c := a.coffre
	c.editions = append(c.editions, e)
	a.saleEd = true
	c.indexer()
}

// --- Clavier

var accents = map[string]string{"a": "àâäæ", "c": "ç", "e": "éèêë", "i": "îï", "n": "ñ", "o": "ôœö", "u": "ùûü", "y": "ÿ", "’": "'\"«»-",
	"-": "–_+=", ".": "…/@•", ",": "#*%&", "(": "[{<", ")": "]}>", "?": "€$£", "1": "½", "2": "²", "3": "³", "0": "°"}

type Clavier struct {
	chiffre   bool
	majuscule bool
	variantes []string // lettre tenue : ce qu'elle peut devenir
	secret    bool     // mot de passe : chiffres toujours visibles, touche des majuscules, tous les signes
}

var (
	secretLettres = []string{"1234567890", "azertyuiop", "qsdfghjklm", "wxcvbn"}
	secretSignes  = []string{"@#&_-+=%*/", ".,:;!?'\"()", "[]{}<>\\|^~", "`$€éèàçù"}
)

// dessiner pose le clavier en bas de l'écran. effacerTout répond à « Effacer » tenu ; variantes : tenir une lettre donne ses accents.
func (k *Clavier) dessiner(a *App, taper func(string), effacer, effacerTout func(), variantes, ligne bool, fin func()) {
	rangees, autre := clavierLettres[:], "123"
	switch {
	case k.secret && k.chiffre:
		rangees, autre = secretSignes, "abc"
	case k.secret:
		rangees, autre = secretLettres, "@#&"
	case k.chiffre:
		rangees, autre = clavierChiffres[:], "abc"
	}
	derniere := len(rangees) - 1
	sommet := 355 - 45*float64(derniere-2)
	a.t.remplir(rect(0, sommet, 402, 543-sommet), a.t.papier)
	a.trait(0, sommet, 402, 2, a.t.encre)
	a.zone(0, sommet, 402, 543-sommet, func() {
		if k.variantes != nil {
			k.variantes = nil
			a.montrer(menus)
		}
	})
	for i, r := range rangees {
		ls := strings.Split(r, "")
		if i == 0 && k.variantes != nil {
			ls = k.variantes
		}
		n := float64(len(ls))
		maj := i == derniere && k.secret && !k.chiffre
		if maj {
			n += 2
		}
		if i == derniere {
			n += 2
			if ligne && k.chiffre {
				n += 2
			}
		}
		x, y := 201-n*18.5, sommet+7+45*float64(i)
		if i == 0 && k.variantes != nil {
			a.t.remplir(rect(x, y+1, n*37, 42), a.t.encre)
		}
		if maj {
			g := a.t.encre
			if k.majuscule {
				a.t.remplir(rect(x+13, y+7, 48, 30), a.t.encre)
				g = a.t.papier
			}
			a.txt(a.atk(15), x+37, y+22, "Maj", g, 1)
			a.zone(x, y, 74, 45, func() { k.majuscule = !k.majuscule; a.montrer(menus) })
			x += 74
		}
		for _, c := range ls {
			g := a.t.encre
			if i == 0 && k.variantes != nil {
				g = a.t.papier
			} else if k.majuscule && !(k.secret && k.chiffre) {
				c = strings.ToUpper(c)
			}
			a.txt(a.atk(19), x+18.5, y+22, c, g, 1)
			z := zone{r: rect(x, y, 37, 45), tap: func() { k.variantes = nil; taper(c) }}
			if variantes && k.variantes == nil {
				z.tenir = func() {
					k.variantes = k.autour(c)
					a.montrer(menus)
				}
			}
			a.zones = append(a.zones, z)
			x += 37
		}
		if i == derniere {
			if ligne && k.chiffre {
				a.txt(a.atk(15), x+37, y+22, "Ligne", a.t.encre, 1)
				a.zone(x, y, 74, 45, func() { k.variantes = nil; taper("\n") })
				x += 74
			}
			a.txt(a.atk(15), x+37, y+22, "Effacer", a.t.encre, 1)
			a.zones = append(a.zones, zone{r: rect(x, y, 90, 45), tap: func() { k.variantes = nil; effacer() }, tenir: effacerTout})
		}
	}
	a.txt(a.atk(15), marge+4, 519, autre, a.t.encre, 0)
	a.zone(0, 497, 74, 46, func() { k.chiffre, k.variantes = !k.chiffre, nil; a.montrer(menus) })
	a.trait(94, 521, 190, 2, a.t.encre)
	a.zone(80, 497, 214, 46, func() { k.variantes = nil; taper(" ") })
	a.zone(300, 497, 102, 46, fin)
}

// autour : les accents d'une lettre, puis la même dans l'autre casse.
func (k *Clavier) autour(c string) []string {
	bas := strings.ToLower(c)
	r := strings.Split(accents[bas], "")
	if accents[bas] == "" {
		r = nil
	}
	if bas != c {
		for i := range r {
			r[i] = strings.ToUpper(r[i])
		}
	}
	switch {
	case bas != c:
		r = append(r, bas)
	case strings.ToUpper(c) != c:
		r = append(r, strings.ToUpper(c))
	}
	return r
}

// --- Éditeur : une tâche, un paragraphe ou une nouvelle note

type Editeur struct {
	k       Clavier
	ed      Edition
	prefixe string // tiret, case ou dièses, remis à l'enregistrement
	puce    string
	barre   bool // marque le paragraphe corrigé dans sa note
	avant   []Bloc
	apres   []Bloc
	bouton  string
	t       []rune
	pos     int
	depart  string
	dossier string // nouvelle note : on demande d'abord son nom
	nom     string
	nomme   bool
	sur     bool // abandon demandé une première fois
	garde   bool
	libre   bool // l'utilisateur a fait défiler : on ne ramène pas au curseur
	dy      int
	lignes  []ligneEd
	jeu     *jeu
	hautes  [2]*[]ligneEd // contexte déjà mis en lignes
}

type ligneEd struct {
	li     ligne
	y      int // haut de la ligne, en pixels depuis le début
	saisie bool
}

const (
	hautEd = 52.0
	basEd  = 350.0
)

func (e *Editeur) nouvelle() bool { return e.ed.Genre == edCreer }

// ecrireNote ouvre une nouvelle note dans un dossier du coffre.
func (a *App) ecrireNote(dossier string) {
	a.ouvrir(&Editeur{dossier: dossier, bouton: "Suite", ed: Edition{Genre: edCreer}})
}

var rePrefixe = regexp.MustCompile(`^\s*(?:>\s?)*\s*(?:#{1,6}\s+|[-*+]\s+(?:\[.\]\s+)?|\d{1,3}[.)]\s+|\[\^[^\]]+\]:\s+)?`)

// corriger ouvre une ligne de la note dans le clavier, curseur à la fin.
func (e *PageNote) corriger(a *App, src int) {
	brut := e.brut[src-1]
	x := &Editeur{bouton: "Garder", barre: true, prefixe: rePrefixe.FindString(brut), ed: Edition{Genre: edLigne, Chemin: e.chemin, Avant: brut, Rang: e.rang(src)}}
	x.t = []rune(brut[len(x.prefixe):])
	x.pos, x.depart = len(x.t), string(x.t)
	for i := range e.blocs {
		if e.blocs[i].src == src {
			x.puce = e.blocs[i].puce
			x.avant = contexte3(e.blocs[max(0, i-4):i])
			break
		}
	}
	a.ouvrir(x)
}

func contexte3(l []Bloc) (r []Bloc) {
	for _, b := range l {
		if b.genre != filet {
			r = append(r, b)
		}
	}
	return r
}

// rang : combien de lignes identiques précèdent celle-ci.
func (e *PageNote) rang(src int) (n int) {
	for _, l := range e.brut[:src-1] {
		if l == e.brut[src-1] {
			n++
		}
	}
	return n
}

// cocher bascule la case d'une ligne.
func (e *PageNote) cocher(a *App, src int) {
	l := e.brut[src-1]
	m := reCase.FindStringSubmatch(l)
	if m == nil {
		return
	}
	v := "x"
	if m[2] != " " {
		v = " "
	}
	a.modifier(Edition{Genre: edCase, Chemin: e.chemin, Avant: l, Rang: e.rang(src), Apres: reCase.ReplaceAllString(l, "${1}"+v+"${3}")})
	a.montrer(menus)
}

// ajouter : une tâche en haut de la section affichée si la note en contient, sinon un paragraphe à la fin.
func (e *PageNote) ajouter(a *App) {
	x := &Editeur{bouton: "Ajouter", ed: Edition{Genre: edFin, Chemin: e.chemin}}
	tache := func(b *Bloc) bool { return b.puce == "☐" || b.puce == "☑" }
	if !slices.ContainsFunc(e.blocs, func(b Bloc) bool { return tache(&b) }) {
		x.avant = contexte3(e.blocs[max(0, len(e.blocs)-4):])
		a.ouvrir(x)
		return
	}
	x.ed.Genre, x.prefixe, x.puce = edTache, "- [ ] ", "☐"
	debut := 0
	if e.n < len(e.pages) {
		debut = e.pages[e.n].debut
	}
	premier := len(e.blocs) // première tâche de la page
	for i := range e.blocs {
		if b := &e.blocs[i]; tache(b) && b.debut >= debut {
			premier = i
			break
		}
	}
	if premier == len(e.blocs) {
		for premier--; premier > 0 && !tache(&e.blocs[premier]); premier-- {
		}
	}
	tete := premier
	for tete >= 0 && (e.blocs[tete].genre != titre || e.blocs[tete].src == 0) {
		tete--
	}
	if tete >= 0 {
		x.ed.Section = e.brut[e.blocs[tete].src-1]
		x.avant = contexte3(e.blocs[max(0, tete-1) : tete+1])
	} else {
		x.avant = e.blocs[:1]
	}
	x.apres = contexte3(e.blocs[tete+1 : min(len(e.blocs), tete+13)])
	a.ouvrir(x)
}

// --- Saisie

// majuscule : en début de phrase, la lettre suivante en est une.
func (e *Editeur) debutDePhrase() bool {
	for i := e.pos - 1; i >= 0; i-- {
		switch {
		case e.t[i] == '\n':
			return true
		case unicode.IsSpace(e.t[i]):
			continue
		}
		return strings.ContainsRune(".!?…", e.t[i]) && i < e.pos-1
	}
	return true
}

func (e *Editeur) taper(a *App, s string) {
	if s == "\n" && !e.nomme && e.nouvelle() {
		return
	}
	r := []rune(s)
	if s == " " && e.k.chiffre && e.pos > 0 && !unicode.IsDigit(e.t[e.pos-1]) { // ponctuation posée : retour aux lettres
		e.k.chiffre = false
	}
	e.t = slices.Insert(e.t, e.pos, r...)
	e.pos += len(r)
	e.changer(a)
}

func (e *Editeur) changer(a *App) {
	e.sur, e.libre = false, false
	a.montrer(menus)
}

func (e *Editeur) effacer(a *App) {
	if e.pos > 0 {
		e.t = slices.Delete(e.t, e.pos-1, e.pos)
		e.pos--
		e.changer(a)
	}
}

// effacerMot répond à « Effacer » tenu.
func (e *Editeur) effacerMot(a *App) {
	i := e.pos
	for i > 0 && unicode.IsSpace(e.t[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(e.t[i-1]) {
		i--
	}
	e.t = slices.Delete(e.t, i, e.pos)
	e.pos = i
	e.changer(a)
}

func (e *Editeur) texte() string { return strings.TrimSpace(string(e.t)) }

// edition transforme la saisie en modification. Rien d'écrit, rien de changé : rien à faire.
func (e *Editeur) edition() (Edition, bool) {
	r, s := e.ed, e.texte()
	if e.nouvelle() {
		if !e.nomme {
			return r, false
		}
		s += "\n"
		r.Chemin = path.Join(e.dossier, e.nom+".md")
		r.Apres = s
		return r, true
	}
	if s == strings.TrimSpace(e.depart) {
		return r, false
	}
	if s != "" {
		ls := strings.Split(s, "\n")
		for i, l := range ls {
			if l = strings.TrimSpace(l); i == 0 || e.puce != "" && l != "" {
				l = e.prefixe + l
			}
			ls[i] = l
		}
		s = strings.Join(ls, "\n")
	}
	r.Apres = s
	return r, true
}

func (e *Editeur) noter(a *App) bool {
	r, ok := e.edition()
	if ok {
		e.ed = r
		a.modifier(r)
	}
	return ok
}

func (e *Editeur) valider(a *App) {
	if e.nouvelle() && !e.nomme {
		n := nomFiche(e.texte())
		if n == "" {
			return
		}
		if a.coffre.noms[strings.ToLower(n)] != "" {
			a.dire("Une note porte déjà ce nom")
			return
		}
		e.nom, e.nomme, e.bouton = n, true, "Garder"
		e.avant = []Bloc{{genre: titre, niveau: 3, align: gauche, note: true, respire: true, morceaux: []morceau{{texte: n}}}}
		e.t, e.pos, e.k, e.jeu = nil, 0, Clavier{}, nil
		a.montrer(menus)
		return
	}
	change := e.noter(a)
	e.garde = true
	a.enregistrer()
	a.pile = a.pile[:len(a.pile)-1]
	if e.nouvelle() {
		a.pile = append(a.pile, &PageNote{chemin: e.ed.Chemin})
	} else if n, ok := a.haut().(*PageNote); ok && change && e.ed.Genre == edFin {
		n.fin = true // montrer ce que l'on vient d'ajouter
	}
	a.montrer(menus)
}

func (e *Editeur) quitter(a *App) {
	if string(e.t) != e.depart && !e.sur || e.nomme && !e.sur {
		e.sur = true
		a.dire("Toucher encore pour abandonner")
		return
	}
	e.garde = true
	a.retour()
}

// fermer : la liseuse s'éteint ou passe à autre chose en pleine saisie ; le texte est gardé.
func (e *Editeur) fermer(a *App) {
	if !e.garde {
		e.garde = true
		e.noter(a)
		a.enregistrer()
	}
}

// --- Mise en place

func (e *Editeur) disposer(a *App) {
	j := a.jeuNotes()
	if e.jeu != j {
		e.jeu, e.hautes = j, [2]*[]ligneEd{}
	}
	composer := func(bs []Bloc) *[]ligneEd {
		var r []ligneEd
		y := 0
		for i := range bs {
			b := bs[i]
			if b.genre == titre && i > 0 {
				y += j.hauteur / 2
			}
			h := j.hauteur
			if b.genre == titre && b.niveau <= 3 {
				h = j.hauteur * 5 / 4
			}
			for _, li := range j.couper(&b) {
				r = append(r, ligneEd{li: li, y: y})
				y += h
			}
			if b.respire || b.genre == titre {
				y += j.hauteur / 3
			}
		}
		return &r
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if e.hautes[0] == nil {
		e.hautes = [2]*[]ligneEd{composer(e.avant), composer(e.apres)}
	}
	e.lignes = slices.Clone(*e.hautes[0])
	y := 0
	if n := len(e.lignes); n > 0 {
		y = e.lignes[n-1].y + j.hauteur
		if d := e.avant[len(e.avant)-1]; d.respire || d.genre == titre {
			y += j.hauteur / 2
		}
	}
	b := Bloc{note: true, align: gauche, puce: e.puce}
	if e.nouvelle() && !e.nomme {
		b.genre, b.niveau = titre, 3
	}
	debut := 0
	for i, s := range strings.Split(string(e.t), "\n") {
		b.debut, b.morceaux = debut, []morceau{{texte: s}}
		n := len([]rune(s))
		ls := j.couper(&b)
		if len(ls) == 0 {
			ls = []ligne{{debut: debut, fin: debut + n}}
			if i == 0 && b.puce != "" {
				ls[0].frags = []fragment{{x: float32(j.marge), t: b.puce, p: j.corps[0], debut: debut}}
			}
		}
		ls[0].debut = debut
		for _, li := range ls {
			e.lignes = append(e.lignes, ligneEd{li: li, y: y, saisie: true})
			y += j.hauteur
		}
		debut += n + 1
	}
	for _, l := range *e.hautes[1] {
		l.y += y
		e.lignes = append(e.lignes, l)
	}
	for i := range e.lignes {
		l := &e.lignes[i]
		l.li.base = l.y + j.hauteur*72/100
	}
}

func estPuce(f *fragment) bool { return f.l == 0 && f.t != "" }

// abscisse donne la place d'un caractère sur une ligne saisie.
func (e *Editeur) abscisse(li *ligne, pos int) float32 {
	x := float32(e.jeu.marge)
	if e.puce != "" {
		x += max(float32(u(18)), e.jeu.corps[0].largeur(e.puce+" "))
	}
	fin := li.debut
	for i := range li.frags {
		f := &li.frags[i]
		if estPuce(f) {
			continue
		}
		if pos < f.debut {
			break
		}
		n := len([]rune(f.t))
		x, fin = f.xDe(pos), f.debut+n
		if pos <= fin {
			return x
		}
	}
	return min(x+float32(pos-fin)*e.jeu.espace, float32(L-e.jeu.marge+u(6)))
}

// ligneDe : la ligne saisie où se trouve le curseur.
func (e *Editeur) ligneDe(pos int) int {
	r := -1
	for i := range e.lignes {
		if l := &e.lignes[i]; l.saisie && (r < 0 || l.li.debut <= pos) {
			r = i
		}
	}
	return r
}

func (e *Editeur) dessiner(a *App) {
	e.disposer(a)
	j := e.jeu
	h := u(basEd) - u(hautEd)
	c := e.ligneDe(e.pos)
	if !e.libre { // curseur visible, et le plus possible de ce qui précède
		y := e.lignes[c].y
		if y+j.hauteur-e.dy > h {
			e.dy = y + j.hauteur - h
		}
		if y-j.hauteur < e.dy {
			e.dy = max(0, y-j.hauteur)
		}
		suite := e.lignes[len(e.lignes)-1].y + j.hauteur
		if e.dy > 0 && suite-e.dy < h {
			e.dy = max(0, suite-h)
		}
	}
	a.page()
	a.chevron(marge-1, yHaut, a.t.encre)
	a.zone(0, 48, 402, 307, func() {})
	premiere := -1
	for i := range e.lignes {
		l := &e.lignes[i]
		if l.y < e.dy-2 || l.y+j.hauteur > e.dy+h+2 {
			continue
		}
		if premiere < 0 {
			premiere = i
		}
		n := len(a.zones)
		a.dessinerLignes(j, []ligne{l.li}, u(hautEd)-e.dy)
		a.zones = a.zones[:n]
		y := u(hautEd) - e.dy + l.y
		if !l.saisie {
			continue
		}
		if e.barre {
			a.t.remplir(image.Rect(u(marge-12), y, u(marge-12)+u(3), y+j.hauteur), a.t.encre)
		}
		a.zones = append(a.zones, zone{r: image.Rect(0, y, L, y+j.hauteur), tap: func() { e.viser(a, l) }})
		if i == c {
			x := int(e.abscisse(&l.li, e.pos))
			a.t.remplir(image.Rect(x, y+j.hauteur/8, x+max(3, u(1.6)), y+j.hauteur*7/8), a.t.encre)
		}
	}
	if e.nouvelle() && !e.nomme && len(e.t) == 0 {
		a.txt(a.lit(20), marge+6, hautEd+11, "Titre", a.t.clair, 0)
	}
	e.k.majuscule = !e.k.chiffre && e.debutDePhrase()
	e.k.dessiner(a, func(s string) { e.taper(a, s) }, func() { e.effacer(a) }, func() { e.effacerMot(a) }, true, e.nomme || !e.nouvelle(), func() { e.valider(a) })
	a.txt(a.atk(15), marge+largeur, 519, e.bouton, a.t.encre, 2)
	a.zone(0, 0, 90, haut, func() { e.quitter(a) }) // en dernier : prime sur le texte
}

// viser place le curseur sous le doigt.
func (e *Editeur) viser(a *App, l *ligneEd) {
	fin := len(e.t)
	for i := range e.lignes {
		if m := &e.lignes[i]; m.saisie && m.li.debut > l.li.debut {
			fin = m.li.debut - 1
			break
		}
	}
	mieux, d := l.li.debut, float32(1e9)
	for p := l.li.debut; p <= fin; p++ {
		x := e.abscisse(&l.li, p) - float32(a.touche.X)
		if x < 0 {
			x = -x
		}
		if x < d {
			mieux, d = p, x
		}
	}
	e.pos, e.libre, e.sur = min(mieux, len(e.t)), true, false
	a.montrer(vif)
}

func (e *Editeur) balayer(a *App, sens int) {
	pas := (u(basEd) - u(hautEd)) * 2 / 3
	suite := e.lignes[len(e.lignes)-1].y + e.jeu.hauteur - (u(basEd) - u(hautEd))
	e.dy, e.libre = borne(e.dy+sens*pas, 0, max(0, suite)), true
	a.montrer(menus)
}
