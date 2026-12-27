package main

import (
	"fmt"
	"image"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// --- Markdown d'Obsidian vers les blocs du moteur de lecture

var (
	reTitreMd   = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*$`)
	rePuceMd    = regexp.MustCompile(`^([ \t]*)([-*+]|\d{1,3}[.)])\s+(?:\[(.)\]\s+)?(.*)$`)
	reFiletMd   = regexp.MustCompile(`^\s*(?:-{3,}|\*{3,}|_{3,})\s*$`)
	reTableMd   = regexp.MustCompile(`^\s*\|?[\s:|-]*-{2,}[\s:|-]*$`)
	reAppelMd   = regexp.MustCompile(`^\[\^([^\]]+)\]`)
	reNoteMd    = regexp.MustCompile(`^\[\^([^\]]+)\]:\s*(.*)$`)
	reCitationM = regexp.MustCompile(`^\s*>\s?`)
	reEncart    = regexp.MustCompile(`^\[!\w+\][+-]?\s*`)
	reBaliseMd  = regexp.MustCompile(`^</?[a-zA-Z][^<>\n]*>`)
	reLienMd    = regexp.MustCompile(`^\[([^\[\]]*)\]\(([^()\s]*(?:\([^()]*\)[^()\s]*)*)(?:\s+"[^"]*")?\)`)
	rePiedMd    = regexp.MustCompile(`^(?:#[^\s#]+|\d{1,2}[-/.]\d{1,2}[-/.]\d{2,4}|\[\[[^\]]*\]\]|[\s·,|•-]+)+$`)
	reFilmMd    = regexp.MustCompile(`(?i)\.(?:mp[34]|mov|webm|m4a|wav|pdf)$`)
)

// enLigne lit gras, italique, surlignage et liens. cible donne la note visée par un [[lien]], ou rien.
func enLigne(s string, cible func(string) string) (r []morceau) {
	var st style
	var t strings.Builder
	vider := func() {
		if t.Len() > 0 {
			r = append(r, morceau{texte: t.String(), style: st})
			t.Reset()
		}
	}
	ouvert := map[string]style{}
	basculer := func(d string, b style) {
		vider()
		if ouvert[d] != 0 {
			delete(ouvert, d)
			st &^= b
		} else {
			ouvert[d] = b
			st |= b
		}
	}
	var avant rune = ' '
	for len(s) > 0 {
		switch {
		case s[0] == '\\' && len(s) > 1 && strings.IndexByte("\\`*_{}[]()#+-.!|~=<>\"'$", s[1]) >= 0:
			t.WriteByte(s[1])
			avant, s = rune(s[1]), s[2:]
			continue
		case strings.HasPrefix(s, "![["):
			if i := strings.Index(s, "]]"); i > 0 {
				c, _, _ := strings.Cut(s[3:i], "|")
				s = s[i+2:]
				if v := cible(c); v != "" {
					vider()
					r = append(r, morceau{nomNote(v), st, v})
				} else {
					t.WriteString("(" + map[bool]string{true: "image", false: "fichier"}[!reFilmMd.MatchString(c)] + ")")
				}
				continue
			}
		case strings.HasPrefix(s, "[["):
			if i := strings.Index(s, "]]"); i > 0 {
				c, alias, ok := strings.Cut(s[2:i], "|")
				if !ok {
					alias, _, _ = strings.Cut(c, "#")
					if alias == "" {
						alias = strings.TrimPrefix(c, "#")
					}
				}
				vider()
				r = append(r, morceau{norm.NFC.String(alias), st, cible(c)})
				s = s[i+2:]
				continue
			}
		case strings.HasPrefix(s, "[^"):
			if m := reAppelMd.FindStringSubmatch(s); m != nil {
				vider()
				r = append(r, morceau{texte: m[1], style: st | exposant})
				s = s[len(m[0]):]
				continue
			}
		case s[0] == '[' || strings.HasPrefix(s, "!["):
			if m := reLienMd.FindStringSubmatch(strings.TrimPrefix(s, "!")); m != nil {
				if s[0] == '!' {
					t.WriteString("(image)")
					s = s[1+len(m[0]):]
				} else {
					s = m[1] + s[len(m[0]):] // le texte du lien peut lui-même être en gras
				}
				continue
			}
		case s[0] == '<':
			if m := reBaliseMd.FindString(s); m != "" {
				if strings.HasPrefix(m, "<br") {
					t.WriteByte(' ')
				}
				s = s[len(m):]
				continue
			}
		case s[0] == '`':
			n := len(s) - len(strings.TrimLeft(s, "`"))
			if i := strings.Index(s[n:], s[:n]); i > 0 {
				t.WriteString(s[n : n+i])
				s = s[2*n+i:]
				avant = 'x'
				continue
			}
		case strings.HasPrefix(s, "%%"):
			if i := strings.Index(s[2:], "%%"); i >= 0 {
				s = s[i+4:]
				continue
			}
		case strings.HasPrefix(s, "~~"):
			s = s[2:]
			continue
		}
		pris := false
		for _, d := range []struct {
			d string
			b style
		}{{"**", gras}, {"__", gras}, {"==", gras}, {"*", italique}, {"_", italique}} {
			q, ok := strings.CutPrefix(s, d.d)
			if !ok {
				continue
			}
			suivant := ' '
			for _, x := range q {
				suivant = x
				break
			}
			mot := func(x rune) bool { return unicode.IsLetter(x) || unicode.IsDigit(x) }
			if ouvert[d.d] != 0 {
				if unicode.IsSpace(avant) && !unicode.IsSpace(suivant) || d.d[0] == '_' && mot(suivant) {
					continue
				}
			} else if unicode.IsSpace(suivant) || !strings.Contains(q, d.d) || d.d[0] == '_' && mot(avant) {
				continue
			}
			basculer(d.d, d.b)
			s, pris = q, true
			break
		}
		if pris {
			continue
		}
		x, n := utf8.DecodeRuneInString(s)
		t.WriteRune(x)
		avant, s = x, s[n:]
	}
	vider()
	return r
}

