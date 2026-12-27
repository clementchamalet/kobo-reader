package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Catalogue : les livres des sources qui publient leur liste, dans un fichier texte lu sans copie (mmap). Une ligne par œuvre,
// français d'abord, puis par ordre alphabétique :
//
//	le pere goriot| honore de balzac<TAB>f e123 g456<TAB>Le Père Goriot<TAB>Honoré de Balzac
//
// Les premiers champs, sans accents, servent à chercher : trouver un livre revient à parcourir le fichier une fois.
type Catalogue struct {
	fichier string
	b       []byte
	anglais int // où commencent les livres en anglais
}

// publieurs : lettre utilisée dans le catalogue, nom affiché, adresses d'un livre.
var publieurs = map[byte]struct {
	nom      string
	adresses []string
}{
	'e': {"Ebooks gratuits", []string{racineELG + "newsendbook.php?id=%s&format=epub"}},
	'g': {"Gutenberg", []string{racineGut + "cache/epub/%[1]s/pg%[1]s-images-3.epub", racineGut + "ebooks/%s.epub3.images"}},
}

// Ebooks gratuits met de cinq à cinquante secondes à répondre : jamais en premier s'il y a mieux.
var rapidite = map[byte]int{'g': 0, 'e': 1}

const (
	racineELG = "https://www.ebooksgratuits.com/"
	racineGut = "https://www.gutenberg.org/"
)

func ouvrirCatalogue(dossier string) *Catalogue {
	return &Catalogue{fichier: filepath.Join(dossier, "catalogue.tsv")}
}

