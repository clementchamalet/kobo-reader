package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	_ "golang.org/x/image/webp"
	"golang.org/x/net/html"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/unicode/norm"
)

const maxFichier = 64 << 20 // aucun fichier interne plus gros n'est lu

type style uint8

const (
	italique style = 1 << iota
	gras
	exposant
)

type morceau struct {
	texte string
	style style
	lien  string // « fichier#ancre » d'un appel de note, ou chemin d'une note Obsidian
}

type genre uint8

const (
	paragraphe genre = iota
	titre
	figure
	filet
)

type alignement uint8

const (
	justifie alignement = iota
	gauche
	centre
	droite
)

// Bloc : un paragraphe, un titre, une image ou un filet.
type Bloc struct {
	genre    genre
	niveau   int
	morceaux []morceau
	align    alignement
	alinea   bool
	cite     int  // niveaux de retrait
	saut     bool // commence une page
	image    string
	debut    int // position du premier caractère dans le chapitre
	ancres   []string
	respire  bool // un blanc le sépare du suivant
	// Notes Obsidian : espacements serrés, listes.
	note    bool
	puce    string
	retrait int // niveaux de liste
	src     int // ligne d'origine dans la note, à partir de 1
}

func (b *Bloc) texte() string {
	var s strings.Builder
	for _, m := range b.morceaux {
		s.WriteString(m.texte)
	}
	return s.String()
}

type entree struct {
	titre    string
	niveau   int
	chapitre int
	ancre    string
	debut    int
}

// Livre ouvert. Le chapitre est un fichier de l'épine de l'EPUB.
type Livre struct {
	z            *zip.ReadCloser
	fichiers     map[string]*zip.File
	base         string
	titre        string
	auteur       string
	langue       string
	couverture   string
	epine        []string
	poids        []int64
	total        int64
	sommaireBrut []entree
	css          sync.Map // feuille -> []regle
	dims         sync.Map // image -> image.Point
}

type opf struct {
	Meta struct {
		Titre   []string `xml:"title"`
		Auteurs []string `xml:"creator"`
		Langue  string   `xml:"language"`
		Metas   []struct {
			Nom     string `xml:"name,attr"`
			Contenu string `xml:"content,attr"`
		} `xml:"meta"`
	} `xml:"metadata"`
	Items []struct {
		ID    string `xml:"id,attr"`
		Href  string `xml:"href,attr"`
		Type  string `xml:"media-type,attr"`
		Props string `xml:"properties,attr"`
	} `xml:"manifest>item"`
	Epine struct {
		Toc  string `xml:"toc,attr"`
		Refs []struct {
			ID       string `xml:"idref,attr"`
			Lineaire string `xml:"linear,attr"`
		} `xml:"itemref"`
	} `xml:"spine"`
}

func decoder(b []byte, v any) error {
	d := xml.NewDecoder(bytes.NewReader(utf8Sur(b)))
	d.Strict = false
	d.Entity = xml.HTMLEntity
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	return d.Decode(v)
}

// utf8Sur : tout est en UTF-8, sauf de vieux fichiers en UTF-16 ou windows-1252.
func utf8Sur(b []byte) []byte {
	if len(b) > 1 && (b[0] == 0xff && b[1] == 0xfe || b[0] == 0xfe && b[1] == 0xff) {
		petit := b[0] == 0xff
		var u []uint16
		for i := 2; i+1 < len(b); i += 2 {
			if petit {
				u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
			} else {
				u = append(u, uint16(b[i+1])|uint16(b[i])<<8)
			}
		}
		return []byte(string(utf16.Decode(u)))
	}
	if !utf8.Valid(b) {
		if d, err := charmap.Windows1252.NewDecoder().Bytes(b); err == nil {
			return d
		}
	}
	return b
}

func ouvrirLivre(chemin string) (*Livre, error) {
	z, err := zip.OpenReader(chemin)
	if err != nil {
		return nil, err
	}
	l := &Livre{z: z, fichiers: map[string]*zip.File{}}
	for _, f := range z.File {
		l.fichiers[f.Name] = f
	}
	if err := l.charger(); err != nil {
		z.Close()
		return nil, err
	}
	return l, nil
}