func brut(ms []morceau) string {
	b := Bloc{morceaux: ms}
	return b.texte()
}

// Une ligne qui n'est qu'une image ou une vidéo ne se corrige pas ici.
var reSeulFichier = regexp.MustCompile(`^\s*!\[(\[[^\]]*\]\]|[^\]]*\]\([^)]*\))\s*$`)

// markdown met une note en blocs. Son pied (mots-clés, date, liens) n'est pas répété : les liens sont en bas, sous « Notes liées ».
func markdown(s string, cible func(string) string) (bs []Bloc) {
	s = norm.NFC.String(strings.ReplaceAll(s, "\r\n", "\n"))
	sautees := 0
	if r, ok := strings.CutPrefix(s, "---\n"); ok { // propriétés
		if i := strings.Index(r, "\n---"); i >= 0 {
			sautees = 1 + strings.Count(r[:i+4], "\n")
			s = r[i+4:]
		}
	}
	ls := strings.Split(s, "\n")
	nums := make([]int, len(ls))
	for i := range nums {
		nums[i] = sautees + i + 1
	}
	pied := len(ls)
	for i := len(ls) - 1; i >= 0; i-- {
		if reFiletMd.MatchString(ls[i]) {
			pied = i
			break
		}
	}
	var suite []string
	var numsSuite []int
	if pied < len(ls) {
		for i, l := range ls[pied+1:] {
			if l = strings.TrimSpace(l); l != "" && !rePiedMd.MatchString(l) {
				suite, numsSuite = append(suite, l), append(numsSuite, nums[pied+1+i])
			}
		}
		ls, nums = ls[:pied], nums[:pied]
		if len(suite) > 0 {
			ls, nums = append(append(ls, "---"), suite...), append(append(nums, 0), numsSuite...)
		}
	}
	dernier := func() *Bloc {
		if len(bs) == 0 {
			return nil
		}
		return &bs[len(bs)-1]
	}
	src := 0 // ligne d'origine ; 0 pour ce qui ne se corrige pas ici : tableaux, code, images
	poser := func(b Bloc, t string) {
		b.note, b.align, b.src = true, gauche, src
		if reSeulFichier.MatchString(t) {
			b.src = 0
		}
		b.morceaux = append(b.morceaux, enLigne(strings.TrimSpace(t), cible)...)
		if strings.TrimSpace(brut(b.morceaux)) != "" {
			bs = append(bs, b)
		}
	}
	for i := 0; i < len(ls); i++ {
		src = nums[i]
		l := strings.TrimRight(ls[i], " \t")
		t := strings.TrimSpace(l)
		cite := 0
		for reCitationM.MatchString(l) {
			l = reCitationM.ReplaceAllString(l, "")
			cite++
		}
		if cite > 0 {
			t = strings.TrimSpace(l)
			if m := reEncart.FindString(t); m != "" {
				if t = t[len(m):]; t != "" {
					t = "**" + t + "**"
				}
				l = t
			}
		}
		switch {
		case t == "":
			if b := dernier(); b != nil && b.genre == paragraphe {
				b.respire = true
			}
		case strings.HasPrefix(t, "```") || strings.HasPrefix(t, "$$") && len(t) == 2:
			for i++; i < len(ls) && !strings.HasPrefix(strings.TrimSpace(ls[i]), t[:2]); i++ {
				if c := strings.TrimRight(ls[i], " \t"); c != "" {
					c = strings.ReplaceAll(strings.ReplaceAll(c, "\t", "    "), " ", "\u00a0")
					bs = append(bs, Bloc{note: true, align: gauche, morceaux: []morceau{{texte: c}}})
				}
			}
			if b := dernier(); b != nil {
				b.respire = true
			}
		case reTitreMd.MatchString(l):
			m := reTitreMd.FindStringSubmatch(l)
			poser(Bloc{genre: titre, niveau: 4}, strings.NewReplacer("**", "", "==", "").Replace(m[2]))
		case reFiletMd.MatchString(l):
			bs = append(bs, Bloc{genre: filet, note: true})
		case reNoteMd.MatchString(l):
			m := reNoteMd.FindStringSubmatch(l)
			poser(Bloc{puce: m[1]}, m[2])
		case strings.Contains(l, "|") && i+1 < len(ls) && strings.Contains(ls[i+1], "|") && reTableMd.MatchString(ls[i+1]):
			tetes := cellules(l)
			src = 0
			for i += 2; i < len(ls) && strings.Contains(ls[i], "|"); i++ {
				for k, c := range cellules(ls[i]) {
					if c == "" {
						continue
					}
					switch {
					case k == 0:
						c = "**" + strings.Trim(c, "*") + "**"
					case k < len(tetes) && tetes[k] != "":
						c = "*" + strings.Trim(tetes[k], "*") + " :* " + c
					}
					poser(Bloc{}, c)
				}
				if b := dernier(); b != nil {
					b.respire = true
				}
			}
			i--
		case rePuceMd.MatchString(l):
			m := rePuceMd.FindStringSubmatch(l)
			p := "•"
			if m[3] != "" {
				p = "☑"
				if m[3] == " " {
					p = "☐"
				}
			} else if m[2][0] >= '0' && m[2][0] <= '9' {
				p = m[2]
			}
			n := len(strings.ReplaceAll(m[1], "\t", "  ")) / 2
			poser(Bloc{puce: p, retrait: min(n, 4), cite: cite}, m[4])
		default:
			poser(Bloc{cite: cite, retrait: decalage(l)}, t)
		}
	}
	pos := 0
	for i := range bs { // positions, nécessaires à la mise en pages
		bs[i].debut = pos
		pos += len([]rune(bs[i].texte())) + 1
	}
	for len(bs) > 0 && bs[len(bs)-1].genre == filet {
		bs = bs[:len(bs)-1]
	}
	return bs
}

