package main

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

const (
	aLire = iota
	enCours
	lu
	// Les autres onglets.
	parAuteur
	ongletMangas
	ongletNotes
	sansOnglet = -1
)

// Fiche : ce que l'on sait d'un fichier sans le rouvrir.
type Fiche struct {
	Chemin string `json:"-"`              // forme normalisée, qui sert d'identifiant
	Reel   string `json:"reel,omitempty"` // nom exact sur le disque, s'il en diffère
	Taille int64  `json:"taille"`
	Date   int64  `json:"date"`
	Titre  string `json:"titre"`
	Auteur string `json:"auteur,omitempty"`
	Serie  string `json:"serie,omitempty"`
	Volume int    `json:"volume,omitempty"`
	nom    string // nom de famille
	cle    string // auteur normalisé, pour regrouper les orthographes
}

func (b *Biblio) ouvrable(f *Fiche) string {
	if f.Reel != "" {
		return filepath.Join(b.racine, f.Reel)
	}
	return filepath.Join(b.racine, f.Chemin)
}

func (f *Fiche) manga() bool { return f.Serie != "" }

// Suivi : où l'on en est dans un livre.
type Suivi struct {
	Etat  int     `json:"etat"`
	Chap  int     `json:"chap,omitempty"`
	Pos   int     `json:"pos,omitempty"`
	Pct   float64 `json:"pct,omitempty"`
	Temps int     `json:"temps,omitempty"` // secondes
	Vu    int64   `json:"vu,omitempty"`
	Debut int64   `json:"debut,omitempty"` // premier jour de lecture
	Fini  int64   `json:"fini,omitempty"`
	// Repris du logiciel Kobo : position à retrouver à la première ouverture.
	Fichier string `json:"fichier,omitempty"`
}

// Passage surligné. Debut < 0 : à retrouver par son texte à l'ouverture du livre.
type Passage struct {
	Livre string `json:"livre"`
	Chap  int    `json:"chap"`
	Debut int    `json:"debut"`
	Fin   int    `json:"fin"`
	Texte string `json:"texte"`
	Date  int64  `json:"date"`
	Ou    string `json:"ou,omitempty"` // chapitre, écrit comme dans une fiche
	// Ce que la fiche de lecture contient déjà ; plusieurs textes si des passages ont été réunis depuis.
	Envoye []string `json:"envoye,omitempty"`
}

type Lumiere struct {
	Intensite int `json:"intensite"`
	Chaleur   int `json:"chaleur"`
	Mode      int `json:"mode"` // 0 jour, 1 nuit, 2 auto
}

type Etat struct {
	Texte     Texte             `json:"texte"`
	Lumiere   Lumiere           `json:"lumiere"`
	Veille    int               `json:"veille"`       // minutes
	Ecran     int               `json:"ecran_veille"` // 0 passage, 1 couverture, 2 page en cours, 3 photo
	Nettoyage int               `json:"nettoyage"`    // 0 à chaque chapitre, 1 toutes les 20 pages, 2 jamais
	Suivis    map[string]*Suivi `json:"suivis"`
	Vitesse   float64           `json:"vitesse,omitempty"` // caractères lus par seconde
	Reste     bool              `json:"reste,omitempty"`   // temps restant à la place du pourcentage
	// Notes Obsidian : fiche de chaque livre, et nom des livres qui ne sont plus sur la liseuse.
	Fiches map[string]*LienFiche `json:"fiches,omitempty"`
	Noms   map[string][2]string  `json:"noms,omitempty"`
	// Le Wi-Fi a déjà fonctionné sur cet appareil : plus besoin de se méfier.
	WifiSur bool `json:"wifi_sur,omitempty"`
	// Sections masquées tant qu'on ne les demande pas dans les réglages.
	Mangas bool `json:"mangas,omitempty"`
	Notes  bool `json:"notes,omitempty"`
}

type Biblio struct {
	racine, dossier string
	prive           string // hors du disque visible par le câble
	fiches          map[string]*Fiche
	etat            Etat
	passages        []*Passage
	couvs           map[string]*image.Gray
}

