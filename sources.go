package main

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/crypto/x509roots/fallback"
	"golang.org/x/text/unicode/norm"
)

// Trouvaille : un livre que l'on peut télécharger.
type Trouvaille struct {
	Titre, Auteur, Source, Detail string
	francais, sur                 bool
	adresses                      []string // essayées dans l'ordre
	etat, nom                     string
}

func (t *Trouvaille) sous() string {
	return strings.Join(slices.DeleteFunc([]string{t.Auteur, t.Source, t.Detail}, func(s string) bool { return s == "" }), ", ")
}

var reInterdits = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)

// fichier : nom du livre une fois sur la liseuse.
func (t *Trouvaille) fichier() string {
	if t.nom != "" {
		return t.nom
	}
	s := t.Titre
	if t.Auteur != "" {
		s += " - " + t.Auteur
	}
	s = strings.Trim(espaces(reInterdits.ReplaceAllString(norm.NFC.String(s), " ")), " .")
	for len(s) > 180 {
		r := []rune(s)
		s = strings.TrimSpace(string(r[:len(r)-1]))
	}
	t.nom = s + ".epub"
	return t.nom
}

// Source interrogée à chaque recherche, en plus du catalogue embarqué. En ajouter une : écrire cette méthode et l'inscrire dans ouvrirSources.
// Un catalogue OPDS (Calibre-Web par exemple) s'ajoute sans code : une ligne « nom adresse » dans sources.txt.
type Source interface {
	chercher(ctx context.Context, w *Toileur, q string) ([]*Trouvaille, error)
}

func ouvrirSources(dossier string) []Source {
	r := []Source{wikisource{}, archives{}}
	b, _ := os.ReadFile(filepath.Join(dossier, "sources.txt"))
	for l := range strings.Lines(string(b)) {
		if c := strings.Fields(l); len(c) == 2 && strings.HasPrefix(c[1], "http") {
			r = append(r, &opds{nom: c[0], racine: c[1]})
		}
	}
	return r
}

// Toileur : requêtes web.
type Toileur struct{ c *http.Client }

func nouveauToileur() *Toileur {
	return &Toileur{&http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 60 * time.Second, IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true}}}
}

type erreurHTTP int

func (e erreurHTTP) Error() string { return fmt.Sprint("réponse ", int(e)) }

func (w *Toileur) lire(ctx context.Context, adresse string, f func(io.Reader) error) error {
	for essai := 0; ; essai++ {
		q, err := http.NewRequestWithContext(ctx, "GET", adresse, nil)
		if err != nil {
			return err
		}
		q.Header.Set("User-Agent", "liseuse/1.0")
		p, err := w.c.Do(q)
		if err != nil {
			return err
		}
		if p.StatusCode == 200 {
			defer p.Body.Close()
			return f(p.Body)
		}
		p.Body.Close()
		n, err := strconv.Atoi(p.Header.Get("Retry-After"))
		if err != nil {
			n = 2
		}
		if essai > 0 || p.StatusCode != 429 || n > 8 {
			return erreurHTTP(p.StatusCode)
		}
		select { // le site demande de patienter un peu
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(n+1) * time.Second):
		}
	}
}

func (w *Toileur) tout(ctx context.Context, adresse string) (b []byte, err error) {
	err = w.lire(ctx, adresse, func(c io.Reader) error { b, err = io.ReadAll(io.LimitReader(c, 8<<20)); return err })
	return b, err
}

// telecharger enregistre le livre, vérifie qu'il s'ouvre, puis lui donne son nom définitif.
func (w *Toileur) telecharger(ctx context.Context, t *Trouvaille, tmp, dest string) (err error) {
	defer os.Remove(tmp)
	for _, a := range t.adresses {
		err = w.lire(ctx, a, func(c io.Reader) error {
			f, err := os.Create(tmp)
			if err != nil {
				return err
			}
			n, err := io.Copy(f, io.LimitReader(c, 200<<20))
			if n == 200<<20 {
				err = errors.New("fichier trop gros")
			}
			return errors.Join(err, f.Sync(), f.Close())
		})
		if err == nil {
			var l *Livre
			if l, err = ouvrirLivre(tmp); err == nil {
				l.fermer()
				return os.Rename(tmp, dest)
			}
		}
		if ctx.Err() != nil {
			break
		}
		noter("téléchargement", a, err)
	}
	return err
}

// --- Wikisource : recherche par son API, EPUB fabriqué par l'export officiel.

type wikisource struct{}

var reEdition = regexp.MustCompile(`\s*\(((?:trad\.|éd\.|édition)[^)]*)\)`)

const apiWikisource = "https://fr.wikisource.org/w/api.php?action=query&format=json&formatversion=2&"

type reponseWiki struct {
	Search []struct{ Title string }
	Pages  []struct {
		Title      string
		Missing    bool
		Pageprops  map[string]string
		Categories []struct{ Title string }
	}
}

