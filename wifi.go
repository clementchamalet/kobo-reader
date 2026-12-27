package main

import (
	"cmp"
	"context"
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Le Wi-Fi passe par wpa_supplicant, celui de la Kobo. Sa configuration n'est jamais modifiée : les réseaux ajoutés ici sont gardés
// à côté du jeton, hors du disque visible par le câble, et lui sont donnés à chaque allumage.

var (
	errInconnu = fmt.Errorf("%w : aucun réseau connu à portée", errWifi)
	errSecret  = errors.New("mot de passe refusé")
	errAdresse = errors.New("connecté, mais sans adresse")
)

// Acces : un réseau ajouté sur la liseuse. La clé est dérivée du mot de passe, qui n'est écrit nulle part ; vide pour un réseau ouvert.
type Acces struct {
	Ssid string `json:"ssid"` // en hexadécimal : un nom de réseau n'est pas toujours du texte
	Cle  string `json:"cle,omitempty"`
}

// Antenne : un réseau à portée.
type Antenne struct {
	ssid   string
	signal int
	genre  int
}

const (
	netCle = iota
	netOuvert
	netAutre // entreprise, WEP, WPA3 seul
)

// cleWifi rend la clé WPA d'un mot de passe, ou "" s'il ne peut pas être bon.
func cleWifi(ssid, secret string) string {
	if len(secret) == 64 {
		if _, err := hex.DecodeString(secret); err == nil {
			return strings.ToLower(secret)
		}
	}
	if len(secret) < 8 || len(secret) > 63 {
		return ""
	}
	b, err := pbkdf2.Key(sha1.New, secret, []byte(ssid), 4096, 32)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// decoderSsid défait l'écriture de wpa_supplicant : \xc3\xa9, \", \\...
func decoderSsid(s string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b = append(b, s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b = append(b, '\n')
		case 'r':
			b = append(b, '\r')
		case 't':
			b = append(b, '\t')
		case 'e':
			b = append(b, 27)
		case 'x':
			if i+2 < len(s) {
				if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
					b = append(b, byte(v))
					i += 2
					continue
				}
			}
			b = append(b, 'x')
		default:
			b = append(b, s[i])
		}
	}
	return string(b)
}

// lireAntennes lit « scan_results » : une ligne par borne, réunies par nom, la plus forte d'abord.
func lireAntennes(s string) (l []Antenne) {
	for x := range strings.Lines(s) {
		c := strings.SplitN(strings.TrimRight(x, "\r\n"), "\t", 5)
		if len(c) < 5 {
			continue
		}
		a := Antenne{ssid: decoderSsid(c[4]), genre: netOuvert}
		a.signal, _ = strconv.Atoi(c[2])
		switch f := c[3]; {
		case strings.Contains(f, "PSK"):
			a.genre = netCle
		case strings.Contains(f, "WPA"), strings.Contains(f, "RSN"), strings.Contains(f, "WEP"), strings.Contains(f, "OWE"):
			a.genre = netAutre
		}
		if strings.Trim(a.ssid, "\x00") == "" {
			continue
		}
		if i := slices.IndexFunc(l, func(b Antenne) bool { return b.ssid == a.ssid }); i >= 0 {
			l[i].signal, l[i].genre = max(l[i].signal, a.signal), min(l[i].genre, a.genre)
			continue
		}
		l = append(l, a)
	}
	slices.SortStableFunc(l, func(a, b Antenne) int { return cmp.Compare(b.signal, a.signal) })
	return l
}

// --- wpa_supplicant

func (r *Reseau) wpa(args ...string) (string, error) {
	s, err := r.a.ap.wpa(args...)
	s = strings.TrimSpace(s)
	if err == nil && strings.HasPrefix(s, "FAIL") {
		err = errors.New(s)
	}
	if err != nil {
		err = fmt.Errorf("wpa_cli %s : %w", args[0], err) // jamais les arguments : la clé en fait partie
	}
	return s, err
}

func (r *Reseau) statut() map[string]string {
	m := map[string]string{}
	s, _ := r.wpa("status")
	for x := range strings.Lines(s) {
		if k, v, ok := strings.Cut(strings.TrimSpace(x), "="); ok {
			m[k] = v
		}
	}
	return m
}

type connu struct{ id, ssid, etat string }