// photos de veille : celles du dossier veilles, sinon veille.jpg.
func (b *Biblio) photos() (r []string) {
	l, _ := os.ReadDir(filepath.Join(b.dossier, "veilles"))
	for _, f := range l {
		switch strings.ToLower(filepath.Ext(f.Name())) {
		case ".jpg", ".jpeg", ".png":
			if !f.IsDir() && f.Name()[0] != '.' { // macOS dépose des doublons « ._ »
				r = append(r, filepath.Join(b.dossier, "veilles", f.Name()))
			}
		}
	}
	if f := filepath.Join(b.dossier, "veille.jpg"); len(r) == 0 && existe(f) {
		r = append(r, f)
	}
	return r
}

func existe(f string) bool { _, err := os.Stat(f); return err == nil }

func lireJSON(f string, v any) error {
	b, err := os.ReadFile(f)
	if err != nil {
		if b, err = os.ReadFile(f + ".avant"); err != nil {
			return err
		}
	}
	if json.Unmarshal(b, v) == nil {
		return nil
	}
	if b, err = os.ReadFile(f + ".avant"); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// ecrireFichier ne laisse jamais un fichier à moitié écrit, même si la batterie lâche.
func ecrireFichier(f string, b []byte) error {
	t := f + ".nouveau"
	h, err := os.Create(t)
	if err != nil {
		return err
	}
	_, err = h.Write(b)
	if e := h.Sync(); err == nil {
		err = e
	}
	if e := h.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(t)
		return err
	}
	os.Rename(f, f+".avant")
	return os.Rename(t, f)
}

func ouvrirBiblio(racine, dossier string) *Biblio {
	b := &Biblio{racine: racine, dossier: dossier, prive: filepath.Join(dossier, "prive"), fiches: map[string]*Fiche{}, couvs: map[string]*image.Gray{}}
	b.etat = Etat{Texte: texteDefaut, Lumiere: Lumiere{20, 40, 0}, Veille: 15}
	os.MkdirAll(filepath.Join(dossier, "couvertures"), 0o755)
	lireJSON(filepath.Join(dossier, "etat.json"), &b.etat)
	lireJSON(filepath.Join(dossier, "passages.json"), &b.passages)
	lireJSON(filepath.Join(dossier, "biblio.json"), &b.fiches)
	if b.etat.Suivis == nil {
		b.etat.Suivis = map[string]*Suivi{}
	}
	if b.etat.Fiches == nil {
		b.etat.Fiches = map[string]*LienFiche{}
	}
	if b.etat.Noms == nil {
		b.etat.Noms = map[string][2]string{}
	}
	t := &b.etat.Texte
	t.Police, t.Taille = borne(t.Police, 0, 1), borne(t.Taille, 11, 24)
	t.Interligne, t.Marges = borne(t.Interligne, 1.2, 2), borne(t.Marges, 2, 14)
	b.etat.Veille = borne(b.etat.Veille, 5, 60)
	for c, f := range b.fiches {
		if f == nil {
			delete(b.fiches, c)
			continue
		}
		f.Chemin = c
		f.completer()
	}
	return b
}

func borne[T int | float64](v, a, b T) T { return min(max(v, a), b) }

// parcourir compare le disque à ce que l'on connaît et renvoie les fichiers à examiner.
func (b *Biblio) parcourir() (nouveaux []*Fiche, change bool) {
	vus := map[string]bool{}
	erreur := filepath.WalkDir(b.racine, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == b.racine {
				return err
			}
			return nil
		}
		n := d.Name()
		if strings.HasPrefix(n, ".") && p != b.racine {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		x := strings.ToLower(filepath.Ext(n))
		if d.IsDir() || (x != ".epub" && x != ".cbz") {
			return nil
		}
		i, err := d.Info()
		if err != nil {
			return nil
		}
		reel, _ := filepath.Rel(b.racine, p)
		c := norm.NFC.String(reel)
		if reel == c {
			reel = ""
		}
		vus[c] = true
		if f := b.fiches[c]; f == nil || f.Taille != i.Size() {
			nouveaux = append(nouveaux, &Fiche{Chemin: c, Reel: reel, Taille: i.Size(), Date: i.ModTime().Unix()})
		} else {
			f.Reel = reel
		}
		return nil
	})
	if erreur != nil { // disque absent : on ne touche à rien
		return nil, false
	}
	for c := range b.fiches {
		if !vus[c] {
			b.retenirNom(c)
			delete(b.fiches, c)
			change = true
		}
	}
	return nouveaux, change
}