func (wikisource) demander(ctx context.Context, w *Toileur, v url.Values) (*reponseWiki, error) {
	for range 2 { // l'API renvoie parfois une erreur passagère à la place des résultats
		b, err := w.tout(ctx, apiWikisource+v.Encode())
		if err != nil {
			return nil, err
		}
		var r struct{ Query *reponseWiki }
		if json.Unmarshal(b, &r) == nil && r.Query != nil {
			return r.Query, nil
		}
		time.Sleep(time.Second)
	}
	return nil, errors.New("réponse illisible de Wikisource")
}

func (s wikisource) chercher(ctx context.Context, w *Toileur, q string) (r []*Trouvaille, err error) {
	rep, err := s.demander(ctx, w, url.Values{"list": {"search"}, "srsearch": {q}, "srnamespace": {"0"}, "srlimit": {"50"}, "srprop": {""}, "srinfo": {""}})
	if err != nil {
		return nil, err
	}
	voulus := utiles(mots(q))
	var pages []string
	for _, x := range rep.Search {
		page, _, _ := strings.Cut(x.Title, "/") // « Livre/Chapitre 3 » : le livre
		if !slices.Contains(pages, page) && slices.ContainsFunc(mots(page), func(m string) bool { return slices.Contains(voulus, m) }) {
			pages = append(pages, page)
		}
	}
	if len(pages) == 0 {
		return nil, nil
	}
	// Beaucoup de titres connus mènent à une simple liste d'éditions : ce ne sont pas des livres.
	rep, err = s.demander(ctx, w, url.Values{"titles": {strings.Join(pages, "|")}, "prop": {"pageprops|categories"}, "ppprop": {"disambiguation"},
		"clcategories": {"Catégorie:Bon pour export"}, "cllimit": {"50"}})
	if err != nil {
		return nil, err
	}
	livres := map[string]bool{} // vrai : relu et prêt pour l'export
	for _, p := range rep.Pages {
		if _, liste := p.Pageprops["disambiguation"]; !liste && !p.Missing {
			livres[p.Title] = len(p.Categories) > 0
		}
	}
	for _, page := range pages {
		sur, ok := livres[page]
		if !ok || len(r) == 8 {
			continue
		}
		t := &Trouvaille{Titre: reEdition.ReplaceAllString(page, ""), Source: "Wikisource", francais: true, sur: sur,
			adresses: []string{"https://ws-export.wmcloud.org/?lang=fr&format=epub-3&page=" + url.QueryEscape(page)}}
		if m := reEdition.FindStringSubmatch(page); m != nil {
			t.Detail = m[1]
		}
		r = append(r, t)
	}
	return r, nil
}

// --- Internet Archive : son index, puis l'EPUB libre de chaque fiche.

type archives struct{}

type ficheArchive struct {
	Identifier, Title string
	Creator, Language json.RawMessage
	Restreint         json.RawMessage `json:"access-restricted-item"`
}

type reponseArchive struct {
	Reponse struct{ Docs []ficheArchive } `json:"response"`
}

const apiArchive = "https://archive.org/advancedsearch.php"

func (archives) chercher(ctx context.Context, w *Toileur, q string) (r []*Trouvaille, err error) {
	var clauses []string
	for _, m := range mots(q) {
		clauses = append(clauses, `(title:("`+m+`") OR creator:("`+m+`"))`)
	}
	if len(clauses) == 0 {
		return nil, nil
	}
	v := url.Values{"q": {strings.Join(clauses, " AND ") + " AND format:(EPUB) AND mediatype:texts"},
		"fl[]": {"identifier", "title", "creator", "language", "access-restricted-item"}, "rows": {"10"}, "sort": {"downloads desc"}, "output": {"json"}}
	b, err := w.tout(ctx, apiArchive+"?"+v.Encode())
	if err != nil {
		return nil, err
	}
	var x reponseArchive
	if err := json.Unmarshal(b, &x); err != nil {
		return nil, fmt.Errorf("réponse illisible d'Internet Archive : %w", err)
	}
	docs := x.Reponse.Docs
	slices.SortStableFunc(docs, func(a, b ficheArchive) int {
		return cmp.Compare(booleen(texteJSON(a.Restreint) != ""), booleen(texteJSON(b.Restreint) != ""))
	})
	var attente sync.WaitGroup
	var mu sync.Mutex
	lances := 0
	for _, d := range docs {
		if lances == 4 {
			break
		}
		if texteJSON(d.Restreint) != "" {
			continue
		}
		lances++
		attente.Go(func() {
			if t := w.fichier(ctx, d.Identifier, espaces(d.Title), auteurLisible(texteJSON(d.Creator)), texteJSON(d.Language)); t != nil {
				mu.Lock()
				r = append(r, t)
				mu.Unlock()
			}
		})
	}
	attente.Wait()
	trierFrancais(r)
	return r[:min(len(r), 6)], nil
}