func (r *Reseau) connus() (l []connu) {
	s, _ := r.wpa("list_networks")
	for x := range strings.Lines(s) {
		c := strings.Split(strings.TrimRight(x, "\r\n"), "\t")
		if len(c) < 2 {
			continue
		}
		if _, err := strconv.Atoi(c[0]); err == nil {
			l = append(l, connu{c[0], decoderSsid(c[1]), c[len(c)-1]})
		}
	}
	return l
}

// ajouter donne un réseau à wpa_supplicant et rend son numéro.
func (r *Reseau) ajouter(x Acces) (id string, err error) {
	if id, err = r.wpa("add_network"); err != nil {
		return "", err
	}
	ls := strings.Fields(id)
	if len(ls) == 0 {
		return "", errors.New("wpa_cli add_network : pas de numéro")
	}
	id = ls[len(ls)-1]
	_, err = r.wpa("set_network", id, "ssid", x.Ssid)
	if err == nil {
		if x.Cle == "" {
			_, err = r.wpa("set_network", id, "key_mgmt", "NONE")
		} else {
			_, err = r.wpa("set_network", id, "psk", x.Cle)
		}
	}
	if err != nil {
		r.wpa("remove_network", id)
		return "", err
	}
	return id, nil
}

// seul retire les autres entrées du même nom : un ancien mot de passe ne doit pas concurrencer le nouveau.
func (r *Reseau) seul(id, ssid string) {
	for _, c := range r.connus() {
		if c.ssid == ssid && c.id != id {
			r.wpa("remove_network", c.id)
		}
	}
}

// preparer allume la puce sans se connecter. mu est tenu.
func (r *Reseau) preparer() error {
	if r.puce {
		return nil
	}
	if err := r.a.ap.wifi(true); err != nil {
		r.a.ap.wifi(false)
		return fmt.Errorf("%w : %w", errWifi, err)
	}
	r.puce = true
	for _, x := range r.lireAcces() {
		id, err := r.ajouter(x)
		if err != nil {
			noter("wifi", err)
			continue
		}
		b, _ := hex.DecodeString(x.Ssid)
		r.seul(id, string(b))
	}
	r.wpa("enable_network", "all")
	return nil
}

