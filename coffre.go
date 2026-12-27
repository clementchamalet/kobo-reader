package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Coffre : un dossier Obsidian synchronisé par un dépôt GitHub, gardé en texte sur la liseuse. Rien ne s'y passe tant que l'onglet
// Notes n'est pas demandé dans les réglages.
type Coffre struct {
	fichier   string // copie locale
	reglage   string // « propriétaire/dépôt », puis la branche si ce n'est pas main
	jetonIci  string // dépôt du jeton par l'ordinateur, visible par le câble
	jetonSur  string // sa place définitive, hors du disque visible
	api       string
	charge    bool
	d         donneesCoffre
	editions  []Edition         // faites ici, pas encore envoyées
	fiches    string            // dossier des fiches de lecture, vide s'il n'existe pas
	vues      map[string]*Note  // les notes telles qu'on les montre, modifications comprises
	noms      map[string]string // nom d'une note en minuscules -> chemin
	liens     map[string][]string
	retours   map[string][]string // notes qui mènent à celle-ci
	fait      chan struct{}       // synchronisation en cours
	prochaine time.Time           // pas d'essai automatique avant
	etat      string
	temoin    string // présent pendant le premier essai du Wi-Fi
	mefiant   bool   // cet essai s'est mal fini : on attend qu'on le redemande
}

type donneesCoffre struct {
	Tete   string           `json:"tete"`   // dernier commit connu
	Depuis int64            `json:"depuis"` // première synchronisation : les fiches faites à la main avant ne bougent pas
	Vu     int64            `json:"vu"`
	Notes  map[string]*Note `json:"notes"`
}

type Note struct {
	Sha   string `json:"sha"`
	Texte string `json:"texte"`
}

func ouvrirCoffre(dossier, prive string) *Coffre {
	c := &Coffre{fichier: filepath.Join(dossier, "coffre.json"), reglage: filepath.Join(dossier, "notes.txt"), jetonIci: filepath.Join(dossier, "jeton"),
		jetonSur: filepath.Join(prive, "jeton"), api: "https://api.github.com", temoin: filepath.Join(dossier, "wifi.essai")}
	if existe(c.temoin) {
		noter("la liseuse s'est arrêtée pendant son premier Wi-Fi : plus d'envoi automatique")
		c.mefiant, c.etat = true, "Wi-Fi interrompu"
	}
	if err := lireJSON(c.fichierEditions(), &c.editions); err != nil && !os.IsNotExist(err) {
		noter("modifications", err)
	}
	return c
}

var reDepot = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)

// depot lit l'adresse du coffre, choisie par le lecteur.
func (c *Coffre) depot() (nom, branche string) {
	b, _ := os.ReadFile(c.reglage)
	l := strings.Fields(strings.TrimPrefix(string(b), "\ufeff"))
	if len(l) == 0 || !reDepot.MatchString(l[0]) {
		return "", ""
	}
	if len(l) > 1 {
		return l[0], l[1]
	}
	return l[0], "main"
}

// aLHeure : un échange automatique est permis.
func (c *Coffre) aLHeure() bool { return !c.mefiant && !time.Now().Before(c.prochaine) }

func (c *Coffre) charger() {
	if c.charge {
		return
	}
	c.charge = true
	if err := lireJSON(c.fichier, &c.d); err != nil && !os.IsNotExist(err) {
		noter("coffre", err)
	}
	c.indexer()
}

func (c *Coffre) fichierEssais() string { return filepath.Join(filepath.Dir(c.fichier), "envoi.json") }

func (c *Coffre) fichierEditions() string {
	return filepath.Join(filepath.Dir(c.fichier), "editions.json")
}

func (c *Coffre) indexer() {
	c.vues = rejouer(c.d.Notes, c.editions)
	c.fiches = dossierFiches(c.vues)
	c.noms, c.liens, c.retours = make(map[string]string, len(c.vues)), nil, nil
	for p := range c.vues {
		c.noms[cleNote(p)] = p
	}
}

func cleNote(p string) string {
	return strings.ToLower(norm.NFC.String(strings.TrimSuffix(path.Base(p), ".md")))
}

func nomNote(p string) string { return norm.NFC.String(strings.TrimSuffix(path.Base(p), ".md")) }

var reRang = regexp.MustCompile(`^\d{1,2}\s*[-.)]\s+`)

// nomDossier retire le numéro et l'émoji qui servent au classement : « 3- 🧠 Idées » devient « Idées ».
func nomDossier(p string) string {
	n := norm.NFC.String(path.Base(p))
	if r := strings.TrimLeftFunc(reRang.ReplaceAllString(n, ""), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }); r != "" {
		return r
	}
	return n
}