// fichier rend la fiche si elle propose un EPUB téléchargeable ; nil sinon.
func (w *Toileur) fichier(ctx context.Context, id, titre, auteur, langue string) *Trouvaille {
	ctx, annuler := context.WithTimeout(ctx, 6*time.Second)
	defer annuler()
	b, err := w.tout(ctx, "https://archive.org/metadata/"+url.PathEscape(id))
	if err != nil {
		return nil
	}
	var m struct {
		Metadata struct {
			Language json.RawMessage
			Year     string
		}
		Files []struct {
			Name, Format, Size string
			Private            bool
		}
	}
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	if l := texteJSON(m.Metadata.Language); l != "" {
		langue = l
	}
	meilleur := -1
	for i, f := range m.Files {
		taille, _ := strconv.Atoi(f.Size)
		if f.Format == "EPUB" && !f.Private && (meilleur < 0 || taille < tailleDe(m.Files[meilleur].Size)) && taille <= 6<<20 {
			meilleur = i
		}
	}
	if meilleur < 0 {
		return nil
	}
	base := "https://archive.org/download/" + url.PathEscape(id) + "/"
	noms := []string{url.PathEscape(m.Files[meilleur].Name)}
	if noms[0] != url.PathEscape(id)+".epub" {
		noms = append(noms, url.PathEscape(id)+".epub")
	}
	adresses := make([]string, len(noms))
	for i, n := range noms {
		adresses[i] = base + n
	}
	return &Trouvaille{Titre: titre, Auteur: auteur, Source: "Internet Archive", Detail: m.Metadata.Year,
		francais: slices.Contains([]string{"fre", "fra", "fr", "French"}, langue), adresses: adresses}
}

func tailleDe(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// texteJSON : un champ de l'index, qui peut être une chaîne ou une liste.
func texteJSON(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var l []string
	if json.Unmarshal(v, &l) == nil && len(l) > 0 {
		return l[0]
	}
	return ""
}

// trierFrancais met les livres français devant.
func trierFrancais(r []*Trouvaille) {
	slices.SortStableFunc(r, func(a, b *Trouvaille) int {
		return cmp.Compare(booleen(b.francais), booleen(a.francais))
	})
}

// --- Catalogues OPDS

type opds struct{ nom, racine, modele string }

type flux struct {
	livres           []*Trouvaille
	suite, recherche string
}

type lien struct {
	Rel      string `xml:"rel,attr"`
	Type     string `xml:"type,attr"`
	Href     string `xml:"href,attr"`
	Template string `xml:"template,attr"`
}

func (w *Toileur) opds(ctx context.Context, adresse string) (*flux, error) {
	b, err := w.tout(ctx, adresse)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(adresse)
	if err != nil {
		return nil, err
	}
	absolu := func(h string) string {
		if u, err := base.Parse(h); err == nil {
			return strings.NewReplacer("%7B", "{", "%7D", "}").Replace(u.String())
		}
		return ""
	}
	var x struct {
		Link  []lien `xml:"http://www.w3.org/2005/Atom link"`
		Entry []struct {
			Title  string `xml:"http://www.w3.org/2005/Atom title"`
			Auteur string `xml:"http://www.w3.org/2005/Atom author>name"`
			Langue string `xml:"http://purl.org/dc/terms/ language"`
			Link   []lien `xml:"http://www.w3.org/2005/Atom link"`
		} `xml:"http://www.w3.org/2005/Atom entry"`
	}
	if err := xml.Unmarshal(b, &x); err != nil {
		return nil, fmt.Errorf("catalogue illisible : %w", err)
	}
	f := &flux{}
	for _, l := range x.Link {
		switch l.Rel {
		case "next":
			f.suite = absolu(l.Href)
		case "search":
			f.recherche = absolu(l.Href)
		}
	}
	for _, n := range x.Entry {
		for _, l := range n.Link {
			if l.Type == "application/epub+zip" && strings.HasPrefix(l.Rel, "http://opds-spec.org/acquisition") {
				f.livres = append(f.livres, &Trouvaille{Titre: espaces(n.Title), Auteur: espaces(n.Auteur), francais: !strings.HasPrefix(n.Langue, "en"),
					adresses: []string{absolu(l.Href)}})
				break
			}
		}
	}
	return f, nil
}

func (o *opds) chercher(ctx context.Context, w *Toileur, q string) ([]*Trouvaille, error) {
	if o.modele == "" {
		f, err := w.opds(ctx, o.racine)
		if err != nil {
			return nil, err
		}
		m := f.recherche
		if m != "" && !strings.Contains(m, "{searchTerms}") { // description OpenSearch à part
			b, err := w.tout(ctx, m)
			if err != nil {
				return nil, err
			}
			var d struct {
				URL []lien `xml:"Url"`
			}
			xml.Unmarshal(b, &d)
			base, _ := url.Parse(m)
			m = ""
			for _, l := range d.URL {
				if u, err := base.Parse(l.Template); err == nil && strings.Contains(l.Type, "atom") {
					m = strings.NewReplacer("%7B", "{", "%7D", "}").Replace(u.String())
					break
				}
			}
		}
		if !strings.Contains(m, "{searchTerms}") {
			return nil, errors.New(o.nom + " : catalogue sans recherche")
		}
		o.modele = m
	}
	f, err := w.opds(ctx, strings.ReplaceAll(o.modele, "{searchTerms}", url.PathEscape(q)))
	if err != nil {
		return nil, err
	}
	for _, t := range f.livres {
		t.Source, t.Auteur = o.nom, auteurLisible(t.Auteur)
	}
	return f.livres, nil
}