func patienter(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// connecter attend l'un des réseaux connus, puis demande une adresse. mu est tenu.
func (r *Reseau) connecter(ctx context.Context) error {
	debut := time.Now()
	for i := 0; ; i++ {
		s := r.statut()
		if s["wpa_state"] == "COMPLETED" {
			if err := r.a.ap.adresse(); err != nil {
				return fmt.Errorf("%w : %w", errWifi, err)
			}
			r.nommer(decoderSsid(s["ssid"]))
			return nil
		}
		passe := time.Since(debut)
		if passe > 20*pasWifi || passe > 6*pasWifi && i%4 == 0 {
			vus, connus := r.antennes(), r.connus()
			aucun := len(vus) > 0 && !slices.ContainsFunc(vus, func(a Antenne) bool {
				return slices.ContainsFunc(connus, func(c connu) bool { return c.ssid == a.ssid })
			})
			if aucun || len(connus) == 0 || passe > 20*pasWifi {
				noter("wifi : état", s["wpa_state"], len(vus), "à portée", len(connus), "connus")
				if aucun || len(connus) == 0 {
					return errInconnu
				}
				return fmt.Errorf("%w : pas de connexion", errWifi)
			}
		}
		if err := patienter(ctx, pasWifi/4); err != nil {
			return err
		}
	}
}

// pasWifi : l'unité de temps des attentes, raccourcie par les tests.
var pasWifi = time.Second

func (r *Reseau) antennes() []Antenne {
	s, _ := r.wpa("scan_results")
	return lireAntennes(s)
}

// joindre se connecte à un réseau précis. nouveau : avec cette clé, gardée si elle est bonne.
func (r *Reseau) joindre(ctx context.Context, ssid string, nouveau *Acces) (err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := r.preparer(); err != nil {
		return err
	}
	id := ""
	if nouveau != nil {
		if id, err = r.ajouter(*nouveau); err != nil {
			return err
		}
	} else {
		for _, c := range r.connus() {
			if c.ssid == ssid {
				id = c.id
			}
		}
		if id == "" {
			return errInconnu
		}
	}
	r.allume = false
	r.nommer("")
	r.w.c.CloseIdleConnections()
	defer func() {
		if err != nil && !errors.Is(err, errAdresse) && nouveau != nil {
			r.wpa("remove_network", id)
		}
		r.wpa("enable_network", "all") // choisir un réseau avait écarté les autres
		if err != nil {
			r.wpa("reassociate")
		}
	}()
	if _, err = r.wpa("select_network", id); err != nil {
		return err
	}
	echange := false // la borne a répondu et l'on en est au mot de passe
	for debut := time.Now(); ; {
		s := r.statut()
		if s["wpa_state"] == "COMPLETED" && s["id"] == id {
			break
		}
		echange = echange || s["wpa_state"] == "4WAY_HANDSHAKE"
		for _, c := range r.connus() {
			if c.id == id && strings.Contains(c.etat, "TEMP-DISABLED") {
				return errSecret
			}
		}
		if time.Since(debut) > 20*pasWifi {
			if echange {
				return errSecret
			}
			return errors.New("ce réseau ne répond pas")
		}
		if err := patienter(ctx, pasWifi/4); err != nil {
			return err
		}
	}
	if nouveau != nil {
		r.seul(id, ssid)
		if err := r.garder(*nouveau); err != nil {
			noter("wifi non gardé", err)
		}
	}
	if err := r.a.ap.adresse(); err != nil {
		noter("wifi", err)
		return errAdresse
	}
	r.allume = true
	r.nommer(ssid)
	return nil
}

// --- Réseaux gardés

func (r *Reseau) fichierAcces() string { return filepath.Join(r.a.b.prive, "reseaux.json") }

func (r *Reseau) lireAcces() (l []Acces) {
	b, err := os.ReadFile(r.fichierAcces())
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	if err != nil && !os.IsNotExist(err) {
		noter("réseaux", err)
	}
	return l
}

func (r *Reseau) ecrireAcces(l []Acces) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	f := r.fichierAcces()
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	os.Remove(f + ".nouveau")
	h, err := os.OpenFile(f+".nouveau", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = h.Write(b)
	if err = cmp.Or(err, h.Sync(), h.Close()); err != nil {
		return err
	}
	return os.Rename(f+".nouveau", f)
}

func (r *Reseau) garder(x Acces) error {
	l := slices.DeleteFunc(r.lireAcces(), func(y Acces) bool { return y.Ssid == x.Ssid })
	return r.ecrireAcces(append(l, x))
}

// oublier retire un réseau ajouté ici. Ceux du logiciel Kobo ne sont pas à nous.
func (r *Reseau) oublier(ssid string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := hex.EncodeToString([]byte(ssid))
	if err := r.ecrireAcces(slices.DeleteFunc(r.lireAcces(), func(y Acces) bool { return y.Ssid == h })); err != nil {
		return err
	}
	if r.puce {
		r.seul("", ssid)
		if r.connecte() == ssid {
			r.allume = false
			r.nommer("")
		}
	}
	return nil
}

func (r *Reseau) nommer(s string) {
	r.muCtx.Lock()
	r.nom = s
	r.muCtx.Unlock()
}

// connecte rend le nom du réseau en service, ou "".
func (r *Reseau) connecte() string {
	r.muCtx.Lock()
	defer r.muCtx.Unlock()
	return r.nom
}

// --- Écran : les réseaux à portée

type Wifi struct {
	l       []Antenne
	connus  map[string]bool
	siens   map[string]bool // ajoutés ici, donc oubliables
	etats   map[string]string
	saisies map[string]string // dernier mot de passe tapé, à corriger s'il est refusé
	cherche bool
	etat    string
	oubli   string
	n       int
}

const parPageWifi = 10

func (a *App) ouvrirWifi() {
	e := &Wifi{etats: map[string]string{}, saisies: map[string]string{}}
	a.ouvrir(e)
	e.chercher(a)
}

func (e *Wifi) montrer(a *App) {
	if a.haut() == Ecran(e) && !a.endormi {
		a.montrer(menus)
	}
}

// chercher : les réseaux s'ajoutent en bas au fil des réponses, sans déplacer ceux déjà lus.
func (e *Wifi) chercher(a *App) {
	if e.cherche {
		return
	}
	e.cherche, e.etat = true, ""
	a.montrer(menus)
	r, premier := a.reseau, true
	r.mener(90*time.Second, r.tenir, func(ctx context.Context) error {
		if _, err := r.wpa("scan"); err != nil && !strings.Contains(err.Error(), "BUSY") {
			return err
		}
		for i := range 4 {
			if err := patienter(ctx, []time.Duration{3, 1, 2, 3}[i]*pasWifi); err != nil {
				return err
			}
			l, connus, siens := r.antennes(), map[string]bool{}, map[string]bool{}
			for _, c := range r.connus() {
				connus[c.ssid] = true
			}
			for _, x := range r.lireAcces() {
				b, _ := hex.DecodeString(x.Ssid)
				siens[string(b)] = true
			}
			if len(l) > 0 {
				a.taches <- func() {
					e.recevoir(l, connus, siens, premier)
					premier = false
					e.montrer(a)
				}
			}
		}
		return nil
	}, func(err error) {
		e.cherche = false
		if len(e.l) == 0 {
			e.etat = "Aucun réseau à portée"
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			noter("wifi", err)
			e.etat = "Le Wi-Fi ne répond pas"
		}
		e.montrer(a)
	})
}

func (e *Wifi) recevoir(l []Antenne, connus, siens map[string]bool, tout bool) {
	e.connus, e.siens = connus, siens
	if tout {
		slices.SortStableFunc(l, func(a, b Antenne) int {
			switch {
			case connus[a.ssid] == connus[b.ssid]:
				return 0
			case connus[a.ssid]:
				return -1
			}
			return 1
		})
		e.l = l
		return
	}
	for _, x := range l {
		if !slices.ContainsFunc(e.l, func(y Antenne) bool { return y.ssid == x.ssid }) {
			e.l = append(e.l, x)
		}
	}
}

func (e *Wifi) dessiner(a *App) {
	a.page()
	a.flecheRetour()
	total := max(1, (len(e.l)+parPageWifi-1)/parPageWifi)
	e.n = borne(e.n, 0, total-1)
	if e.cherche {
		a.txt(a.atk(14), marge+largeur, yHaut+1, "Recherche", a.t.moyen, 2)
	} else {
		a.txt(a.atk(14), marge+largeur, yHaut+1, "Actualiser", a.t.encre, 2)
		a.zone(290, 0, 112, haut, func() { e.chercher(a) })
	}
	a.folioDe(marge+largeur-88, e.n, total, func() { e.balayer(a, 1) })
	if len(e.l) == 0 {
		a.txt(a.atk(15), 201, 250, e.etat, a.t.moyen, 1)
		return
	}
	ici := a.reseau.connecte()
	var ls []choix
	vus := e.l[e.n*parPageWifi : min(len(e.l), (e.n+1)*parPageWifi)]
	for _, x := range vus {
		v := e.etats[x.ssid]
		switch {
		case x.ssid == ici:
			v = "Connecté"
		case v != "":
		case x.genre == netAutre:
			v = "Non géré"
		case e.connus[x.ssid]:
			v = "Enregistré"
		case x.genre == netOuvert:
			v = "Ouvert"
		}
		place := float32(u(largeur-14)) - a.atk(15).largeur(v)
		ls = append(ls, choix{a.lit(16).tronquer(lisible(x.ssid), place), v, nil})
	}
	a.lignes(haut, 49, ls)
	for i, x := range vus {
		a.zones = append(a.zones, zone{r: rect(0, haut+49*float64(i), 402, 49), tap: func() { e.choisir(a, x) }, tenir: func() { e.oublier(a, x.ssid) }})
	}
}

var reIllisible = regexp.MustCompile(`[\x00-\x1f\x7f]+`)

func lisible(s string) string {
	return strings.TrimSpace(reIllisible.ReplaceAllString(strings.ToValidUTF8(s, "?"), " "))
}

func (e *Wifi) balayer(a *App, sens int) {
	n := borne(e.n+sens, 0, max(0, (len(e.l)-1)/parPageWifi))
	if n != e.n {
		e.n = n
		a.montrer(menus)
	}
}

func (e *Wifi) occupe() bool {
	for _, v := range e.etats {
		if v == enConnexion {
			return true
		}
	}
	return false
}

const (
	enConnexion = "Connexion"
	refuse      = "Mot de passe refusé"
)

func (e *Wifi) choisir(a *App, x Antenne) {
	switch {
	case e.occupe() || a.reseau.connecte() == x.ssid:
	case x.genre == netAutre:
		a.dire("La liseuse ne gère pas ce type de réseau")
	case e.connus[x.ssid] && e.etats[x.ssid] != refuse:
		e.joindre(a, x.ssid, nil)
	case x.genre == netOuvert:
		e.joindre(a, x.ssid, &Acces{Ssid: hex.EncodeToString([]byte(x.ssid))})
	default:
		a.ouvrir(&MotDePasse{e: e, ssid: x.ssid, t: e.saisies[x.ssid], k: Clavier{secret: true}})
	}
}

func (e *Wifi) joindre(a *App, ssid string, nouveau *Acces) {
	r := a.reseau
	e.etats[ssid] = enConnexion
	a.montrer(menus)
	r.mener(90*time.Second, r.tenir, func(ctx context.Context) error { return r.joindre(ctx, ssid, nouveau) }, func(err error) {
		switch {
		case err == nil:
			delete(e.etats, ssid)
			delete(e.saisies, ssid)
			if nouveau != nil {
				e.connus[ssid], e.siens[ssid] = true, true
			}
			if !a.b.etat.WifiSur {
				a.b.etat.WifiSur, a.sale = true, true
				a.enregistrer()
			}
			if a.coffre.mefiant {
				a.coffre.mefiant = false
			}
			if a.coffre.jeton() != "" { // ce qui attendait un réseau part, si l'onglet Notes est demandé
				a.synchroniser()
			}
		case errors.Is(err, context.Canceled):
			delete(e.etats, ssid)
		case errors.Is(err, errSecret):
			e.etats[ssid] = refuse
		case errors.Is(err, errAdresse):
			e.etats[ssid] = "Pas d’adresse"
		default:
			e.etats[ssid] = "Échec"
		}
		if err != nil {
			noter("wifi", err)
		}
		e.montrer(a)
	})
}

// oublier demande de tenir deux fois.
func (e *Wifi) oublier(a *App, ssid string) {
	switch {
	case e.occupe() || !e.siens[ssid]:
	case e.oubli != ssid:
		e.oubli = ssid
		a.dire("Tenir encore pour oublier ce réseau")
	default:
		e.oubli = ""
		delete(e.siens, ssid)
		delete(e.connus, ssid)
		delete(e.etats, ssid)
		a.montrer(menus)
		go func() { // le verrou peut être tenu par une connexion en cours
			if err := a.reseau.oublier(ssid); err != nil {
				noter("wifi", err)
			}
			a.taches <- func() { e.montrer(a) }
		}()
	}
}

// --- Écran : mot de passe

type MotDePasse struct {
	e    *Wifi
	ssid string
	t    string
	k    Clavier
}

func (e *MotDePasse) dessiner(a *App) {
	a.page()
	a.flecheRetour()
	a.txt(a.lit(20), marge, 82, a.lit(20).tronquer(lisible(e.ssid), float32(u(largeur))), a.t.encre, 0)
	p := a.atk(19)
	ls := []string{""} // un mot de passe se coupe n'importe où
	for _, c := range e.t {
		if k := len(ls) - 1; p.largeur(ls[k]+string(c)) <= float32(u(largeur-6)) {
			ls[k] += string(c)
		} else {
			ls = append(ls, string(c))
		}
	}
	y := 138.0
	if e.t == "" {
		a.txt(p, marge+6, y, "Mot de passe", a.t.clair, 0)
	}
	for i, l := range ls {
		w := a.txt(p, marge, y, l, a.t.encre, 0)
		if i == len(ls)-1 {
			a.trait(marge+w+2, y-11, 1.6, 22, a.t.encre)
		}
		y += 28
	}
	e.k.dessiner(a, func(s string) { e.t += s; a.montrer(menus) }, func() {
		if r := []rune(e.t); len(r) > 0 {
			e.t = string(r[:len(r)-1])
			a.montrer(menus)
		}
	}, func() { e.t = ""; a.montrer(menus) }, false, false, func() { e.valider(a) })
	a.txt(a.atk(15), marge+largeur, 519, "Connecter", a.t.encre, 2)
}

func (e *MotDePasse) valider(a *App) {
	cle := cleWifi(e.ssid, e.t)
	if cle == "" {
		a.dire("Il faut de 8 à 63 caractères")
		return
	}
	e.e.saisies[e.ssid] = e.t
	a.retour()
	e.e.joindre(a, e.ssid, &Acces{hex.EncodeToString([]byte(e.ssid)), cle})
}