// visible : une note, hors des dossiers cachés comme .obsidian et .trash.
func visible(p string) bool {
	return strings.HasSuffix(p, ".md") && p[0] != '.' && !strings.Contains(p, "/.")
}

// contenu d'un dossier, ou de tout le coffre pour "" : sous-dossiers puis notes, comme dans Obsidian.
func (c *Coffre) contenu(d string) (dossiers, notes []string) {
	m := map[string]bool{}
	if d != "" {
		d += "/"
	}
	for p := range c.vues {
		r, ok := strings.CutPrefix(p, d)
		if !ok {
			continue
		}
		if s, _, ok := strings.Cut(r, "/"); ok {
			m[d+s] = true
		} else {
			notes = append(notes, p)
		}
	}
	dossiers = slices.Collect(maps.Keys(m))
	trier := func(l []string, nom func(string) string) {
		sort.Slice(l, func(i, j int) bool { return naturel(sansAccent(nom(l[i]))) < naturel(sansAccent(nom(l[j]))) })
	}
	trier(dossiers, path.Base)
	trier(notes, nomNote)
	return dossiers, notes
}

// cible donne la note visée par [[cible#titre|alias]].
func (c *Coffre) cible(s string) string {
	s, _, _ = strings.Cut(s, "|")
	s, _, _ = strings.Cut(s, "#")
	return c.noms[cleNote(strings.TrimSpace(s))]
}

// liees : les notes que celle-ci cite, puis celles qui la citent.
func (c *Coffre) liees(p string) []string {
	if c.liens == nil {
		c.liens, c.retours = map[string][]string{}, map[string][]string{}
		for q, n := range c.vues {
			for t := n.Texte; ; {
				i := strings.Index(t, "[[")
				if i < 0 {
					break
				}
				k := strings.Index(t[i:], "]]")
				if k < 0 {
					break
				}
				if v := c.cible(t[i+2 : i+k]); v != "" && v != q && !slices.Contains(c.liens[q], v) {
					c.liens[q] = append(c.liens[q], v)
					c.retours[v] = append(c.retours[v], q)
				}
				t = t[i+k+2:]
			}
		}
		for _, l := range c.retours {
			sort.Slice(l, func(i, j int) bool { return cleNote(l[i]) < cleNote(l[j]) })
		}
	}
	r := slices.Clone(c.liens[p])
	for _, q := range c.retours[p] {
		if !slices.Contains(r, q) {
			r = append(r, q)
		}
	}
	return r
}

// --- Jeton

var reJeton = regexp.MustCompile(`^(github_pat|ghp)_\w{20,}$`)

// jeton lit la clé d'accès. Déposée par le câble, elle quitte aussitôt le disque visible.
func (c *Coffre) jeton() string {
	if b, err := os.ReadFile(c.jetonIci); err == nil {
		j := strings.TrimSpace(string(b))
		if !reJeton.MatchString(j) {
			noter("jeton : ce fichier n'en contient pas")
			c.etat = "Jeton illisible"
			return ""
		}
		err := os.MkdirAll(filepath.Dir(c.jetonSur), 0o755)
		if err == nil {
			err = os.WriteFile(c.jetonSur, []byte(j), 0o600)
		}
		if err == nil {
			err = os.Chmod(c.jetonSur, 0o600)
		}
		if err != nil {
			noter("jeton non rangé", err)
			return j
		}
		os.WriteFile(c.jetonIci, bytes.Repeat([]byte("0"), len(b)), 0o600)
		os.Remove(c.jetonIci)
		noter("jeton rangé dans la mémoire interne")
		c.prochaine = time.Time{}
		return j
	}
	b, _ := os.ReadFile(c.jetonSur)
	return strings.TrimSpace(string(b))
}

func (c *Coffre) resume() string {
	switch {
	case c.fait != nil:
		return "Synchronisation"
	case c.etat != "":
		return c.etat
	case c.d.Vu == 0:
		return "Pas encore reçu"
	}
	t := time.Unix(c.d.Vu, 0)
	if time.Since(t) < 20*time.Hour {
		return t.Format("15:04")
	}
	return dateCourte(t)
}

// --- GitHub

type github struct {
	w       *Toileur
	api     string
	depot   string // « /repos/propriétaire/dépôt »
	branche string
	jeton   string
	essais  string // fichier des envois dont on n'a pas la réponse
	anciens []tentative
}

var errJeton = errors.New("jeton refusé")
var errIntrouvable = errors.New("introuvable, ou hors de portée du jeton")
var errDepasse = errors.New("le dépôt a changé entre-temps")