// decalage : une ligne qui commence par une tabulation, comme la page sous une citation.
func decalage(l string) int {
	if strings.HasPrefix(l, "\t") || strings.HasPrefix(l, "    ") {
		return 1
	}
	return 0
}

func cellules(l string) []string {
	const barre = "\x00"
	l = strings.ReplaceAll(strings.TrimSpace(l), `\|`, barre)
	c := strings.Split(strings.TrimSuffix(strings.TrimPrefix(l, "|"), "|"), "|")
	for i := range c {
		c[i] = strings.TrimSpace(strings.ReplaceAll(c[i], barre, "|"))
	}
	return c
}

// --- Dessin

// jeuNotes : les polices de lecture, avec les marges des menus.
func (a *App) jeuNotes() *jeu {
	if a.jn == nil || a.jn.Texte != a.b.etat.Texte {
		j := nouveauJeu(a.b.etat.Texte)
		j.marge, j.haut = u(marge), u(haut)+u(2)
		j.lignes = (u(530) - j.haut) / j.hauteur
		a.jn = j
	}
	return a.jn
}

// dessinerLignes pose des lignes décalées de dy ; les liens sont soulignés et ouvrent leur note.
func (a *App) dessinerLignes(j *jeu, ls []ligne, dy int) {
	for i := range ls {
		li := &ls[i]
		y := li.base + dy
		g := a.t.encre
		if li.gris {
			g = a.t.moyen
		}
		for n := range li.frags {
			f := &li.frags[n]
			if f.t == "☐" || f.t == "☑" {
				c := j.hauteur * 9 / 20
				r := image.Rect(int(f.x), y-c+u(1), int(f.x)+c, y+u(1))
				a.t.cadre(r, max(2, u(1)), a.t.encre)
				if f.t == "☑" {
					a.t.remplir(r.Inset(u(2.6)), a.t.encre)
				}
				continue
			}
			a.t.ecrire(f.p, f.x, y+f.haut, f.t, g)
			if f.lien == "" || n > 0 && li.frags[n-1].lien == f.lien {
				continue
			}
			k := n
			for k+1 < len(li.frags) && li.frags[k+1].lien == f.lien {
				k++
			}
			x1 := li.frags[k].x + li.frags[k].l
			a.t.remplir(image.Rect(int(f.x), y+u(3.4), int(x1), y+u(3.4)+max(1, u(0.7))), a.t.encre)
			a.zones = append(a.zones, zone{r: image.Rect(int(f.x)-u(8), y-j.hauteur*3/4, int(x1)+u(8), y+j.hauteur*2/5), tap: func() { a.ouvrirNote(f.lien) }})
		}
	}
}