var reVolume = regexp.MustCompile(`(?i)^(.*?)[\s_.,-]*(?:volume|vol|tome|t|v|#)?[\s_.-]*0*(\d{1,4})\D*$`)

// examiner ouvre le fichier une seule fois : titre, auteur, couvertures aux deux tailles.
func (b *Biblio) examiner(f *Fiche) {
	nom := strings.TrimSuffix(path.Base(filepath.ToSlash(f.Chemin)), filepath.Ext(f.Chemin))
	chemin := b.ouvrable(f)
	var img image.Image
	if strings.EqualFold(filepath.Ext(f.Chemin), ".cbz") {
		f.Serie, f.Titre = nom, nom
		if m := reVolume.FindStringSubmatch(nom); m != nil {
			f.Serie = titreCasse(m[1])
			if f.Serie == "" { // « Vol. 51.cbz » : la série est le nom du dossier
				if f.Serie = titreCasse(path.Base(path.Dir(filepath.ToSlash(f.Chemin)))); f.Serie == "." {
					f.Serie = "Mangas"
				}
			}
			f.Volume, _ = strconv.Atoi(m[2])
			f.Titre = "Volume " + strconv.Itoa(f.Volume)
		}
		if z, err := zip.OpenReader(chemin); err == nil {
			if ps := pagesBD(&z.Reader); len(ps) > 0 {
				img, _ = lireZip(ps[0])
			}
			z.Close()
		}
	} else if l, err := ouvrirLivre(chemin); err == nil {
		f.Titre, f.Auteur = titrePropre(l.titre), l.auteur
		if l.couverture != "" {
			img, _ = l.lireImage(l.couverture)
		}
		l.fermer()
	} else {
		noter("livre illisible", f.Chemin, err)
	}
	if f.Titre == "" {
		f.Titre, _, _ = strings.Cut(nom, " -- ")
	}
	f.Titre, f.Auteur, f.Serie = norm.NFC.String(f.Titre), norm.NFC.String(f.Auteur), norm.NFC.String(f.Serie)
	f.completer()
	for _, t := range tailles {
		c := b.fichierCouv(f.Chemin, t.suffixe)
		if img == nil {
			os.Remove(c)
			continue
		}
		g := remplirCadre(enGris(img), t.w, t.h)
		contraster(g)
		tramer(g)
		os.WriteFile(c, g.Pix, 0o644)
	}
}

func titreCasse(s string) string {
	m := strings.Fields(strings.ReplaceAll(s, "_", " "))
	for i, x := range m {
		r := []rune(x)
		r[0] = unicode.ToUpper(r[0])
		m[i] = string(r)
	}
	return strings.Join(m, " ")
}

// titrePropre retire la mention de collection ou d'édition qui traîne souvent dans les métadonnées.
func titrePropre(t string) string {
	t = strings.TrimSpace(strings.ReplaceAll(t, "'", "’"))
	for _, sep := range []string{" (", " -- "} {
		if i := strings.Index(t, sep); i > 3 {
			t = t[:i]
		}
	}
	return t
}

var tailles = []struct {
	suffixe string
	w, h    int
}{{".p", u(38), u(57)}, {".g", u(118), u(184)}}

func (b *Biblio) fichierCouv(c, suffixe string) string {
	h := fnv.New64a()
	h.Write([]byte(c))
	return filepath.Join(b.dossier, "couvertures", fmt.Sprintf("%016x%s", h.Sum64(), suffixe))
}

func (b *Biblio) couverture(c string, grande bool) *image.Gray {
	t := tailles[0]
	if grande {
		t = tailles[1]
	}
	cle := c + t.suffixe
	g, ok := b.couvs[cle]
	if !ok {
		if p, err := os.ReadFile(b.fichierCouv(c, t.suffixe)); err == nil && len(p) == t.w*t.h {
			g = &image.Gray{Pix: p, Stride: t.w, Rect: image.Rect(0, 0, t.w, t.h)}
		}
		if len(b.couvs) > 200 {
			clear(b.couvs)
		}
		b.couvs[cle] = g
	}
	return g
}