func (g *github) demander(ctx context.Context, methode, chemin, forme string, corps any, f func(io.Reader) error) error {
	var c io.Reader
	if corps != nil {
		b, err := json.Marshal(corps)
		if err != nil {
			return err
		}
		c = bytes.NewReader(b)
	}
	q, err := http.NewRequestWithContext(ctx, methode, g.api+chemin, c)
	if err != nil {
		return err
	}
	q.Header.Set("Authorization", "Bearer "+g.jeton)
	q.Header.Set("Accept", forme)
	q.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	q.Header.Set("User-Agent", "liseuse/1.0")
	p, err := g.w.c.Do(q)
	if err != nil {
		return err
	}
	defer p.Body.Close()
	switch p.StatusCode {
	case 200, 201:
		return f(p.Body)
	case 404:
		return fmt.Errorf("%w (%s)", errIntrouvable, methode)
	case 401, 403:
		if p.Header.Get("X-RateLimit-Remaining") == "0" {
			return erreurHTTP(429)
		}
		return fmt.Errorf("%w (%d, %s)", errJeton, p.StatusCode, methode)
	case 409, 422:
		if methode == "PATCH" {
			return errDepasse
		}
	}
	return erreurHTTP(p.StatusCode)
}

func (g *github) json(ctx context.Context, methode, chemin string, corps, res any) error {
	return g.demander(ctx, methode, chemin, "application/vnd.github+json", corps, func(r io.Reader) error {
		return json.NewDecoder(io.LimitReader(r, 32<<20)).Decode(res)
	})
}

type objet struct {
	Sha string `json:"sha"`
}

func shaGit(b string) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00%s", len(b), b)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// notes relit la liste des fichiers et ne télécharge que les notes nouvelles ou modifiées.
func (g *github) notes(ctx context.Context, arbre string, avant map[string]*Note) (map[string]*Note, error) {
	var a struct {
		Coupe    bool `json:"truncated"`
		Fichiers []struct {
			Chemin string `json:"path"`
			Type   string `json:"type"`
			Sha    string `json:"sha"`
		} `json:"tree"`
	}
	if err := g.json(ctx, "GET", g.depot+"/git/trees/"+arbre+"?recursive=1", nil, &a); err != nil {
		return nil, err
	}
	if a.Coupe {
		return nil, errors.New("liste des notes incomplète")
	}
	connus := map[string]*Note{} // une note déplacée garde son contenu
	for _, n := range avant {
		connus[n.Sha] = n
	}
	r := map[string]*Note{}
	manque := map[string]*Note{}
	for _, f := range a.Fichiers {
		if f.Type != "blob" || !visible(f.Chemin) {
			continue
		}
		n := connus[f.Sha]
		if n == nil {
			n = &Note{Sha: f.Sha}
			connus[f.Sha], manque[f.Sha] = n, n
		}
		r[f.Chemin] = n
	}
	var w sync.WaitGroup
	var mu sync.Mutex
	var erreur error
	file := make(chan *Note)
	for range min(6, len(manque)) {
		w.Go(func() {
			for n := range file {
				err := g.demander(ctx, "GET", g.depot+"/git/blobs/"+n.Sha, "application/vnd.github.raw+json", nil, func(r io.Reader) error {
					b, err := io.ReadAll(io.LimitReader(r, 4<<20))
					if err == nil && shaGit(string(b)) != n.Sha {
						err = errors.New("note abîmée pendant le transfert")
					}
					n.Texte = string(b)
					return err
				})
				if err != nil {
					mu.Lock()
					erreur = err
					mu.Unlock()
				}
			}
		})
	}
	for _, n := range manque {
		file <- n
	}
	close(file)
	w.Wait()
	if erreur != nil {
		return nil, erreur
	}
	return r, nil
}

// publier ajoute un commit par-dessus celui que l'on vient de lire. Si quelqu'un d'autre est passé avant, rien n'est écrit.
// tentative : un commit que l'on a demandé de publier. Si la réponse se perd (Wi-Fi coupé, arrêt), on vérifie la fois suivante s'il
// est passé, pour ne pas rejouer des modifications déjà parties.
type tentative struct {
	Sha       string `json:"sha"`
	N         int    `json:"n"`
	Empreinte string `json:"empreinte"`
}

func empreinte(eds []Edition) string {
	b, _ := json.Marshal(eds)
	return shaGit(string(b))
}