func (l *Livre) fermer() { l.z.Close() }

func (l *Livre) lire(nom string) ([]byte, error) {
	f := l.fichiers[nom]
	if f == nil {
		for n, g := range l.fichiers { // certains EPUB se trompent de casse
			if strings.EqualFold(n, nom) {
				f = g
				break
			}
		}
	}
	if f == nil {
		return nil, errors.New("absent du livre : " + nom)
	}
	return extraire(f)
}

func resoudre(base, href string) (string, string) {
	href, ancre, _ := strings.Cut(href, "#")
	if d, err := url.PathUnescape(href); err == nil {
		href = d
	}
	if href == "" {
		return base, ancre
	}
	return path.Clean(path.Join(path.Dir(base), href)), ancre
}

func (l *Livre) charger() error {
	b, err := l.lire("META-INF/container.xml")
	if err != nil {
		return err
	}
	var c struct {
		Racines []struct {
			Chemin string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	if err := decoder(b, &c); err != nil || len(c.Racines) == 0 {
		return errors.New("EPUB sans sommaire technique")
	}
	l.base = c.Racines[0].Chemin
	if b, err = l.lire(l.base); err != nil {
		return err
	}
	var o opf
	if err := decoder(b, &o); err != nil {
		return err
	}
	if len(o.Meta.Titre) > 0 {
		l.titre = espaces(o.Meta.Titre[0])
	}
	if len(o.Meta.Auteurs) > 0 {
		l.auteur = espaces(o.Meta.Auteurs[0])
	}
	l.langue = strings.ToLower(o.Meta.Langue)
	href, types, nav := map[string]string{}, map[string]string{}, ""
	idCouv := ""
	for _, m := range o.Meta.Metas {
		if m.Nom == "cover" {
			idCouv = m.Contenu
		}
	}
	for _, i := range o.Items {
		href[i.ID], _ = resoudre(l.base, i.Href)
		types[i.ID] = i.Type
		if strings.Contains(i.Props, "nav") {
			nav = href[i.ID]
		}
		estImage := strings.HasPrefix(i.Type, "image/")
		if estImage && (strings.Contains(i.Props, "cover-image") || i.ID == idCouv) {
			l.couverture = href[i.ID]
		}
	}
	if l.couverture == "" {
		for _, i := range o.Items {
			s := strings.ToLower(i.ID + i.Href)
			if strings.HasPrefix(i.Type, "image/") && (strings.Contains(s, "cover") || strings.Contains(s, "couv")) {
				l.couverture = href[i.ID]
				break
			}
		}
	}
	for _, r := range o.Epine.Refs {
		n := href[r.ID]
		if f := l.fichiers[n]; f != nil {
			l.epine = append(l.epine, n)
			p := int64(f.UncompressedSize64) + 1
			l.poids = append(l.poids, p)
			l.total += p
		}
	}
	if len(l.epine) == 0 {
		return errors.New("EPUB sans texte")
	}
	l.lireSommaire(nav, href[o.Epine.Toc])
	return nil
}

func espaces(s string) string { return strings.Join(strings.Fields(s), " ") }

func (l *Livre) indice(nom string) int {
	for i, e := range l.epine {
		if e == nom {
			return i
		}
	}
	return -1
}

type navPoint struct {
	Titre string `xml:"navLabel>text"`
	Lien  struct {
		Src string `xml:"src,attr"`
	} `xml:"content"`
	Enfants []navPoint `xml:"navPoint"`
}

func (l *Livre) lireSommaire(nav, ncx string) {
	ajouter := func(base, t, href string, niveau int) {
		n, a := resoudre(base, href)
		if i := l.indice(n); i >= 0 && espaces(t) != "" {
			l.sommaireBrut = append(l.sommaireBrut, entree{titre: espaces(t), niveau: niveau, chapitre: i, ancre: a})
		}
	}
	if b, err := l.lire(ncx); err == nil {
		var x struct {
			Points []navPoint `xml:"navMap>navPoint"`
		}
		if decoder(b, &x) == nil {
			var parcourir func([]navPoint, int)
			parcourir = func(ps []navPoint, n int) {
				for _, p := range ps {
					ajouter(ncx, p.Titre, p.Lien.Src, n)
					parcourir(p.Enfants, n+1)
				}
			}
			parcourir(x.Points, 0)
		}
	}
	if len(l.sommaireBrut) > 0 {
		return
	}
	if b, err := l.lire(nav); err == nil {
		racine, err := html.Parse(bytes.NewReader(b))
		if err != nil {
			return
		}
		var parcourir func(*html.Node, int, bool)
		parcourir = func(n *html.Node, niveau int, dedans bool) {
			if n.Type == html.ElementNode {
				switch n.Data {
				case "nav":
					dedans = !strings.Contains(attr(n, "epub:type"), "page-list") && !strings.Contains(attr(n, "epub:type"), "landmarks")
				case "ol":
					niveau++
				case "a":
					if dedans {
						ajouter(nav, texteDe(n), attr(n, "href"), max(niveau-1, 0))
					}
				}
			}
			for e := n.FirstChild; e != nil; e = e.NextSibling {
				parcourir(e, niveau, dedans)
			}
		}
		parcourir(racine, 0, false)
	}
}

func attr(n *html.Node, nom string) string {
	for _, a := range n.Attr {
		if a.Key == nom || a.Namespace+":"+a.Key == nom {
			return a.Val
		}
	}
	return ""
}

func texteDe(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var s strings.Builder
	for e := n.FirstChild; e != nil; e = e.NextSibling {
		s.WriteString(texteDe(e))
	}
	return s.String()
}

// --- CSS : seulement ce qui change la lecture.

type props struct {
	italique, gras int8 // -1 non, 0 hérité, 1 oui
	align          string
	alinea         int8
	cache, saut    bool
	exposant       bool
}

type regle struct {
	balise, classe string
	p              props
}

var (
	reCommentaire = regexp.MustCompile(`(?s)/\*.*?\*/`)
	reRegle       = regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`)
	reSelecteur   = regexp.MustCompile(`^([a-zA-Z][\w-]*)?(?:\.([\w-]+))?$`)
	reRomain      = regexp.MustCompile(`^(?:M{0,3}(?:CM|CD|D?C{0,3})(?:XC|XL|L?X{0,3})(?:IX|IV|V?I{0,3}))\.?$`)
)

func lireProps(s string) (p props) {
	for _, d := range strings.Split(s, ";") {
		n, v, _ := strings.Cut(d, ":")
		n, v = strings.ToLower(strings.TrimSpace(n)), strings.ToLower(strings.TrimSpace(strings.Replace(v, "!important", "", 1)))
		switch n {
		case "font-style":
			p.italique = map[bool]int8{true: 1, false: -1}[v == "italic" || v == "oblique"]
		case "font-weight":
			w, _ := strconv.Atoi(v)
			p.gras = map[bool]int8{true: 1, false: -1}[v == "bold" || v == "bolder" || w >= 600]
		case "text-align":
			p.align = v
		case "text-indent":
			f, _ := strconv.ParseFloat(strings.TrimRight(v, "abcdefghijklmnopqrstuvwxyz%"), 64)
			p.alinea = map[bool]int8{true: 1, false: -1}[f > 0]
		case "display":
			p.cache = v == "none"
		case "vertical-align":
			p.exposant = v == "super"
		case "page-break-before", "break-before":
			p.saut = v == "always" || v == "page" || v == "left" || v == "right"
		}
	}
	return p
}

func lireCSS(s string) (rs []regle) {
	for _, m := range reRegle.FindAllStringSubmatch(reCommentaire.ReplaceAllString(s, ""), -1) {
		p := lireProps(m[2])
		if p == (props{}) {
			continue
		}
		for _, sel := range strings.Split(m[1], ",") {
			if x := reSelecteur.FindStringSubmatch(strings.TrimSpace(sel)); x != nil && x[0] != "" {
				rs = append(rs, regle{strings.ToLower(x[1]), x[2], p})
			}
		}
	}
	return rs
}

func (p *props) fusionner(q props) {
	if q.italique != 0 {
		p.italique = q.italique
	}
	if q.gras != 0 {
		p.gras = q.gras
	}
	if q.align != "" {
		p.align = q.align
	}
	if q.alinea != 0 {
		p.alinea = q.alinea
	}
	p.cache, p.saut, p.exposant = p.cache || q.cache, p.saut || q.saut, p.exposant || q.exposant
}

// --- Lecture d'un chapitre

type lecteur struct {
	l       *Livre
	nom     string
	regles  []regle
	blocs   []Bloc
	courant *Bloc
	ancres  []string
	pos     int
	espace  bool // un blanc attend d'être écrit
	saut    bool
	tout    bool // même le texte masqué : certaines notes de bas de page le sont
}

type contexte struct {
	style  style
	align  string
	alinea int8
	cite   int
	niveau int
	pre    bool
	lien   string
}

var balisesBloc = map[string]bool{"p": true, "div": true, "section": true, "article": true, "blockquote": true, "li": true, "ul": true, "ol": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "table": true, "tr": true, "td": true, "th": true, "dl": true, "dt": true, "dd": true,
	"figure": true, "figcaption": true, "header": true, "footer": true, "aside": true, "main": true, "pre": true, "center": true, "body": true, "nav": true, "address": true}

// chapitre lit un fichier de l'épine. repere est un chemin de nœuds du logiciel Kobo (« /1/4/174/2 ») à marquer d'une ancre.
func (l *Livre) chapitre(i int, repere string) ([]Bloc, error) {
	return l.lireTexte(l.epine[i], repere, false)
}

func (l *Livre) lireTexte(nom, repere string, tout bool) ([]Bloc, error) {
	b, err := l.lire(nom)
	if err != nil {
		return nil, err
	}
	b = norm.NFC.Bytes(utf8Sur(b))
	// <title/> ou <script/> auto-fermés avaleraient tout le chapitre dans un analyseur HTML.
	b = reAutoFerme.ReplaceAll(b, []byte("<$1$2></$1>"))
	racine, err := html.Parse(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if repere != "" {
		marquer(racine, repere)
	}
	x := &lecteur{l: l, nom: nom, tout: tout}
	x.visiter(racine, contexte{})
	x.finir()
	return x.blocs, nil
}

const ancreRepere = "\x00repere"

// marquer suit les indices pairs (éléments) du chemin ; les impairs désignent du texte dans l'élément atteint.
func marquer(racine *html.Node, chemin string) {
	n := racine.FirstChild
	for n != nil && n.Type != html.ElementNode {
		n = n.NextSibling
	}
	for i, m := range strings.Split(strings.Trim(chemin, "/"), "/") {
		k, _ := strconv.Atoi(m)
		if i == 0 {
			continue
		}
		if k%2 == 1 || n == nil {
			break
		}
		e := n.FirstChild
		for ; e != nil; e = e.NextSibling {
			if e.Type == html.ElementNode {
				if k -= 2; k <= 0 {
					break
				}
			}
		}
		if e == nil {
			break
		}
		n = e
	}
	if n != nil {
		n.Attr = append([]html.Attribute{{Key: "id", Val: ancreRepere}}, n.Attr...)
	}
}

var reAutoFerme = regexp.MustCompile(`<(title|script|style|a|i|b|em|strong|span|p|div|sup|sub|td|h[1-6])\b([^<>]*)/>`)

func (x *lecteur) feuille(nom string) []regle {
	if r, ok := x.l.css.Load(nom); ok {
		return r.([]regle)
	}
	b, err := x.l.lire(nom)
	if err != nil {
		return nil
	}
	r := lireCSS(string(b))
	x.l.css.Store(nom, r)
	return r
}

func (x *lecteur) finir() {
	b := x.courant
	x.courant, x.espace = nil, false
	if b == nil {
		return
	}
	if n := len(b.morceaux); n > 0 { // blanc final
		t := strings.TrimRight(b.morceaux[n-1].texte, " ")
		x.pos -= utf8.RuneCountInString(b.morceaux[n-1].texte) - utf8.RuneCountInString(t)
		b.morceaux[n-1].texte = t
	}
	insecables(b)
	s := strings.TrimFunc(b.texte(), func(r rune) bool { return unicode.IsSpace(r) || r == '\u00a0' })
	if s == "" {
		x.pos = b.debut
		x.ancres = append(b.ancres, x.ancres...)
		if len(x.blocs) > 0 && b.genre == paragraphe && len(b.morceaux) > 0 {
			x.respirer()
		}
		return
	}
	if b.genre == paragraphe && (reRomain.MatchString(s)) && len(b.morceaux) == 1 && len(s) < 9 {
		b.genre, b.niveau, b.align = titre, 3, centre
	}
	x.pos++ // une position sépare deux blocs
	x.blocs = append(x.blocs, *b)
}

// insecables applique la typographie française : ni guillemet ni ponctuation double ne se retrouve seul en bout de ligne.
func insecables(b *Bloc) {
	var avant rune
	for i := range b.morceaux {
		m := &b.morceaux[i]
		if !strings.ContainsAny(m.texte, "»«;:!?%–—") && avant != '«' {
			avant, _ = utf8.DecodeLastRuneInString(m.texte)
			continue
		}
		r := []rune(m.texte)
		for k, x := range r {
			if x == ' ' {
				var suivant rune
				if k+1 < len(r) {
					suivant = r[k+1]
				}
				p := avant
				if k > 0 {
					p = r[k-1]
				}
				if p == '«' || suivant == '»' || suivant == ':' || suivant == '%' {
					r[k] = '\u00a0'
				} else if suivant == ';' || suivant == '!' || suivant == '?' {
					r[k] = '\u202f'
				} else if (p == '–' || p == '—') && k <= 1 && i == 0 { // tiret de dialogue
					r[k] = '\u00a0'
				}
			}
		}
		m.texte, avant = string(r), r[len(r)-1]
	}
}

// respirer : un paragraphe vide marque une respiration avant le suivant.
func (x *lecteur) respirer() { x.blocs[len(x.blocs)-1].respire = true }

func (x *lecteur) ouvrir(c contexte) *Bloc {
	if x.courant == nil {
		b := &Bloc{debut: x.pos, cite: c.cite, alinea: true, ancres: x.ancres, saut: x.saut}
		x.ancres, x.saut = nil, false
		switch c.align {
		case "center":
			b.align, b.alinea = centre, false
		case "right", "end":
			b.align, b.alinea = droite, false
		case "left":
			if c.alinea < 0 {
				b.align = gauche
			}
		}
		if c.alinea < 0 {
			b.alinea = false
		}
		if c.niveau > 0 {
			b.genre, b.niveau, b.alinea = titre, c.niveau, false
			if b.align == justifie {
				b.align = centre
			}
		}
		if c.pre {
			b.align, b.alinea = gauche, false
		}
		x.courant = b
	}
	return x.courant
}

func (x *lecteur) ecrire(s string, c contexte) {
	var t strings.Builder
	b := x.courant
	vide := b == nil || len(b.morceaux) == 0
	for _, r := range s {
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' || r == '\f' {
			x.espace = true
			continue
		}
		if invisible(r) {
			continue
		}
		if x.espace && !(vide && t.Len() == 0) {
			t.WriteByte(' ')
		}
		x.espace = false
		t.WriteRune(r)
	}
	if t.Len() == 0 {
		return
	}
	b = x.ouvrir(c)
	m := t.String()
	x.pos += utf8.RuneCountInString(m)
	if n := len(b.morceaux); n > 0 && b.morceaux[n-1].style == c.style && b.morceaux[n-1].lien == c.lien {
		b.morceaux[n-1].texte += m
	} else {
		b.morceaux = append(b.morceaux, morceau{m, c.style, c.lien})
	}
}

func (x *lecteur) visiter(n *html.Node, c contexte) {
	switch n.Type {
	case html.TextNode:
		if c.pre {
			for i, li := range strings.Split(n.Data, "\n") {
				if i > 0 {
					x.finir()
				}
				x.ecrire(li, c)
			}
			return
		}
		x.ecrire(n.Data, c)
		return
	case html.ElementNode:
	default:
		for e := n.FirstChild; e != nil; e = e.NextSibling {
			x.visiter(e, c)
		}
		return
	}
	switch n.Data {
	case "script", "title", "noscript", "template", "iframe", "audio", "video", "math":
		return
	case "style":
		x.regles = append(x.regles, lireCSS(texteDe(n))...)
		return
	case "link":
		if strings.Contains(attr(n, "rel"), "stylesheet") {
			f, _ := resoudre(x.nom, attr(n, "href"))
			x.regles = append(x.regles, x.feuille(f)...)
		}
		return
	}
	var p props
	classes := strings.Fields(attr(n, "class"))
	for passe := 0; passe < 2; passe++ { // d'abord les balises, puis les classes
		for _, r := range x.regles {
			if (r.classe != "") != (passe == 1) || (r.balise != "" && r.balise != n.Data) {
				continue
			}
			ok := r.classe == ""
			for _, k := range classes {
				ok = ok || k == r.classe
			}
			if ok {
				p.fusionner(r.p)
			}
		}
	}
	p.fusionner(lireProps(attr(n, "style")))
	if p.align == "" {
		p.align = strings.ToLower(attr(n, "align"))
	}
	if p.cache && !x.tout {
		return
	}
	bloc := balisesBloc[n.Data]
	if bloc {
		x.finir()
	}
	x.saut = x.saut || p.saut
	if id := attr(n, "id"); id != "" {
		x.ancre(id)
	}
	if n.Data == "a" {
		if nom := attr(n, "name"); nom != "" {
			x.ancre(nom)
		}
		// Un appel de note est court et suit du texte ; en tête de paragraphe, c'est la note elle-même qui renvoie à son appel.
		if h := attr(n, "href"); strings.Contains(h, "#") && !strings.Contains(h, "://") && x.courant != nil && len(x.courant.morceaux) > 0 {
			if attr(n, "epub:type") == "noteref" || reAppel.MatchString(strings.TrimSpace(texteDe(n))) {
				f, ancre := resoudre(x.nom, h)
				c.lien = f + "#" + ancre
			}
		}
	}
	switch n.Data {
	case "br":
		if x.courant != nil {
			suite := *x.courant
			x.finir()
			c.alinea = -1
			if k := n.NextSibling; k != nil {
				b := x.ouvrir(c)
				b.alinea, b.genre, b.niveau, b.align = false, suite.genre, suite.niveau, suite.align
				if b.align == justifie {
					b.align = gauche
				}
			}
		}
		return
	case "hr":
		x.blocs = append(x.blocs, Bloc{genre: filet, debut: x.pos})
		x.pos++
		return
	case "img", "image":
		src := attr(n, "src")
		if src == "" {
			src = attr(n, "href")
		}
		if src == "" {
			src = attr(n, "xlink:href")
		}
		if src != "" && !strings.HasPrefix(src, "data:") {
			x.finir()
			f, _ := resoudre(x.nom, src)
			x.blocs = append(x.blocs, Bloc{genre: figure, image: f, debut: x.pos, ancres: x.ancres, saut: x.saut})
			x.ancres, x.saut = nil, false
			x.pos++
		}
		return
	case "i", "em", "cite", "dfn", "var":
		c.style |= italique
	case "b", "strong":
		c.style |= gras
	case "sup":
		c.style |= exposant
	case "td", "th":
		c.alinea, c.align = -1, "left"
	case "blockquote", "dd":
		c.cite++
	case "pre":
		c.pre = true
	case "center":
		c.align = "center"
	case "h1", "h2", "h3", "h4", "h5", "h6":
		c.niveau = int(n.Data[1] - '0')
	}
	if p.italique > 0 {
		c.style |= italique
	} else if p.italique < 0 {
		c.style &^= italique
	}
	if p.gras > 0 {
		c.style |= gras
	} else if p.gras < 0 {
		c.style &^= gras
	}
	if p.exposant {
		c.style |= exposant
	}
	if p.align != "" {
		c.align = p.align
	}
	if p.alinea != 0 {
		c.alinea = p.alinea
	}
	if n.Data == "li" {
		c.alinea = -1
		x.ecrire("• ", c)
		x.espace = true
	}
	for e := n.FirstChild; e != nil; e = e.NextSibling {
		x.visiter(e, c)
	}
	if bloc {
		x.finir()
	}
	if n.Data == "tr" && len(x.blocs) > 0 {
		x.respirer()
	}
}

var reChiffres = regexp.MustCompile(`^\d+$`)
var reAppel = regexp.MustCompile(`^[\[(]?(?:\d{1,4}|[*†‡]{1,4}|[ivxlc]{1,6}|[a-zA-Z])[\])]?$`)
var reNumeroNote = regexp.MustCompile(`^[\s\[(↑↩^]*(?:\d{1,4}|[*†‡]{1,4}|[ivxlc]{1,6}|[a-zA-Z])\s*[\])]?\s*[.:–—-]?[\s\x{a0}\x{202f}]+`)

// noteDeBas retrouve le texte qu'un appel désigne, sans son numéro.
func (l *Livre) noteDeBas(lien, appel string) []Bloc {
	appel = strings.Trim(appel, "[]()")
	nom, ancre, _ := strings.Cut(lien, "#")
	for _, tout := range []bool{false, true} {
		bs, err := l.lireTexte(nom, "", tout)
		if err != nil {
			return nil
		}
		for i := range bs {
			if !slices.Contains(bs[i].ancres, ancre) {
				continue
			}
			var r []Bloc
			n := 0
			for k := i; k < len(bs) && n < 4000; k++ { // la note continue jusqu'à la suivante
				b := &bs[k]
				if k > i && (len(b.ancres) > 0 && n > 5 || b.genre != paragraphe) || b.genre == figure {
					break
				}
				if len(b.morceaux) == 0 {
					continue
				}
				n += utf8.RuneCountInString(b.texte())
				r = append(r, Bloc{morceaux: slices.Clone(b.morceaux), align: gauche, note: true})
				for i := range r[len(r)-1].morceaux {
					r[len(r)-1].morceaux[i].lien = ""
				}
			}
			// Le numéro est déjà celui que l'on a touché.
			for len(r) > 0 {
				m := r[0].morceaux
				for len(m) > 0 && (reAppel.MatchString(strings.Trim(m[0].texte, " .\u00a0↑↩")) || strings.Trim(m[0].texte, " .\u00a0↑↩[]()") == "") {
					m = m[1:]
				}
				if len(m) > 0 && len(m) == len(r[0].morceaux) {
					avant := m[0].texte
					if m[0].texte = reNumeroNote.ReplaceAllString(avant, ""); m[0].texte == avant && reChiffres.MatchString(appel) {
						m[0].texte = strings.TrimPrefix(avant, appel) // « 15Michael Young »
					}
				}
				if len(m) > 0 {
					m[0].texte = strings.TrimLeft(m[0].texte, " .:\u00a0")
					r[0].morceaux = m
					break
				}
				r = r[1:]
			}
			if len(r) > 0 {
				return r
			}
		}
	}
	return nil
}

func (x *lecteur) ancre(id string) {
	if x.courant != nil {
		x.courant.ancres = append(x.courant.ancres, id)
	} else {
		x.ancres = append(x.ancres, id)
	}
}

func (l *Livre) lireImage(nom string) (image.Image, error) {
	b, err := l.lire(nom)
	if err != nil {
		return nil, err
	}
	return decoderImage(b)
}

func decoderImage(b []byte) (image.Image, error) {
	c, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if c.Width*c.Height > 40_000_000 {
		return nil, errors.New("image trop grande")
	}
	im, _, err := image.Decode(bytes.NewReader(b))
	return im, err
}

// tailleImage ne lit que l'en-tête de l'image.
func (l *Livre) tailleImage(nom string) image.Point {
	if p, ok := l.dims.Load(nom); ok {
		return p.(image.Point)
	}
	var p image.Point
	if f := l.fichiers[nom]; f != nil {
		if r, err := f.Open(); err == nil {
			if c, _, err := image.DecodeConfig(r); err == nil {
				p = image.Pt(c.Width, c.Height)
			}
			r.Close()
		}
	}
	l.dims.Store(nom, p)
	return p
}