// --- Onglet Notes : les dossiers du coffre

func (a *App) notes() Ecran {
	c := a.coffre
	c.charger()
	return &Liste{onglet: ongletNotes, notes: true, h: 55.5, plus: func() { a.ecrireNote("") }, source: func() []rang { return a.rangsDossier("") },
		vide: func() string {
			if c.fait != nil {
				return "Réception de tes notes"
			}
			return c.resume()
		}}
}

func (a *App) rangsDossier(d string) (r []rang) {
	ds, ns := a.coffre.contenu(d)
	for _, x := range ds {
		r = append(r, rang{sansCouv: true, titre: nomDossier(x), valeur: versAilleurs, tap: func() {
			a.ouvrir(&Liste{onglet: ongletNotes, notes: true, retour: true, h: 55.5, plus: func() { a.ecrireNote(x) }, source: func() []rang { return a.rangsDossier(x) }})
		}})
	}
	for _, x := range ns {
		r = append(r, rang{sansCouv: true, titre: nomNote(x), tap: func() { a.ouvrirNote(x) }})
	}
	return r
}

// ouvrirNotes montre ce que l'on a déjà, et va voir s'il y a du nouveau si la dernière fois date un peu.
func (a *App) ouvrirNotes() {
	a.pile = []Ecran{a.notes()}
	c := a.coffre
	if time.Since(time.Unix(c.d.Vu, 0)) > 10*time.Minute && c.aLHeure() {
		a.synchroniser()
	}
	a.montrer(menus)
}

// --- Une note

type PageNote struct {
	chemin string
	j      *jeu
	source *Note
	brut   []string // lignes d'origine
	blocs  []Bloc
	fin    bool // montrer la dernière page de texte
	pages  []Page
	liees  []string
	bas    []bandeLiees // une par page, vide si elle n'a que du texte
	n      int
}

// bandeLiees : quelles notes liées une page montre, et à partir de quelle hauteur.
type bandeLiees struct {
	de, a int
	y     float64
}

const rangLiee = 46.0

func (a *App) ouvrirNote(p string) {
	if a.coffre.vues[p] != nil {
		a.ouvrir(&PageNote{chemin: p})
	}
}