// dejaParties dit combien de modifications, depuis la première, sont déjà dans la branche.
func (g *github) dejaParties(ctx context.Context, tete string, eds []Edition) (int, error) {
	for _, t := range g.anciens {
		if t.N > len(eds) || empreinte(eds[:t.N]) != t.Empreinte {
			continue
		}
		var r struct{ Status string }
		err := g.json(ctx, "GET", g.depot+"/compare/"+t.Sha+"..."+tete+"?per_page=1", nil, &r)
		if errors.Is(err, errIntrouvable) { // commit inconnu : il n'est jamais passé
			continue
		}
		if err != nil {
			return 0, err
		}
		if r.Status == "ahead" || r.Status == "identical" {
			return t.N, nil
		}
	}
	return 0, nil
}

func (g *github) publier(ctx context.Context, tete, arbre, message string, modifs map[string]string, eds []Edition) (string, error) {
	type entree struct {
		Chemin  string `json:"path"`
		Mode    string `json:"mode"`
		Type    string `json:"type"`
		Contenu string `json:"content"`
	}
	var l []entree
	for _, p := range slices.Sorted(maps.Keys(modifs)) {
		l = append(l, entree{p, "100644", "blob", modifs[p]})
	}
	var t, c, ref objet
	if err := g.json(ctx, "POST", g.depot+"/git/trees", map[string]any{"base_tree": arbre, "tree": l}, &t); err != nil {
		return "", err
	}
	if err := g.json(ctx, "POST", g.depot+"/git/commits", map[string]any{"message": message, "tree": t.Sha, "parents": []string{tete}}, &c); err != nil {
		return "", err
	}
	if g.essais != "" && len(eds) > 0 {
		b, err := json.Marshal([]tentative{{c.Sha, len(eds), empreinte(eds)}})
		if err == nil {
			err = ecrireFichier(g.essais, b)
		}
		if err != nil {
			return "", err
		}
	}
	return c.Sha, g.json(ctx, "PATCH", g.depot+"/git/refs/heads/"+g.branche, map[string]any{"sha": c.Sha, "force": false}, &ref)
}

// --- Synchronisation

type bilan struct {
	d       donneesCoffre
	dem     []*demande // complétées : fiche retenue
	change  bool
	envoyes int
	jouees  int // modifications qui sont dans ce que l'on a reçu
}

func (g *github) synchroniser(ctx context.Context, d donneesCoffre, voulues []*demande, eds []Edition) (*bilan, error) {
	reste, parties := eds, 0
	for essai := 0; ; essai++ {
		dem := make([]*demande, len(voulues)) // un envoi refusé ne laisse aucune trace dans l'essai suivant
		for i, x := range voulues {
			dem[i] = x.copie()
		}
		var ref struct{ Object objet }
		if err := g.json(ctx, "GET", g.depot+"/git/ref/heads/"+g.branche, nil, &ref); err != nil {
			return nil, err
		}
		tete := ref.Object.Sha
		if len(g.anciens) > 0 {
			n, err := g.dejaParties(ctx, tete, eds)
			if err != nil {
				return nil, err
			}
			parties, g.anciens = n, nil
			reste = eds[n:]
		}
		if tete == d.Tete && len(dem)+len(reste) == 0 {
			d.Vu = time.Now().Unix()
			return &bilan{d: d, jouees: parties}, nil
		}
		var c struct{ Tree objet }
		if err := g.json(ctx, "GET", g.depot+"/git/commits/"+tete, nil, &c); err != nil {
			return nil, err
		}
		notes := d.Notes
		if tete != d.Tete {
			var err error
			if notes, err = g.notes(ctx, c.Tree.Sha, d.Notes); err != nil {
				return nil, err
			}
		}
		if d.Depuis == 0 {
			d.Depuis = time.Now().Unix()
		}
		d.Tete, d.Notes, d.Vu = tete, notes, time.Now().Unix() // acquis, même si l'envoi doit être refait
		apres := rejouer(notes, reste)
		modifs, message := ecrireFiches(apres, dem, d.Depuis)
		if modifs == nil {
			modifs = map[string]string{}
		}
		if len(modifs) == 0 {
			message = ""
		}
		var miennes []string
		for p, n := range apres {
			if notes[p] == nil || notes[p].Texte != n.Texte {
				miennes = append(miennes, p)
				if _, ok := modifs[p]; !ok {
					modifs[p] = n.Texte
				}
			}
		}
		if len(miennes) > 0 {
			slices.Sort(miennes)
			message = strings.TrimSuffix(messageNotes(miennes)+" · "+message, " · ")
		}
		if len(modifs) == 0 {
			return &bilan{d: d, dem: dem, change: true, jouees: len(eds)}, nil
		}
		nouvelle, err := g.publier(ctx, tete, c.Tree.Sha, message, modifs, eds)
		if errors.Is(err, errDepasse) && essai < 4 {
			continue
		}
		if err != nil {
			return nil, err
		}
		notes = maps.Clone(notes)
		for p, t := range modifs {
			notes[p] = &Note{shaGit(t), t}
		}
		for _, x := range dem {
			if n := notes[x.fiche]; n != nil {
				x.sha = n.Sha
			}
		}
		d.Tete, d.Notes = nouvelle, notes
		return &bilan{d: d, dem: dem, change: true, envoyes: len(modifs), jouees: len(eds)}, nil
	}
}