func (b *Biblio) suivi(c string) *Suivi {
	s := b.etat.Suivis[c]
	if s == nil {
		s = &Suivi{}
		b.etat.Suivis[c] = s
	}
	return s
}

// --- Auteurs

func sansAccent(s string) string {
	t, _, err := transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), s)
	if err != nil {
		t = s
	}
	return strings.ToLower(strings.NewReplacer("œ", "oe", "Œ", "oe", "æ", "ae", "’", " ", "'", " ", "-", " ").Replace(t))
}

var translitterations = map[string]string{"tolstoy": "tolstoi", "tolstoj": "tolstoi", "dostoevsky": "dostoievski", "dostoyevsky": "dostoievski",
	"dostoevski": "dostoievski", "dostoïevsky": "dostoievski", "chekhov": "tchekhov", "turgenev": "tourgueniev", "pushkin": "pouchkine", "gorky": "gorki", "nietzche": "nietzsche"}

var reParentheses = regexp.MustCompile(`\s*[\(\[].*?[\)\]]`)
var reCoauteur = regexp.MustCompile(`\s+(?:et|and|&)\s+|\s*;\s*`)

func (f *Fiche) completer() {
	f.nom, f.cle = "", ""
	a := strings.TrimSpace(reParentheses.ReplaceAllString(f.Auteur, ""))
	a = reCoauteur.Split(a, 2)[0]
	if a == "" {
		return
	}
	if n, p, ok := strings.Cut(a, ","); ok {
		f.nom = strings.TrimSpace(n)
		f.Auteur = strings.TrimSpace(strings.TrimSpace(p) + " " + f.nom)
	} else {
		m := strings.Fields(a)
		i := len(m) - 1
		for i > 1 && unicode.IsLower([]rune(m[i-1])[0]) && len(m[i-1]) < 5 {
			i--
		}
		f.nom, f.Auteur = strings.Join(m[i:], " "), a
	}
	c := sansAccent(f.nom)
	if v := translitterations[c]; v != "" {
		c = v
	}
	f.cle = c
}

type auteur struct {
	nom   string
	cle   string
	liste []*Fiche
	n     [3]int
}

func (b *Biblio) livres(garder func(*Fiche, *Suivi) bool) (r []*Fiche) {
	for c, f := range b.fiches {
		s := b.etat.Suivis[c]
		if s == nil {
			s = &Suivi{}
		}
		if garder(f, s) {
			r = append(r, f)
		}
	}
	return r
}

// parEtat : en cours (dernier ouvert d'abord), à lire (dernier arrivé d'abord), lus (dernier fini d'abord).
func (b *Biblio) parEtat(etat int) []*Fiche {
	r := b.livres(func(f *Fiche, s *Suivi) bool { return !f.manga() && s.Etat == etat })
	date := func(f *Fiche) int64 {
		s := b.etat.Suivis[f.Chemin]
		switch {
		case s == nil || etat == aLire:
			return f.Date
		case etat == lu:
			return s.Fini
		}
		return s.Vu
	}
	sort.Slice(r, func(i, j int) bool {
		if a, z := date(r[i]), date(r[j]); a != z {
			return a > z
		}
		return r[i].Titre < r[j].Titre
	})
	return r
}