func (e *PageNote) composer(a *App) {
	n := a.coffre.vues[e.chemin]
	if n == nil { // supprimée depuis
		n = &Note{}
	}
	e.j, e.source = a.jeuNotes(), n
	bs := append([]Bloc{{genre: titre, niveau: 3, align: gauche, note: true, respire: true, morceaux: []morceau{{texte: nomNote(e.chemin)}}}}, markdown(n.Texte, a.coffre.cible)...)
	e.blocs, e.brut = bs, strings.Split(n.Texte, "\n")
	e.pages = e.j.composer(bs, func(string) image.Point { return image.Point{} })
	e.liees = a.coffre.liees(e.chemin)
	e.bas = make([]bandeLiees, len(e.pages))
	if e.fin {
		e.n, e.fin = len(e.pages)-1, false
	}
	if len(e.liees) == 0 {
		return
	}
	fin := haut
	d := &e.pages[len(e.pages)-1]
	if k := len(d.lignes); k > 0 {
		fin = float64(d.lignes[k-1].base)*402/L + 14
	}
	const pied, tete = 533.0, 24.0
	i := 0
	if libre := int((pied - fin - tete) / rangLiee); libre >= min(len(e.liees), 3) { // en bas de la dernière page
		i = min(libre, len(e.liees))
		e.bas[len(e.bas)-1] = bandeLiees{0, i, pied - rangLiee*float64(i)}
	}
	for parPage := 10; i < len(e.liees); i += parPage {
		e.pages = append(e.pages, Page{})
		e.bas = append(e.bas, bandeLiees{i, min(i+parPage, len(e.liees)), haut + tete})
	}
}

func (e *PageNote) dessiner(a *App) {
	if e.source == nil || e.source != a.coffre.vues[e.chemin] || e.j != a.jeuNotes() {
		e.composer(a)
	}
	a.page()
	e.n = borne(e.n, 0, len(e.pages)-1)
	a.zone(0, 0, 402, 543, func() { e.balayer(a, 1) })
	a.zone(0, 0, 134, 543, func() { e.balayer(a, -1) })
	a.flecheRetour()
	a.folioDe(marge+largeur-37, e.n, len(e.pages), func() { e.balayer(a, 1) })
	a.plus(yHaut, func() { e.ajouter(a) })
	pg := &e.pages[e.n]
	for _, y := range pg.filets {
		a.t.remplir(image.Rect(u(marge), y, u(marge)+u(40), y+2), a.t.moyen)
	}
	a.dessinerLignes(e.j, pg.lignes, 0)
	for i := range pg.lignes {
		li := &pg.lignes[i]
		if k := len(li.frags); k > 0 && li.src > 0 && (li.frags[k-1].t == "☐" || li.frags[k-1].t == "☑") {
			x := int(li.frags[k-1].x)
			a.zones = append(a.zones, zone{r: image.Rect(x-u(27), li.base-e.j.hauteur, x+u(30), li.base+e.j.hauteur/3), tap: func() { e.cocher(a, li.src) }})
		}
	}
	b := e.bas[e.n]
	if b.a == b.de {
		return
	}
	a.txt(a.atk(13), marge, b.y-11, "Notes liées", a.t.moyen, 0)
	p := a.lit(17)
	for i, x := range e.liees[b.de:b.a] {
		y := b.y + rangLiee*float64(i)
		if i > 0 {
			a.trait(marge, y, largeur, 0.5, a.t.clair)
		}
		a.txt(p, marge, y+rangLiee/2, p.tronquer(nomNote(x), float32(u(largeur-20))), a.t.encre, 0)
		a.suite(marge+largeur-2, y+rangLiee/2, a.t.encre)
		a.zone(0, y, 402, rangLiee, func() { a.ouvrirNote(x) })
	}
}

// tenu : le doigt posé longtemps sur un paragraphe l'ouvre dans le clavier.
func (e *PageNote) tenu(a *App, _, y int, fin bool) {
	if fin || e.n >= len(e.pages) {
		return
	}
	for _, li := range e.pages[e.n].lignes {
		if li.src > 0 && y > li.base-e.j.hauteur*3/4 && y <= li.base+e.j.hauteur/4 {
			e.corriger(a, li.src)
			return
		}
	}
}

func (e *PageNote) balayer(a *App, sens int) {
	if n := e.n + sens; n >= 0 && n < len(e.pages) {
		e.n = n
		a.montrer(page)
	}
}

// --- Un mot dans tous les passages et toutes les notes

type mention struct {
	bloc Bloc
	sous string
	tap  func()
}

type Mentions struct {
	mot    string
	l      []mention
	j      *jeu
	lignes [][]ligne
	debuts []int
	n      int
}