// --- Fiches de lecture

// Lien d'un livre vers sa fiche. Chemin « - » : la fiche a été supprimée du coffre, on ne la recrée pas.
type LienFiche struct {
	Chemin string `json:"chemin"`
	Sha    string `json:"sha,omitempty"`
}

type citation struct {
	p       *Passage
	texte   string
	ou      string
	date    int64
	anciens []string // versions déjà écrites dans la fiche
	neuve   bool     // à envoyer
}

// demande : ce qu'un livre attend du coffre, copié pour le fil qui parle à GitHub.
type demande struct {
	livre, titre, auteur string
	fiche, sha           string
	cites                []*citation
}

func (d *demande) copie() *demande {
	n := *d
	n.cites = make([]*citation, len(d.cites))
	for i, c := range d.cites {
		x := *c
		n.cites[i] = &x
	}
	return &n
}

const sansFiche = "-"

func (p *Passage) aEnvoyer() bool { return len(p.Envoye) != 1 || p.Envoye[0] != p.propre() }

// demandes : les livres qui ont une citation à envoyer, ou qui viennent de dépasser 10 %. Jamais un manga.
func (a *App) demandes() (r []*demande) {
	b := a.b
	par := map[string][]*Passage{}
	for _, p := range b.passages {
		par[p.Livre] = append(par[p.Livre], p)
	}
	livres := map[string]bool{}
	for c, l := range par {
		if slices.ContainsFunc(l, (*Passage).aEnvoyer) {
			livres[c] = true
		}
	}
	for c, s := range b.etat.Suivis {
		if _, connu := b.etat.Noms[c]; b.fiches[c] == nil && !connu { // parti sans laisser de titre
			continue
		}
		if s != nil && b.etat.Fiches[c] == nil && (s.Etat == lu || s.Etat == enCours && s.Pct >= 10) {
			livres[c] = true
		}
	}
	for _, c := range slices.Sorted(maps.Keys(livres)) {
		f, l := b.fiches[c], b.etat.Fiches[c]
		if f != nil && f.manga() || strings.EqualFold(path.Ext(c), ".cbz") || l != nil && l.Chemin == sansFiche {
			continue
		}
		d := &demande{livre: c}
		d.titre, d.auteur = b.identite(c)
		d.titre = sansCapitales(d.titre)
		if l != nil {
			d.fiche, d.sha = l.Chemin, l.Sha
		}
		for _, p := range b.passagesDe(c) {
			d.cites = append(d.cites, &citation{p: p, texte: p.propre(), ou: p.Ou, date: p.Date, anciens: slices.Clone(p.Envoye), neuve: p.aEnvoyer()})
		}
		r = append(r, d)
	}
	return r
}

var reInterdit = regexp.MustCompile(`[\\/:*?"<>|#^\[\]]+`)

// nomFiche : le titre, sans ce qu'Obsidian refuse dans un nom de fichier.
func nomFiche(t string) string {
	t = strings.ReplaceAll(norm.NFC.String(t), "’", "'")
	return strings.Trim(espaces(reInterdit.ReplaceAllString(t, " ")), " .")
}

// sansCapitales : « LES FRÈRES KARAMAZOV » devient « Les Frères Karamazov ».
func sansCapitales(t string) string {
	if t != strings.ToUpper(t) || len(strings.Fields(t)) < 2 {
		return t
	}
	m := strings.Fields(strings.ToLower(t))
	for i, x := range m {
		if r := []rune(x); i == 0 || len(r) > 3 && !strings.Contains(" dans pour avec sans sous chez ", " "+x+" ") {
			m[i] = string(unicode.ToUpper(r[0])) + string(r[1:])
		}
	}
	return strings.Join(m, " ")
}

func titreCourt(t string) string {
	for _, s := range []string{" : ", ": ", " suivi de ", " suivi du "} {
		if i := strings.Index(t, s); i > 0 {
			t = t[:i]
		}
	}
	return t
}

// dossierFiches : créer un dossier « Fiches de lecture » dans le coffre suffit à demander les fiches.
func dossierFiches(notes map[string]*Note) (r string) {
	for p := range notes {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			if nomDossier(d) == "Fiches de lecture" && (r == "" || d < r) {
				r = d
			}
		}
	}
	return r
}

