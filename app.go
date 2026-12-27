package main

import (
	"bytes"
	"encoding/json"
	"image"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func noter(v ...any) { log.Println(v...) }

// mode de rafraîchissement du panneau, du plus rapide au plus propre.
type mode int

const (
	vif     mode = iota // noir et blanc immédiat : curseurs, clavier, surlignage
	menus               // le pilote choisit selon le contenu
	page                // tourne de page sans clignotement ni traces
	planche             // image en niveaux de gris
	propre              // nettoyage complet, avec clignotement
)

type contact struct {
	x, y int
	etat int // 0 posé, 1 déplacé, 2 levé
}

type touche int

const (
	marche touche = iota
	rabatFerme
	rabatOuvert
	extinction
)

// Appareil : tout ce qui dépend de la machine. Une implémentation pour la Kobo, une pour les essais.
type Appareil interface {
	afficher(t *Toile, r image.Rectangle, m mode, nuit bool)
	attendre()  // fin du dernier rafraîchissement
	reveiller() // alimente le panneau dès que le doigt touche, pour gagner le temps de mise sous tension
	lumiere(intensite, chaleur int)
	batterie() (pct int, branche bool)
	// dormir rend la main au réveil. eclairee : la lumière reste un moment sur l'écran de veille. pret se ferme quand le réseau
	// n'est plus utilisé : pas de veille profonde avant.
	dormir(eclairee bool, pret <-chan struct{})
	wifi(allume bool) error             // la puce et wpa_supplicant, sans attendre de connexion
	wpa(args ...string) (string, error) // une commande à wpa_supplicant
	adresse() error                     // une fois connecté
	contacts() <-chan contact
	touches() <-chan touche
}

type zone struct {
	r          image.Rectangle
	tap, tenir func()
	glisser    func(f float64, fin bool)
}

type Ecran interface{ dessiner(a *App) }

// Un écran peut réagir aux gestes qui ne visent aucune zone.
type balayable interface{ balayer(a *App, sens int) } // +1 : suite, -1 : retour
type tenable interface {
	tenu(a *App, x, y int, fin bool)
} // doigt posé longtemps, puis déplacé
type preparable interface{ preparer(a *App) }
type fermable interface{ fermer(a *App) }

type App struct {
	ap       Appareil
	b        *Biblio
	t        *Toile
	affiche  []uint8 // ce que montre réellement l'écran
	pile     []Ecran
	zones    []zone
	taches   chan func()
	polices  [2]map[int]*Police
	j        *jeu
	nuitOn   bool
	sale     bool // état à enregistrer
	salePass bool
	saleEd   bool        // modifications des notes
	touche   image.Point // dernier endroit posé
	saleBib  bool
	endormi  bool
	fin      bool
	essai    string // témoin posé par demarrer.sh
	branche  bool   // câble branché
	sans     int    // lectures de suite contraires à branche
	demande  bool   // « Connecter à l'ordinateur ? » est à l'écran
	sortie   int    // code rendu à lancer.sh
	message  string
	dernier  time.Time
	reseau   *Reseau
	coffre   *Coffre
	jn       *jeu // notes Obsidian
	dico     *Dico
	photo    string // dernière photo de veille
	pages    int    // depuis le dernier nettoyage
	retard   bool   // des pages ont été sautées sans être affichées
}

func nouvelleApp(ap Appareil, b *Biblio) *App {
	a := &App{ap: ap, b: b, t: nouvelleToile(jour), taches: make(chan func(), 16), dernier: time.Now()}
	a.polices = [2]map[int]*Police{{}, {}}
	a.affiche = make([]uint8, L*H)
	a.j = nouveauJeu(b.etat.Texte)
	a.dico = &Dico{chemin: filepath.Join(b.racine, ".kobo/dict/dicthtml-fr.zip")}
	a.reseau = ouvrirReseau(a)
	a.coffre = ouvrirCoffre(b.dossier, b.prive)
	a.appliquerLumiere()
	a.pile = []Ecran{a.bibliotheque(enCours)}
	return a
}

// --- Affichage

func (a *App) lit(taille float64) *Police { return a.police(0, taille) }
func (a *App) atk(taille float64) *Police { return a.police(1, taille) }

func (a *App) police(f int, taille float64) *Police {
	k := int(taille * 10)
	p := a.polices[f][k]
	if p == nil {
		src := ttfInterface
		if f == 0 {
			src = ttfRomain
			if taille >= 20 {
				src = ttfTitre
			}
		}
		p = ouvrirPolice(src, taille*L/402)
		a.polices[f][k] = p
	}
	return p
}

// txt écrit s centré verticalement sur yc. x, yc et les tailles sont en unités de maquette ; ancre : 0 gauche, 1 centre, 2 droite.
func (a *App) txt(p *Police, x, yc float64, s string, g uint8, ancre int) float64 {
	l := p.largeur(s)
	px := float32(x*L/402) - l*float32(ancre)/2
	a.t.ecrire(p, px, u(yc)+int(p.ppem)*35/6400, s, g)
	return float64(l) * 402 / L
}

func rect(x, y, w, h float64) image.Rectangle { return image.Rect(u(x), u(y), u(x+w), u(y+h)) }

// trait remplit un filet ; l'épaisseur ne descend jamais sous un pixel.
func (a *App) trait(x, y, w, e float64, g uint8) {
	r := rect(x, y, w, 0)
	r.Max.Y = r.Min.Y + max(1, u(e))
	a.t.remplir(r, g)
}

func (a *App) zone(x, y, w, h float64, tap func()) {
	a.zones = append(a.zones, zone{r: rect(x, y, w, h), tap: tap})
}

func (a *App) haut() Ecran { return a.pile[len(a.pile)-1] }

// montrer redessine l'écran courant et n'envoie au panneau que les bandes qui ont changé.
func (a *App) montrer(m mode) {
	a.zones = a.zones[:0]
	a.haut().dessiner(a)
	if a.message != "" {
		a.t.remplir(rect(0, 497, 402, 46), a.t.encre)
		a.txt(a.atk(15), 201, 520, a.message, a.t.papier, 1)
	}
	if a.demande {
		a.demanderCable()
	}
	a.presenter(m)
}

func (a *App) presenter(m mode) {
	if m == propre {
		copy(a.affiche, a.t.Pix)
		a.ap.afficher(a.t, a.t.Rect, propre, a.nuitOn)
		a.pages = 0
		return
	}
	const joint = 96 // deux changements plus proches que cela partent ensemble
	debut, fin, x0, x1 := -1, 0, L, 0
	envoyer := func() {
		if debut >= 0 {
			a.ap.afficher(a.t, image.Rect(x0, debut, x1, fin), m, a.nuitOn)
		}
		debut, x0, x1 = -1, L, 0
	}
	for y := 0; y < H; y++ {
		n, v := a.t.Pix[y*L:][:L], a.affiche[y*L:][:L]
		if bytes.Equal(n, v) {
			continue
		}
		if debut >= 0 && y-fin > joint && m != page {
			envoyer()
		}
		if debut < 0 {
			debut = y
		}
		fin = y + 1
		i := 0
		for n[i] == v[i] {
			i++
		}
		x0 = min(x0, i)
		i = L - 1
		for n[i] == v[i] {
			i--
		}
		x1 = max(x1, i+1)
		copy(v, n)
	}
	envoyer()
}

// differer dit s'il faut sauter l'affichage : d'autres touchers attendent déjà, seule la dernière page compte.
func (a *App) differer() bool {
	if len(a.ap.contacts()) >= 2 {
		a.retard = true
	}
	return a.retard && len(a.ap.contacts()) >= 2
}

func (a *App) ouvrir(e Ecran) {
	a.pile = append(a.pile, e)
	a.montrer(menus)
}

func (a *App) retour() {
	if f, ok := a.haut().(fermable); ok {
		f.fermer(a)
	}
	if len(a.pile) > 1 {
		a.pile = a.pile[:len(a.pile)-1]
	}
	a.montrer(menus)
}

// toutFermer ne laisse que le premier écran.
func (a *App) toutFermer() {
	for i := len(a.pile) - 1; i > 0; i-- {
		if f, ok := a.pile[i].(fermable); ok {
			f.fermer(a)
		}
	}
	a.pile = a.pile[:1]
}

func (a *App) accueil() {
	a.toutFermer()
	a.pile[0] = a.bibliotheque(enCours)
	a.montrer(menus)
	if a.aSynchroniser() { // le livre est fermé : ses citations partent
		a.synchroniser()
	}
}

// ouvert rend la lecture en cours de ce livre, remise au premier plan.
func (a *App) ouvert(f *Fiche) *Lecture {
	for i, x := range a.pile {
		if e, ok := x.(*Lecture); ok && e.f.Chemin == f.Chemin {
			a.pile = a.pile[:i+1]
			return e
		}
	}
	return nil
}

func (a *App) dire(s string) {
	a.message = s
	a.montrer(menus)
	time.AfterFunc(2500*time.Millisecond, func() {
		a.taches <- func() {
			if a.message == s {
				a.message = ""
				if !a.endormi {
					a.montrer(menus)
				}
			}
		}
	})
}

// --- Lumière

func (a *App) nuitVoulue() bool {
	switch a.b.etat.Lumiere.Mode {
	case 1:
		return true
	case 2:
		h := time.Now().Hour()
		return h >= 21 || h < 7
	}
	return false
}

func (a *App) appliquerLumiere() {
	l := &a.b.etat.Lumiere
	a.ap.lumiere(l.Intensite, l.Chaleur)
	a.nuitOn = a.nuitVoulue()
	a.t.palette = jour
	if a.nuitOn {
		a.t.palette = nuit
	}
}

// --- Enregistrement

func (a *App) enregistrer() {
	ecrire := func(quoi *bool, f string, v any) {
		if !*quoi {
			return
		}
		*quoi = false
		b, err := json.Marshal(v)
		if err == nil {
			err = ecrireFichier(filepath.Join(a.b.dossier, f), b)
		}
		if err != nil {
			noter("enregistrement", f, err)
		}
	}
	ecrire(&a.sale, "etat.json", &a.b.etat)
	ecrire(&a.saleEd, "editions.json", a.coffreEditions())
	ecrire(&a.salePass, "passages.json", a.b.passages)
	ecrire(&a.saleBib, "biblio.json", a.b.fiches)
}

func (a *App) coffreEditions() []Edition {
	if a.coffre == nil {
		return nil
	}
	if e, ok := a.haut().(*Editeur); ok && a.endormi { // une batterie vide ne doit pas emporter la phrase en cours
		if ed, ok := e.edition(); ok {
			return append(slices.Clone(a.coffre.editions), ed)
		}
	}
	return a.coffre.editions
}

// examinerNouveaux complète la bibliothèque en arrière-plan ; la liste reste utilisable pendant ce temps.
func (a *App) examinerNouveaux() {
	nouveaux, change := a.b.parcourir()
	a.saleBib = a.saleBib || change
	if len(nouveaux) == 0 {
		return
	}
	go func() {
		for i, f := range nouveaux {
			a.b.examiner(f)
			dernier := i == len(nouveaux)-1
			a.taches <- func() {
				a.b.fiches[f.Chemin] = f
				for _, t := range tailles {
					delete(a.b.couvs, f.Chemin+t.suffixe)
				}
				a.saleBib = true
				if _, ok := a.haut().(*Liste); ok && !a.endormi && (dernier || i%6 == 5) {
					a.montrer(menus)
				}
			}
		}
	}()
}

// prouver : l'écran et le tactile répondent, le démarrage direct est donc bon. Sinon le suivant irait au logiciel Kobo.
func (a *App) prouver() {
	if a.essai != "" {
		os.Remove(a.essai)
		a.essai = ""
	}
}

// --- Boucle principale : tout l'état est touché par ce seul fil.

func (a *App) boucle() {
	a.essai = filepath.Join(a.b.dossier, "demarrage.essai")
	var pose contact
	var touche bool
	var actif *zone
	var tenu, bouge bool
	attente := time.NewTimer(time.Hour)
	attente.Stop()
	veille := time.NewTimer(time.Minute)
	taps, boutons := a.ap.contacts(), a.ap.touches()
	_, a.branche = a.ap.batterie()
	cable := time.NewTicker(2 * time.Second)
	defer cable.Stop()
	for !a.fin {
		if a.retard && len(taps) == 0 && !touche {
			a.retard = false
			a.montrer(page)
			if e, ok := a.haut().(preparable); ok {
				e.preparer(a)
			}
		}
		select {
		case f := <-a.taches:
			f()
		case <-veille.C:
			veille.Reset(time.Minute)
			if a.nuitOn != a.nuitVoulue() && !touche { // mode automatique
				a.appliquerLumiere()
				a.montrer(propre)
			}
			if time.Since(a.dernier) >= time.Duration(a.b.etat.Veille)*time.Minute {
				a.dormir(true)
			} else if time.Since(a.dernier) > 50*time.Second {
				a.enregistrer()
			}
		case <-cable.C:
			a.suivreCable()
		case t := <-boutons:
			a.prouver()
			switch t {
			case marche, rabatFerme:
				a.dormir(t == marche)
			case extinction:
				a.eteindre()
			}
		case <-attente.C:
			if !touche || bouge || actif != nil && actif.glisser != nil {
				continue
			}
			tenu = true
			if actif != nil && actif.tenir != nil {
				actif.tenir()
			} else if e, ok := a.haut().(tenable); ok {
				e.tenu(a, pose.x, pose.y, false)
			}
		case c, ok := <-taps:
			if !ok {
				return
			}
			a.dernier = time.Now()
			switch c.etat {
			case 0:
				a.ap.reveiller()
				a.touche = image.Pt(c.x, c.y)
				pose, touche, tenu, bouge, actif = c, true, false, false, nil
				for i := len(a.zones) - 1; i >= 0; i-- {
					if image.Pt(c.x, c.y).In(a.zones[i].r) {
						z := a.zones[i]
						actif = &z
						break
					}
				}
				if actif != nil && actif.glisser != nil {
					actif.glisser(fraction(actif.r, c.x), false)
				} else {
					attente.Reset(420 * time.Millisecond)
				}
			case 1:
				if !touche {
					continue
				}
				if actif != nil && actif.glisser != nil {
					if len(taps) == 0 { // en retard : seule la dernière position compte
						actif.glisser(fraction(actif.r, c.x), false)
					}
					continue
				}
				if abs(c.x-pose.x) > u(9) || abs(c.y-pose.y) > u(9) {
					bouge = true
				}
				if tenu && bouge && len(taps) == 0 {
					if e, ok := a.haut().(tenable); ok {
						e.tenu(a, c.x, c.y, false)
					}
				}
			case 2:
				a.prouver()
				if !touche {
					continue
				}
				touche = false
				attente.Stop()
				dx, dy := c.x-pose.x, c.y-pose.y
				switch {
				case actif != nil && actif.glisser != nil:
					actif.glisser(fraction(actif.r, c.x), true)
				case tenu:
					if e, ok := a.haut().(tenable); ok {
						e.tenu(a, c.x, c.y, true)
					}
				case max(abs(dx), abs(dy)) > u(26):
					if e, ok := a.haut().(balayable); ok {
						d := dx
						if abs(dy) > abs(dx) {
							d = dy
						}
						e.balayer(a, map[bool]int{true: 1, false: -1}[d < 0])
					}
				case actif != nil && actif.tap != nil:
					actif.tap()
				}
			}
		}
	}
	a.enregistrer()
}

func fraction(r image.Rectangle, x int) float64 {
	return borne(float64(x-r.Min.X)/float64(r.Dx()), 0, 1)
}

func abs(x int) int { return max(x, -x) }

// --- Veille

func (a *App) dormir(eclairee bool) {
	a.endormi = true
	if l, ok := a.haut().(*Lecture); ok {
		l.pause(a)
	}
	_, saisie := a.haut().(*Editeur)
	a.saleEd = a.saleEd || saisie
	a.enregistrer()
	a.zones = a.zones[:0]
	a.ecranVeille()
	a.presenter(propre)
	a.ap.attendre()
	envoi := a.coffre.fait
	if envoi == nil && a.aSynchroniser() {
		envoi = a.synchroniser()
	}
	pret, reveil := make(chan struct{}), make(chan struct{})
	if envoi == nil {
		a.reseau.couper()
		close(pret)
	} else {
		go func() {
			select {
			case <-envoi:
				a.reseau.couper()
			case <-reveil: // la suite se fait éveillée
			}
			close(pret)
		}()
	}
	a.ap.dormir(eclairee, pret)
	close(reveil)
	a.endormi, a.dernier = false, time.Now()
	if saisie {
		a.saleEd = true
		a.enregistrer()
	}
	for len(a.ap.contacts()) > 0 {
		<-a.ap.contacts()
	}
	for len(a.ap.touches()) > 0 {
		<-a.ap.touches()
	}
	nuitAvant := a.nuitOn
	a.appliquerLumiere()
	if l, ok := a.haut().(*Lecture); ok {
		if nuitAvant != a.nuitOn {
			l.oublier()
		}
		l.dernier = time.Now()
	}
	a.montrer(propre)
}

func (a *App) quitter() {
	a.toutFermer()
	a.fin = true
}

// --- Câble

// Codes rendus à lancer.sh.
const (
	codeConnecter = 3 // partager le disque, puis revenir
	codeEteindre  = 4
)

func (a *App) eteindre() {
	a.demande, a.sortie = false, codeEteindre
	a.quitter()
	a.page()
	a.txt(a.lit(22), 201, 272, "Éteinte", a.t.encre, 1)
	a.presenter(propre)
	a.ap.attendre()
	a.ap.lumiere(0, a.b.etat.Lumiere.Chaleur)
}

func (a *App) suivreCable() {
	_, b := a.ap.batterie()
	if b == a.branche {
		a.sans = 0
		return
	}
	if a.sans++; !b && a.sans < 2 { // au branchement, l'état de charge peut hésiter
		return
	}
	noter("câble branché :", b)
	a.sans, a.branche, a.demande = 0, b, b
	if b {
		a.dernier = time.Now()
	}
	a.montrer(menus)
}

func (a *App) demanderCable() {
	const y = 353
	a.zones = a.zones[:0]
	a.zone(0, 0, 402, 543, func() {}) // rien d'autre ne répond
	a.t.remplir(rect(0, y, 402, 190), a.t.papier)
	a.t.remplir(rect(0, y, 402, 2), a.t.encre)
	a.txt(a.lit(22), 201, y+38, "Connecter à l’ordinateur ?", a.t.encre, 1)
	a.txt(a.atk(15), 201, y+82, "Charger seulement", a.t.encre, 1)
	a.zone(0, y+60, 402, 48, func() { a.demande = false; a.montrer(menus) })
	a.t.remplir(rect(0, 483, 402, 60), a.t.encre)
	a.txt(a.lit(18), 201, 513, "Connecter", a.t.papier, 1)
	a.zone(0, 473, 402, 70, a.connecter)
}

func (a *App) connecter() {
	a.demande, a.sortie = false, codeConnecter
	a.quitter()
	a.page()
	a.txt(a.lit(22), 201, 272, "Connectée à l’ordinateur", a.t.encre, 1)
	a.presenter(menus)
	a.ap.attendre()
}

// --- Textes courants

func pct(v float64) string {
	n := int(v + 0.5)
	if v > 0 && n == 0 {
		n = 1
	}
	return strconv.Itoa(n) + "\u00a0%"
}

func pluriel(n int, un, plusieurs string) string {
	if n > 1 {
		return strconv.Itoa(n) + " " + plusieurs
	}
	return strconv.Itoa(n) + " " + un
}

var moisCourts = [...]string{"janv.", "févr.", "mars", "avril", "mai", "juin", "juil.", "août", "sept.", "oct.", "nov.", "déc."}

func moisAnnee(t int64) string {
	if t == 0 {
		return ""
	}
	d := time.Unix(t, 0)
	return moisCourts[d.Month()-1] + " " + strconv.Itoa(d.Year())
}

func duree(s int) string {
	h, m := s/3600, s/60%60
	if h == 0 {
		return strconv.Itoa(m) + " min"
	}
	return strconv.Itoa(h) + " h " + strconv.Itoa(m/10) + strconv.Itoa(m%10)
}

// envelopper coupe s en lignes d'au plus l pixels ; au-delà de n lignes, la dernière finit par « … ».
func envelopper(p *Police, s string, l float32, n int) []string {
	var r []string
	mots := strings.Split(s, " ")
	for i := 0; i < len(mots); {
		li := mots[i]
		i++
		for i < len(mots) && p.largeur(li+" "+mots[i]) <= l {
			li += " " + mots[i]
			i++
		}
		if len(r) == n-1 && i < len(mots) {
			return append(r, p.tronquer(li+" "+strings.Join(mots[i:min(len(mots), i+3)], " "), l))
		}
		r = append(r, p.tronquer(li, l))
	}
	return r
}

func supprimer(b *Biblio, f *Fiche) error {
	if err := os.Remove(b.ouvrable(f)); err != nil {
		return err
	}
	for _, t := range tailles {
		os.Remove(b.fichierCouv(f.Chemin, t.suffixe))
	}
	b.retenirNom(f.Chemin)
	delete(b.fiches, f.Chemin)
	delete(b.etat.Suivis, f.Chemin) // les passages restent
	return nil
}