func (b *Biblio) auteurs() []*auteur {
	m := map[string]*auteur{}
	for _, f := range b.livres(func(f *Fiche, _ *Suivi) bool { return !f.manga() && f.cle != "" }) {
		a := m[f.cle]
		if a == nil {
			a = &auteur{cle: f.cle}
			m[f.cle] = a
		}
		a.liste = append(a.liste, f)
		a.n[b.suivi(f.Chemin).Etat]++
	}
	r := make([]*auteur, 0, len(m))
	for _, a := range m {
		voix := map[string]int{} // la forme la plus fréquente donne le nom affiché
		for _, f := range a.liste {
			voix[f.Auteur]++
		}
		for n, v := range voix {
			if a.nom == "" || v > voix[a.nom] || v == voix[a.nom] && (len(n) > len(a.nom) || len(n) == len(a.nom) && n < a.nom) {
				a.nom = n
			}
		}
		ordre := [3]int{1, 0, 2} // en cours, à lire, lus
		sort.Slice(a.liste, func(i, j int) bool {
			x, y := b.suivi(a.liste[i].Chemin), b.suivi(a.liste[j].Chemin)
			if x.Etat != y.Etat {
				return ordre[x.Etat] < ordre[y.Etat]
			}
			if x.Etat == enCours && x.Vu != y.Vu {
				return x.Vu > y.Vu
			}
			return a.liste[i].Titre < a.liste[j].Titre
		})
		r = append(r, a)
	}
	sort.Slice(r, func(i, j int) bool {
		if len(r[i].liste) != len(r[j].liste) {
			return len(r[i].liste) > len(r[j].liste)
		}
		return r[i].cle < r[j].cle
	})
	return r
}

func (b *Biblio) series() map[string][]*Fiche {
	m := map[string][]*Fiche{}
	for _, f := range b.livres(func(f *Fiche, _ *Suivi) bool { return f.manga() }) {
		k := sansAccent(f.Serie)
		m[k] = append(m[k], f)
	}
	for _, v := range m {
		sort.Slice(v, func(i, j int) bool {
			x, y := b.suivi(v[i].Chemin), b.suivi(v[j].Chemin)
			if (x.Etat == enCours) != (y.Etat == enCours) {
				return x.Etat == enCours
			}
			if x.Etat == enCours {
				return x.Vu > y.Vu
			}
			return v[i].Volume < v[j].Volume
		})
	}
	return m
}

func (b *Biblio) passagesDe(c string) (r []*Passage) {
	for _, p := range b.passages {
		if p.Livre == c {
			r = append(r, p)
		}
	}
	sort.SliceStable(r, func(i, j int) bool {
		if r[i].Chap != r[j].Chap {
			return r[i].Chap < r[j].Chap
		}
		return r[i].Debut < r[j].Debut
	})
	return r
}

// retenirNom garde le titre et l'auteur d'un livre qui s'en va, pour ses passages.
func (b *Biblio) retenirNom(c string) {
	if f := b.fiches[c]; f != nil && len(b.passagesDe(c)) > 0 {
		b.etat.Noms[c] = [2]string{f.Titre, f.Auteur}
	}
}

func (b *Biblio) retirer(p *Passage) {
	for i, q := range b.passages {
		if q == p {
			b.passages = append(b.passages[:i:i], b.passages[i+1:]...)
			return
		}
	}
}

// --- BD

func pagesBD(z *zip.Reader) (r []*zip.File) {
	for _, f := range z.File {
		switch strings.ToLower(path.Ext(f.Name)) {
		case ".jpg", ".jpeg", ".png", ".webp", ".gif":
			if !strings.HasPrefix(path.Base(f.Name), ".") && !strings.HasPrefix(f.Name, "__MACOSX") {
				r = append(r, f)
			}
		}
	}
	sort.SliceStable(r, func(i, j int) bool { return naturel(r[i].Name) < naturel(r[j].Name) })
	return r
}

var reNombre = regexp.MustCompile(`\d+`)

// naturel : « page 2 » avant « page 10 ».
func naturel(s string) string {
	return reNombre.ReplaceAllStringFunc(strings.ToLower(s), func(n string) string {
		return strings.Repeat("0", max(0, 12-len(n))) + n
	})
}

func lireZip(f *zip.File) (image.Image, error) {
	b, err := extraire(f)
	if err != nil {
		return nil, err
	}
	return decoderImage(b)
}

// extraire réserve la bonne taille d'emblée.
func extraire(f *zip.File) ([]byte, error) {
	if f.UncompressedSize64 > maxFichier {
		return nil, errors.New("fichier interne trop gros")
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b := make([]byte, f.UncompressedSize64)
	_, err = io.ReadFull(r, b)
	return b, err
}