// ecrireFiches calcule les fichiers à écrire. Elle complète aussi chaque demande : la fiche retenue, ou « - ».
func ecrireFiches(notes map[string]*Note, dem []*demande, depuis int64) (map[string]string, string) {
	modifs := map[string]string{}
	base := dossierFiches(notes)
	if base == "" { // pas de dossier « Fiches de lecture » : le lecteur n'en veut pas
		return nil, ""
	}
	pas := base // ou son sous-dossier « Pas terminé », s'il existe
	fiches := []string{}
	for p := range notes {
		if strings.HasPrefix(p, base+"/") {
			fiches = append(fiches, p)
			if d := path.Dir(p); path.Dir(d) == base && norm.NFC.String(path.Base(d)) == "Pas terminé" {
				pas = d
			}
		}
	}
	sort.Strings(fiches)
	lire := func(p string) string {
		if t, ok := modifs[p]; ok {
			return t
		}
		return notes[p].Texte
	}
	livres, cites, titre := 0, 0, ""
	for _, d := range dem {
		neuves := 0
		for _, c := range d.cites {
			if c.neuve {
				neuves++
			}
		}
		if d.fiche != "" {
			d.fiche = suivreFiche(notes, fiches, d.fiche, d.sha)
			if d.fiche == "" { // supprimée dans Obsidian : c'est un choix
				d.fiche = sansFiche
				continue
			}
		} else if d.fiche = trouverFiche(notes, fiches, d.titre, d.auteur); d.fiche != "" {
			// Une fiche faite à la main garde ses citations telles quelles ; seules celles d'après la mise en service s'y ajoutent.
			vide := sectionVide(lire(d.fiche))
			for _, c := range d.cites {
				if c.neuve && !vide && c.date < depuis {
					c.neuve = false
					neuves--
				}
			}
		}
		avant, creee := "", false
		if d.fiche == "" {
			nom := nomFiche(d.titre)
			if nom == "" {
				continue
			}
			for p := range notes {
				if cleNote(p) == strings.ToLower(nom) { // deux notes du même nom rendraient les liens ambigus
					nom += " (livre)"
					break
				}
			}
			d.fiche, creee = pas+"/"+nom+".md", true
			if _, ok := modifs[d.fiche]; ok {
				d.fiche = pas + "/" + nom + " - " + nomFiche(d.auteur) + ".md"
			}
			avant = ficheVierge(d.auteur)
		} else {
			avant = lire(d.fiche)
		}
		apres := avant
		if neuves > 0 {
			apres = citer(avant, d.cites)
		}
		if creee || apres != avant {
			modifs[d.fiche] = apres
			livres++
			cites += neuves
			titre = d.titre
		}
	}
	m := "📖 lecture: "
	if livres == 1 {
		m += titre
	} else {
		m += fmt.Sprint(livres, " fiches")
	}
	if cites > 0 {
		m += ", " + pluriel(cites, "citation", "citations")
	}
	return modifs, m
}

// suivreFiche retrouve une fiche déplacée ou renommée.
func suivreFiche(notes map[string]*Note, fiches []string, p, sha string) string {
	if notes[p] != nil {
		return p
	}
	for _, f := range fiches {
		if cleNote(f) == cleNote(p) {
			return f
		}
	}
	for _, f := range fiches {
		if sha != "" && notes[f].Sha == sha {
			return f
		}
	}
	return ""
}

// trouverFiche cherche une fiche déjà faite pour ce livre, d'après son titre, entier ou abrégé.
func trouverFiche(notes map[string]*Note, fiches []string, titre, auteur string) string {
	cle := func(s string) string { return titreCle(mots(s)) } // sans les articles
	t, court := cle(titre), cle(titreCourt(titre))
	for _, f := range fiches {
		if n := cle(nomNote(f)); n != "" && n == t {
			return f
		}
	}
	nom := mots(auteur)
	for _, f := range fiches {
		n := cle(nomNote(f))
		if n == "" || n != court && !strings.HasPrefix(t+" ", n+" ") && !strings.HasPrefix(n+" ", t+" ") {
			continue
		}
		if len(nom) > 0 && slices.Contains(mots(notes[f].Texte), nom[len(nom)-1]) {
			return f
		}
	}
	return ""
}

func ficheVierge(auteur string) string {
	if auteur != "" {
		auteur += "\n\n"
	}
	return auteur + "## Résumé\n\n## Citations\n\n---\n#lecture\n"
}