// replier : minuscule sans accent, assez pour comparer deux mots français sans passer par une vraie décomposition.
func replier(r rune) rune {
	if r < 128 {
		if r >= 'A' && r <= 'Z' {
			r += 32
		}
		return r
	}
	switch r = unicode.ToLower(r); r {
	case 'à', 'â', 'ä', 'á', 'ã':
		return 'a'
	case 'é', 'è', 'ê', 'ë':
		return 'e'
	case 'î', 'ï', 'í':
		return 'i'
	case 'ô', 'ö', 'ó', 'õ':
		return 'o'
	case 'ù', 'û', 'ü', 'ú':
		return 'u'
	case 'ç':
		return 'c'
	case 'ñ':
		return 'n'
	}
	return r
}

func radical(m []rune) string {
	r := make([]rune, len(m))
	for i, x := range m {
		r[i] = replier(x)
	}
	if n := len(r); n > 3 && (r[n-1] == 's' || r[n-1] == 'x') { // singulier et pluriel
		r = r[:n-1]
	}
	return string(r)
}

// chercherMot donne la place du mot dans t, en caractères, ou -1.
func chercherMot(t []rune, rad string) (int, int) {
	lettre := func(r rune) bool { return unicode.IsLetter(r) || r == '-' }
	premier := []rune(rad)[0]
	for i := 0; i < len(t); i++ {
		if !lettre(t[i]) {
			continue
		}
		k := i
		for k < len(t) && lettre(t[k]) {
			k++
		}
		if replier(t[i]) == premier && k-i <= len(rad)+1 && radical(t[i:k]) == rad {
			return i, k
		}
		i = k
	}
	return -1, -1
}

// extrait garde la phrase qui entoure le mot, et le met en gras.
func extrait(t []rune, a, z int) []morceau {
	const autour = 130
	d, f := 0, len(t)
	debut, fin := "", ""
	if a > autour {
		d, debut = a-autour, "… "
		for i := a - 1; i > a-autour; i-- {
			if strings.ContainsRune(".!?…\n", t[i]) && i+1 < len(t) && unicode.IsSpace(t[i+1]) {
				d, debut = i+2, ""
				break
			}
		}
		for debut != "" && d < a && !unicode.IsSpace(t[d-1]) {
			d++
		}
	}
	if f-z > autour {
		f, fin = z+autour, " …"
		for i := z; i < z+autour; i++ {
			if strings.ContainsRune(".!?\n", t[i]) && i > z+autour/2 {
				f, fin = i+1, ""
				break
			}
		}
		for fin != "" && f > z && !unicode.IsSpace(t[f]) {
			f--
		}
	}
	propre := func(r []rune) string { return strings.ReplaceAll(string(r), "\n", " ") }
	return []morceau{{texte: debut + strings.TrimLeft(propre(t[d:a]), " ")}, {texte: string(t[a:z]), style: gras}, {texte: strings.TrimRight(propre(t[z:f]), " ") + fin}}
}

// mentions cherche le mot dans les passages soulignés, les plus récents d'abord, puis dans les notes. sauf : l'endroit d'où l'on vient.
func (a *App) mentions(mot string, sauf func(*Passage) bool) (r []mention) {
	rad := radical([]rune(mot))
	if rad == "" {
		return nil
	}
	vus := map[string]bool{}
	ps := slices.Clone(a.b.passages)
	slices.SortStableFunc(ps, func(p, q *Passage) int { return int(borne(float64(q.Date-p.Date), -1, 1)) })
	for _, p := range ps {
		t := []rune(p.propre())
		i, k := chercherMot(t, rad)
		if i < 0 || sauf(p) {
			continue
		}
		vus[lettres(string(t[:min(len(t), 80)]))] = true
		titre, _ := a.b.nomme(p.Livre)
		m := mention{bloc: Bloc{note: true, align: gauche, morceaux: extrait(t, i, k)}, sous: titre}
		if f := a.b.fiches[p.Livre]; f != nil {
			m.tap = func() { a.lireA(f, p) }
		}
		r = append(r, m)
	}
	if !a.b.etat.Notes {
		return r
	}
	c := a.coffre
	c.charger()
	var ns []mention
	for p, n := range c.vues {
		for l := range strings.SplitSeq(n.Texte, "\n") {
			if i, _ := chercherMot([]rune(l), rad); i < 0 {
				continue
			}
			bs := markdown(l, c.cible)
			if len(bs) == 0 {
				continue
			}
			t := []rune(bs[0].texte())
			i, k := chercherMot(t, rad)
			if s := strings.TrimLeft(string(t), "\"« "); i < 0 || vus[lettres(string([]rune(s)[:min(len([]rune(s)), 80)]))] {
				continue // la citation est déjà là, prise dans le livre
			}
			ns = append(ns, mention{bloc: Bloc{note: true, align: gauche, morceaux: extrait(t, i, k)}, sous: nomNote(p), tap: func() { a.ouvrirNote(p) }})
			break
		}
	}
	slices.SortFunc(ns, func(x, y mention) int { return strings.Compare(strings.ToLower(x.sous), strings.ToLower(y.sous)) })
	return append(r, ns...)
}