func (c *Catalogue) charger() []byte {
	if c.b == nil {
		if f, err := os.Open(c.fichier); err == nil {
			defer f.Close()
			if i, err := f.Stat(); err == nil && i.Size() > 0 {
				c.b, err = syscall.Mmap(int(f.Fd()), 0, int(i.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
				if err != nil {
					noter("catalogue", err)
				}
				c.anglais = frontiere(c.b)
			}
		}
	}
	return c.b
}

// frontiere : position de la première ligne qui n'est pas en français, par dichotomie.
func frontiere(b []byte) int {
	bas, haut := 0, len(b) // bas : début d'une ligne en français, ou zéro
	for bas < haut {
		m := bytes.LastIndexByte(b[bas:(bas+haut)/2], '\n') + 1 + bas
		fin := len(b)
		if n := bytes.IndexByte(b[m:], '\n'); n >= 0 {
			fin = m + n + 1
		}
		if bytes.Contains(b[m:fin], []byte("\tf ")) {
			bas = fin
		} else {
			haut = m
		}
	}
	return bas
}

// chauffer amène le fichier en mémoire pendant que l'on tape sa recherche.
func (c *Catalogue) chauffer() {
	if b := c.charger(); b != nil {
		go bytes.IndexByte(b[:c.anglais], 0)
	}
}

func (c *Catalogue) date() string {
	i, err := os.Stat(c.fichier)
	if err != nil {
		return "Absent"
	}
	return dateCourte(i.ModTime())
}

func dateCourte(t time.Time) string {
	return fmt.Sprint(t.Day(), " ", [...]string{"janv.", "févr.", "mars", "avr.", "mai", "juin", "juil.", "août", "sept.", "oct.", "nov.", "déc."}[t.Month()-1], " ", t.Year())
}

// mots : minuscules sans accents, lettres et chiffres seulement.
func mots(s string) []string {
	return strings.FieldsFunc(sansAccent(s), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
}

const vides = " le la les l un une des de du d et a the of and "

func utiles(m []string) []string {
	r := make([]string, 0, len(m))
	for _, x := range m {
		if !strings.Contains(vides, " "+x+" ") {
			r = append(r, x)
		}
	}
	if len(r) == 0 {
		return m
	}
	return r
}

// titreCle est la même pour deux éditions d'une œuvre : articles et ponctuation ignorés.
func titreCle(m []string) string { return strings.Join(utiles(m), " ") }

// presence : 0 absent, 1 début d'un mot, 2 mot entier.
func presence(s []byte, mot string) (r int) {
	for i := 0; ; {
		k := bytes.Index(s[i:], []byte(mot))
		if k < 0 {
			return r
		}
		i += k
		fin := i + len(mot)
		if s[i-1] == ' ' {
			if fin == len(s) || s[fin] == ' ' || s[fin] == '|' {
				return 2
			}
			r = 1
		}
		i = fin
		if i >= len(s) {
			return r
		}
	}
}

const maxTrouves = 40

// chercher renvoie les livres trouvés, les plus sûrs d'abord, et le rang où glisser ceux des sources interrogées en direct.
// Les livres en anglais, neuf dixièmes du fichier, ne sont lus que si rien ne convient en français.
func (c *Catalogue) chercher(q string) (r []*Trouvaille, place int) {
	voulus := utiles(mots(q))
	b := c.charger()
	if len(voulus) == 0 || b == nil {
		return nil, 0
	}
	aiguille := []byte(slices.MaxFunc(voulus, func(a, b string) int { return cmp.Compare(len(a), len(b)) }))
	if len(aiguille) < 2 {
		return nil, 0
	}
	r, place = parcourirCatalogue(b[:c.anglais], aiguille, voulus)
	if place == 0 {
		en, _ := parcourirCatalogue(b[c.anglais:], aiguille, voulus)
		r = append(r, en...)
	}
	return r, place
}

func parcourirCatalogue(b, aiguille []byte, voulus []string) (r []*Trouvaille, surs int) {
	var seaux [4][][]byte // par précision : le fichier étant déjà trié, il n'y a rien à trier
	for i := 0; i < len(b); {
		k := bytes.Index(b[i:], aiguille)
		if k < 0 {
			break
		}
		k += i
		d := bytes.LastIndexByte(b[i:k], '\n') + 1 + i
		z := len(b)
		if n := bytes.IndexByte(b[k:], '\n'); n >= 0 {
			z = k + n
		}
		i = min(z+1, len(b))
		t := bytes.IndexByte(b[d:z], '\t')
		if k-d >= t {
			continue // trouvé dans la partie affichée
		}
		if p, ok := precision(b[d:d+t], voulus); ok && len(seaux[p]) < maxTrouves {
			seaux[p] = append(seaux[p], b[d:z])
		}
	}
	for p, s := range seaux {
		for _, l := range s {
			if t := lireLigne(l); t != nil && len(r) < maxTrouves {
				r = append(r, t)
			}
		}
		if p == 2 {
			surs = len(r)
		}
	}
	return r, surs
}

// precision : 0 le titre exact, 1 le début du titre ou l'auteur, 2 les mêmes mots ailleurs, 3 des débuts de mots.
func precision(l []byte, voulus []string) (int, bool) {
	barre := bytes.IndexByte(l, '|')
	if barre < 0 {
		return 0, false
	}
	titre, auteur := l[:barre], l[barre+1:]
	entiers, chezAuteur := true, true
	for _, m := range voulus {
		p, q := presence(titre, m), presence(auteur, m)
		if p == 0 && q == 0 {
			return 0, false
		}
		entiers = entiers && max(p, q) == 2
		chezAuteur = chezAuteur && q == 2
	}
	if !entiers {
		return 3, true
	}
	n, dehors, premier := 0, 0, false
	for m := range bytes.FieldsSeq(titre) {
		if strings.Contains(vides, " "+string(m)+" ") {
			continue
		}
		connu := slices.Contains(voulus, string(m))
		if n == 0 {
			premier = connu
		}
		if !connu {
			dehors++
		}
		n++
	}
	switch {
	case n > 0 && dehors == 0:
		return 0, true
	case premier || chezAuteur:
		return 1, true
	}
	return 2, true
}

func lireLigne(l []byte) *Trouvaille {
	c := strings.Split(string(l), "\t")
	if len(c) != 4 {
		return nil
	}
	refs := strings.Fields(c[1])
	slices.SortStableFunc(refs[1:], func(a, b string) int { return cmp.Compare(rapidite[a[0]], rapidite[b[0]]) })
	t := &Trouvaille{Titre: c[2], Auteur: c[3], francais: refs[0] == "f"}
	for _, r := range refs[1:min(len(refs), 4)] { // trois éditions suffisent en secours
		p := publieurs[r[0]]
		if t.Source == "" {
			t.Source = p.nom
		}
		for _, a := range p.adresses {
			t.adresses = append(t.adresses, fmt.Sprintf(a, r[1:]))
		}
	}
	return t
}

// --- Mise à jour

type notice struct{ ref, titre, auteur, langue string }

// Noms anglais de Gutenberg : la forme française est ajoutée à l'index.
var formes = map[string]string{"tolstoy": "tolstoi", "dostoyevsky": "dostoievski dostoievsky", "turgenev": "tourgueniev", "chekhov": "tchekhov",
	"pushkin": "pouchkine", "gorky": "gorki", "homer": "homere", "plato": "platon", "aristotle": "aristote", "virgil": "virgile", "ovid": "ovide",
	"sophocles": "sophocle", "euripides": "euripide", "aeschylus": "eschyle", "herodotus": "herodote", "plutarch": "plutarque", "cicero": "ciceron",
	"seneca": "seneque", "epictetus": "epictete", "livy": "tite live", "lucretius": "lucrece", "augustine": "augustin", "machiavelli": "machiavel",
	"petrarca": "petrarque", "boccaccio": "boccace", "aristophanes": "aristophane", "thucydides": "thucydide"}

func forme(m string) string {
	if f := formes[m]; f != "" {
		return strings.Fields(f)[0]
	}
	return m
}

var reCrochets = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]`)

// auteurLisible : « Tolstoy, Leo, graf, 1828-1910 » donne « Leo Tolstoy ».
func auteurLisible(s string) string {
	var p []string
	for x := range strings.SplitSeq(reCrochets.ReplaceAllString(s, ""), ",") {
		if x = espaces(x); x != "" && !strings.ContainsAny(x, "0123456789") {
			p = append(p, x)
		}
	}
	if len(p) > 1 {
		return p[1] + " " + p[0]
	}
	return strings.Join(p, "")
}

type oeuvre struct{ norme, refs, titre, auteur, tri, cle string }

func (l *oeuvre) completer() {
	titre, _, _ := strings.Cut(l.norme, "|")
	u := utiles(strings.Fields(titre))
	nom := ""
	for _, m := range mots(l.auteur) {
		nom = forme(m)
	}
	l.cle = l.refs[:1] + strings.Join(u, " ") + "|" + nom
	tome := false
	for i, m := range u { // « tome ix » se range entre viii et x
		if tome {
			if n := numero(m); n > 0 {
				u[i] = fmt.Sprintf("%03d", n)
			}
		}
		tome = m == "tome" || m == "volume" || m == "livre" || m == "partie" || m == "vol"
	}
	l.tri = strings.Join(u, " ")
}

// ajouter complète le catalogue avec ce qu'il ne connaît pas encore et renvoie le nombre de nouveautés.
func (c *Catalogue) ajouter(neuves []notice) (int, error) {
	var ls []*oeuvre
	par := map[string]*oeuvre{}
	for l := range strings.Lines(string(c.charger())) {
		if x := strings.Split(strings.TrimSuffix(l, "\n"), "\t"); len(x) == 4 {
			n := &oeuvre{norme: x[0], refs: x[1], titre: x[2], auteur: x[3]}
			n.completer()
			ls, par[n.cle] = append(ls, n), n
		}
	}
	n := 0
	for _, x := range neuves {
		m := mots(x.titre)
		if len(m) == 0 {
			continue // titre sans une seule lettre latine : introuvable au clavier
		}
		n++
		o := &oeuvre{refs: x.langue[:1] + " " + x.ref, titre: espaces(x.titre), auteur: auteurLisible(x.auteur)}
		o.norme = " " + strings.Join(m, " ") + "|"
		for _, a := range mots(o.auteur) {
			o.norme += " " + a
			if f := formes[a]; f != "" {
				o.norme += " " + f
			}
		}
		o.completer()
		if d := par[o.cle]; d != nil {
			d.refs += " " + x.ref
			continue
		}
		ls, par[o.cle] = append(ls, o), o
	}
	slices.SortStableFunc(ls, func(a, b *oeuvre) int {
		return cmp.Or(-cmp.Compare(a.refs[0], b.refs[0]), cmp.Compare(a.tri, b.tri), cmp.Compare(a.auteur, b.auteur))
	})
	var b bytes.Buffer
	for _, l := range ls {
		b.WriteString(l.norme + "\t" + l.refs + "\t" + l.titre + "\t" + l.auteur + "\n")
	}
	tmp := c.fichier + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	_, err = f.Write(b.Bytes())
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(tmp, c.fichier)
	}
	return n, err
}

// connus : identifiants déjà présents, « g456 ».
func (c *Catalogue) connus() map[string]bool {
	r := map[string]bool{}
	for l := range bytes.Lines(c.charger()) {
		if x := bytes.SplitN(l, []byte("\t"), 3); len(x) == 3 {
			for i, f := range strings.Fields(string(x[1])) {
				if i > 0 {
					r[f] = true
				}
			}
		}
	}
	return r
}

// actualiser relève les nouveautés des deux catalogues. Une source en panne n'empêche pas l'autre.
func (c *Catalogue) actualiser(ctx context.Context, w *Toileur) (int, error) {
	connus := c.connus()
	e, err1 := nouveautesELG(ctx, w, connus)
	g, err2 := nouveautesGutenberg(ctx, w, connus)
	err := errors.Join(err1, err2)
	if err1 != nil && err2 != nil {
		return 0, err
	}
	n, err3 := c.ajouter(append(e, g...))
	return n, errors.Join(err, err3)
}

var reVie = regexp.MustCompile(`(\d{3,4})\??-(\d{4})?`)

// libre : Gutenberg suit le droit américain ; en France il faut aussi 70 ans révolus après la mort de chaque auteur.
func libre(auteurs string, annee int) bool {
	for _, m := range reVie.FindAllStringSubmatch(auteurs, -1) {
		ne, _ := strconv.Atoi(m[1])
		mort, _ := strconv.Atoi(m[2])
		if mort > 0 && mort+70 >= annee || mort == 0 && ne >= 1850 {
			return false
		}
	}
	return true
}

func nouveautesGutenberg(ctx context.Context, w *Toileur, connus map[string]bool) (r []notice, err error) {
	err = w.lire(ctx, racineGut+"cache/epub/feeds/pg_catalog.csv.gz", func(c io.Reader) error {
		z, err := gzip.NewReader(c)
		if err != nil {
			return err
		}
		x := csv.NewReader(z)
		x.ReuseRecord = true
		tete, err := x.Read()
		if err != nil {
			return err
		}
		col := map[string]int{}
		for i, n := range tete {
			col[strings.TrimPrefix(n, "\ufeff")] = i
		}
		for _, n := range []string{"Text#", "Type", "Title", "Language", "Authors"} {
			if _, ok := col[n]; !ok {
				return errors.New("catalogue de Gutenberg : colonne absente " + n)
			}
		}
		annee := time.Now().Year()
		for {
			l, err := x.Read()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			langue := ""
			for _, y := range strings.Split(l[col["Language"]], "; ") {
				if y == "fr" || y == "en" && langue == "" {
					langue = y
				}
			}
			ref, auteurs := "g"+l[col["Text#"]], l[col["Authors"]]
			if langue == "" || connus[ref] || l[col["Type"]] != "Text" || !libre(auteurs, annee) {
				continue
			}
			premier, _, _ := strings.Cut(auteurs, ";")
			r = append(r, notice{ref, strings.Join(strings.FieldsFunc(l[col["Title"]], func(r rune) bool { return r == '\n' || r == '\r' }), " : "), premier, langue})
		}
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

var reID = regexp.MustCompile(`[?&]id=(\d+)`)

// nouveautesELG lit le flux du site, du plus récent au plus ancien, et s'arrête à la première page déjà connue.
func nouveautesELG(ctx context.Context, w *Toileur, connus map[string]bool) (r []notice, err error) {
	u, vues := racineELG+"opds/feed.php", map[string]bool{}
	for u != "" && !vues[u] && len(vues) < 100 {
		if len(vues) > 0 { // dix secondes entre deux pages, comme le demande son robots.txt
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Second):
			}
		}
		vues[u] = true
		f, err := w.opds(ctx, u)
		if err != nil {
			return nil, err // rien plutôt qu'un trou : la prochaine fois s'arrêterait avant
		}
		neufs := 0
		for _, x := range f.livres {
			if m := reID.FindStringSubmatch(x.adresses[0]); m != nil && !connus["e"+m[1]] {
				connus["e"+m[1]] = true
				r = append(r, notice{"e" + m[1], x.Titre, x.Auteur, "fr"})
				neufs++
			}
		}
		if neufs == 0 {
			break
		}
		u = f.suite
	}
	return r, nil
}