// section donne les bornes du contenu de « ## Citations », ou -1.
func section(t string) (int, int) {
	debut, pos := -1, 0
	for _, l := range strings.SplitAfter(t, "\n") {
		s := strings.TrimSpace(l)
		if debut < 0 {
			if strings.HasPrefix(s, "#") && strings.EqualFold(strings.TrimSpace(strings.Trim(s, "#")), "citations") {
				debut = pos + len(l)
			}
		} else if s == "---" || strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "## ") {
			return debut, pos
		}
		pos += len(l)
	}
	if debut < 0 {
		return -1, -1
	}
	return debut, len(t)
}

func sectionVide(t string) bool {
	a, z := section(t)
	return a >= 0 && strings.TrimSpace(t[a:z]) == ""
}

// lettres : ce qui reste d'un texte sans mise en forme ni ponctuation, pour comparer.
func lettres(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, norm.NFC.String(s))
}

func (c *citation) ligne() string { return "- \"" + c.texte + "\"" }

// citer ajoute les citations nouvelles à la fin de la section. Une citation prolongée remplace sa propre ligne ; rien d'autre ne change.
func citer(t string, cites []*citation) string {
	if a, _ := section(t); a < 0 { // section absente : juste avant le pied de la fiche
		pied := len(t)
		if i := strings.LastIndex("\n"+t, "\n---\n"); i >= 0 {
			pied = i
		}
		tete := strings.TrimRight(t[:pied], "\n")
		if tete != "" {
			tete += "\n\n"
		}
		t = tete + "## Citations\n\n" + t[pied:]
	}
	var deja []string
	for l := range strings.SplitSeq(t, "\n") {
		deja = append(deja, lettres(l))
	}
	presente := func(c string) bool {
		c = lettres(c)
		return slices.ContainsFunc(deja, func(l string) bool { return l == c || len(c) > 25 && strings.Contains(l, c) })
	}
	var b strings.Builder
	for _, c := range cites {
		if !c.neuve {
			continue
		}
		pose := false
		for _, v := range c.anciens {
			vieille := "\n- \"" + v + "\"\n"
			i := strings.Index(t, vieille)
			if i < 0 {
				continue
			}
			if !pose {
				t = t[:i+1] + c.ligne() + "\n" + t[i+len(vieille):]
				pose = true
				continue
			}
			fin := i + len(vieille) // deux citations réunies n'en font plus qu'une : page et ligne vide de la seconde partent aussi
			for k := 0; k < 2; k++ {
				n := strings.IndexByte(t[fin:], '\n')
				if n < 0 || k == 0 && !strings.HasPrefix(t[fin:], "\t") {
					continue
				}
				if k == 1 && n > 0 {
					break
				}
				fin += n + 1
			}
			t = t[:i+1] + t[fin:]
		}
		if pose || presente(c.texte) {
			continue
		}
		b.WriteString(c.ligne() + "\n")
		if c.ou != "" {
			b.WriteString("\t" + c.ou + "\n")
		}
		b.WriteByte('\n')
	}
	if b.Len() == 0 {
		return t
	}
	a, z := section(t)
	corps := strings.TrimRight(t[a:z], " \t\n")
	if corps != "" {
		corps += "\n\n"
	}
	return t[:a] + corps + b.String() + t[z:]
}

// Ces titres disent déjà ce qu'ils sont.
var rePartie = regexp.MustCompile(`(?i)^(?:chapitre|chap\.|partie|livre|acte|scène|tome|section|introduction|préface|prologue|préambule|présentation|avant-propos|conclusion|épilogue|postface|annexe|(?:premi|deuxi|second|troisi|quatri|cinqui|sixi|septi|huiti)\S*\s+(?:partie|livre|section|carnet))(?:[^\pL]|$)`)

// lieu écrit l'endroit d'une citation comme dans les fiches existantes : Chapitre "Le passeur".
func lieu(livre, titre string) string {
	t := espaces(strings.NewReplacer("\u00a0", " ", "\u202f", " ").Replace(titre))
	if n := len(livre); n > 0 && len(t) > n+2 && strings.EqualFold(t[:n], livre) && t[n:n+2] == ", " { // le livre pour seul parent
		t = t[n+2:]
	}
	romain := func(m string) bool { return reRomain.MatchString(strings.Trim(m, ",.: ")) }
	switch {
	case t == "":
		return ""
	case rePartie.MatchString(t):
		if t == strings.ToUpper(t) { // « PREMIÈRE PARTIE, IV »
			m := strings.Fields(t)
			for i, x := range m {
				if !romain(x) {
					m[i] = strings.ToLower(x)
				}
			}
			r := []rune(strings.Join(m, " "))
			t = string(unicode.ToUpper(r[0])) + string(r[1:])
		}
		return t
	case numero(t) > 0:
		return "Chapitre " + strings.TrimRight(t, ".")
	}
	return "Chapitre \"" + strings.ReplaceAll(t, "\"", "'") + "\""
}