func (e *Mentions) dessiner(a *App) {
	a.page()
	j := a.jeuNotes()
	inter := float64(j.hauteur) * 402 / L
	if e.j != j {
		e.j, e.lignes, e.debuts = j, nil, nil
		y := 999.0
		for i := range e.l {
			j.mu.Lock()
			ls := j.couper(&e.l[i].bloc)
			j.mu.Unlock()
			ls = ls[:min(len(ls), 9)]
			e.lignes = append(e.lignes, ls)
			h := inter*float64(len(ls)) + 40
			if y+h > 535 {
				e.debuts, y = append(e.debuts, i), haut
			}
			y += h
		}
	}
	e.n = borne(e.n, 0, max(0, len(e.debuts)-1))
	a.zone(0, 0, 402, 543, func() { e.balayer(a, 1) })
	a.flecheRetour()
	p := a.lit(20)
	a.txt(p, marge+18, yHaut, p.tronquer(e.mot, float32(u(230))), a.t.encre, 0)
	if len(e.debuts) == 0 {
		return
	}
	fin := len(e.l)
	if e.n+1 < len(e.debuts) {
		fin = e.debuts[e.n+1]
	}
	y := haut
	for i := e.debuts[e.n]; i < fin; i++ {
		m, ls := &e.l[i], e.lignes[i]
		h := inter*float64(len(ls)) + 40
		if y > haut {
			a.trait(marge, y, largeur, 0.5, a.t.clair)
		}
		for k := range ls {
			ls[k].base = int(float64(j.hauteur) * (float64(k) + 0.72))
		}
		a.dessinerLignes(j, ls, u(y+8))
		q := a.atk(13)
		a.txt(q, marge, y+8+inter*float64(len(ls))+11, q.tronquer(m.sous, float32(u(largeur))), a.t.moyen, 0)
		if m.tap != nil {
			a.zone(0, y, 402, h, m.tap)
		}
		y += h
	}
	a.folio(e.n, len(e.debuts), func() { e.balayer(a, 1) })
}

func (e *Mentions) balayer(a *App, sens int) {
	if n := len(e.debuts); n > 1 {
		e.n = (e.n + sens + n) % n
		a.montrer(page)
	}
}

// --- Dates

var moisLongs = [...]string{"janvier", "février", "mars", "avril", "mai", "juin", "juillet", "août", "septembre", "octobre", "novembre", "décembre"}

func dateLongue(t time.Time, annee bool) string {
	j := fmt.Sprint(t.Day())
	if t.Day() == 1 {
		j = "1er"
	}
	s := j + " " + moisLongs[t.Month()-1]
	if annee {
		s += fmt.Sprint(" ", t.Year())
	}
	return s
}

// periode : « Du 3 au 27 décembre ».
func periode(debut, fin time.Time) string {
	annee := debut.Year() != fin.Year() || fin.Year() != time.Now().Year()
	switch {
	case debut.IsZero():
		return "Fini le " + dateLongue(fin, annee && fin.Year() != time.Now().Year())
	case debut.Year() == fin.Year() && debut.YearDay() == fin.YearDay():
		return "Le " + dateLongue(fin, annee)
	case debut.Year() == fin.Year() && debut.Month() == fin.Month():
		return "Du " + strings.Fields(dateLongue(debut, false))[0] + " au " + dateLongue(fin, annee)
	}
	return "Du " + dateLongue(debut, debut.Year() != fin.Year()) + " au " + dateLongue(fin, annee)
}