// --- Côté interface

// aSynchroniser dit s'il y a quelque chose à envoyer, et si c'est le moment d'essayer.
func (a *App) aSynchroniser() bool {
	c := a.coffre
	if !a.b.etat.Notes || !c.aLHeure() {
		return false
	}
	c.charger()
	return (len(c.editions) > 0 || c.fiches != "" && len(a.demandes()) > 0) && c.jeton() != ""
}

// synchroniser parle à GitHub en arrière-plan. Le canal rendu se ferme dès que le réseau n'est plus nécessaire.
func (a *App) synchroniser() chan struct{} {
	c := a.coffre
	if !a.b.etat.Notes {
		return nil
	}
	if c.fait != nil {
		return c.fait
	}
	j := c.jeton()
	depot, branche := c.depot()
	switch {
	case depot == "":
		c.etat = "Dépôt à indiquer"
		return nil
	case j == "":
		if c.etat != "Jeton illisible" {
			c.etat = "Jeton absent"
		}
		return nil
	}
	c.charger()
	g := &github{w: a.reseau.w, api: c.api, depot: "/repos/" + depot, branche: branche, jeton: j, essais: c.fichierEssais()}
	if err := lireJSON(g.essais, &g.anciens); err != nil && !os.IsNotExist(err) {
		noter("envoi précédent", err)
	}
	dem, d, eds := a.demandes(), c.d, slices.Clone(c.editions)
	if !a.b.etat.WifiSur {
		if f, err := os.Create(c.temoin); err == nil {
			f.Sync()
			f.Close()
			syscall.Sync()
		}
	}
	var r *bilan
	c.fait = a.reseau.lancer(90*time.Second, func(ctx context.Context) (err error) {
		if r, err = g.synchroniser(ctx, d, dem, eds); err == nil {
			var b []byte
			if b, err = json.Marshal(&r.d); err == nil {
				err = ecrireFichier(c.fichier, b)
			}
		}
		return err
	}, func(err error) { a.synchronise(r, err) })
	return c.fait
}

func (a *App) synchronise(r *bilan, err error) {
	c := a.coffre
	c.fait, c.etat, c.mefiant = nil, "", false
	os.Remove(c.temoin)
	if err != nil {
		noter("coffre", err)
		c.prochaine = time.Now().Add(30 * time.Minute)
		switch {
		case errors.Is(err, errJeton):
			c.etat = "Jeton refusé"
		case errors.Is(err, errIntrouvable):
			c.etat = "Dépôt introuvable"
		case errors.Is(err, errInconnu):
			c.etat = "Aucun Wi-Fi connu"
		case errors.Is(err, errWifi):
			c.etat = "Wi-Fi indisponible"
		default:
			c.etat = "Pas de réponse"
		}
	}
	if r != nil {
		c.d = r.d
		if !a.b.etat.WifiSur {
			a.b.etat.WifiSur, a.sale = true, true
		}
		c.prochaine = time.Time{}
		if r.jouees > 0 { // celles faites pendant l'échange attendent le suivant
			c.editions = slices.Clone(c.editions[r.jouees:])
			a.saleEd = true
		}
		if r.change {
			c.indexer()
		}
		for _, d := range r.dem {
			if d.fiche == "" {
				continue
			}
			if d.fiche == sansFiche {
				a.b.etat.Fiches[d.livre] = &LienFiche{Chemin: sansFiche}
			} else {
				a.b.etat.Fiches[d.livre] = &LienFiche{d.fiche, d.sha}
			}
			for _, x := range d.cites {
				x.p.Envoye = []string{x.texte}
			}
			a.sale, a.salePass = true, true
		}
		if r.envoyes > 0 {
			noter("coffre :", pluriel(r.envoyes, "note envoyée", "notes envoyées"))
		}
		a.enregistrer()
		os.Remove(c.fichierEssais())
		os.Remove(c.fichierEssais() + ".avant")
	}
	if a.endormi {
		return
	}
	switch e := a.haut().(type) {
	case *Liste:
		if e.notes && (err != nil || r != nil && r.change) {
			a.montrer(menus)
		}
	case *Reglages:
		a.montrer(menus)
	}
}

// identite : titre et auteur d'un livre, même s'il a quitté la liseuse.
func (b *Biblio) identite(c string) (string, string) {
	if f := b.fiches[c]; f != nil {
		return f.Titre, f.Auteur
	}
	if n, ok := b.etat.Noms[c]; ok {
		return n[0], n[1]
	}
	t, _, _ := strings.Cut(strings.TrimSuffix(path.Base(c), ".epub"), " -- ")
	return t, ""
}
