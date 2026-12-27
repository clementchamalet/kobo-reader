package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Reseau cherche et télécharge des livres. Le catalogue répond sans réseau ; le Wi-Fi n'est allumé que le temps d'un échange.
type Reseau struct {
	a         *App
	catalogue *Catalogue
	sources   []Source
	w         *Toileur
	maj       bool       // le catalogue est en cours de mise à jour
	muCtx     sync.Mutex // jamais tenu longtemps, contrairement à mu
	ctx       context.Context
	annuler   context.CancelFunc
	nom       string // réseau en service

	mu      sync.Mutex // Wi-Fi
	puce    bool       // allumée, peut-être sans réseau
	allume  bool       // connecté
	n       int        // échanges en cours
	minuter *time.Timer
}

func ouvrirReseau(a *App) *Reseau {
	r := &Reseau{a: a, catalogue: ouvrirCatalogue(a.b.dossier), sources: ouvrirSources(a.b.dossier), w: nouveauToileur()}
	r.ctx, r.annuler = context.WithCancel(context.Background())
	return r
}

var errWifi = errors.New("Wi-Fi")

// lancer exécute f en arrière-plan, Wi-Fi allumé, puis fini dans le fil de l'interface. Le canal rendu se ferme entre les deux.
func (r *Reseau) lancer(delai time.Duration, f func(context.Context) error, fini func(error)) chan struct{} {
	return r.mener(delai, r.allumer, f, fini)
}

// mener fait de même après avoir préparé le Wi-Fi à sa façon.
func (r *Reseau) mener(delai time.Duration, preparer, f func(context.Context) error, fini func(error)) chan struct{} {
	r.muCtx.Lock()
	ctx, annuler := context.WithTimeout(r.ctx, delai)
	r.muCtx.Unlock()
	fait := make(chan struct{})
	go func() {
		defer annuler()
		err := preparer(ctx)
		if err == nil {
			err = f(ctx)
			r.relacher()
		}
		close(fait)
		r.a.taches <- func() { fini(err) }
	}()
	return fait
}

func (r *Reseau) allumer(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := r.preparer(); err != nil {
		return err
	}
	if !r.allume {
		if err := r.connecter(ctx); err != nil {
			if r.n == 0 {
				r.eteindre()
			}
			return err
		}
		r.allume = true
	}
	r.n++
	return nil
}

// tenir allume la puce sans demander de connexion, pour le menu Wi-Fi.
func (r *Reseau) tenir(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := r.preparer(); err != nil {
		return err
	}
	r.n++
	return nil
}

// relacher : quarante secondes sans rien d'autre, et le Wi-Fi s'éteint.
func (r *Reseau) relacher() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n--
	if r.minuter != nil {
		r.minuter.Stop()
	}
	r.minuter = time.AfterFunc(40*time.Second, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.n == 0 {
			r.eteindre()
		}
	})
}

func (r *Reseau) eteindre() {
	if r.puce {
		r.puce, r.allume = false, false
		r.nommer("")
		r.w.c.CloseIdleConnections()
		if err := r.a.ap.wifi(false); err != nil {
			noter("wifi", err)
		}
	}
}

// couper interrompt tout avant la mise en veille.
func (r *Reseau) couper() {
	r.muCtx.Lock()
	annuler := r.annuler
	r.ctx, r.annuler = context.WithCancel(context.Background())
	r.muCtx.Unlock()
	annuler() // un allumage en cours tient encore le verrou : il s'arrête d'abord
	r.mu.Lock()
	r.eteindre()
	r.mu.Unlock()
}

func (r *Reseau) redessiner(e *Recherche) {
	if r.a.haut() == Ecran(e) && !r.a.endormi {
		r.a.montrer(menus)
	}
}

func raison(err error) string {
	if errors.Is(err, errInconnu) {
		return "Aucun Wi-Fi connu à portée"
	}
	if errors.Is(err, errWifi) {
		return "Wi-Fi indisponible"
	}
	return "Pas de réponse, réessaie plus tard"
}

// chercher montre tout de suite le catalogue, puis ajoute chaque source dès qu'elle a répondu.
func (r *Reseau) chercher(e *Recherche) {
	a, q := r.a, strings.TrimSpace(e.q)
	if len(q) < 2 || e.cherche {
		return
	}
	e.changer(e.q)
	gen := e.gen
	var place int
	e.enLigne, place = r.catalogue.chercher(q)
	e.cherche, e.etat = true, "Recherche en cours"
	a.montrer(menus)
	errs := make([]error, len(r.sources))
	r.lancer(45*time.Second, func(ctx context.Context) error {
		ctx, annuler := context.WithTimeout(ctx, 12*time.Second)
		defer annuler()
		var w sync.WaitGroup
		for i, s := range r.sources {
			w.Go(func() {
				t, err := s.chercher(ctx, r.w, q)
				if err != nil {
					noter("recherche", err)
				}
				errs[i] = err
				a.taches <- func() { // dès la réponse, sans attendre les autres
					if e.gen != gen {
						return
					}
					e.enLigne = fusionner(e.enLigne, place, t)
					r.redessiner(e)
				}
			})
		}
		w.Wait()
		return errors.Join(errs...)
	}, func(err error) {
		if e.gen != gen {
			return
		}
		e.cherche, e.etat = false, ""
		if len(e.enLigne) == 0 {
			e.etat = "Aucun livre trouvé"
			if err != nil {
				e.etat = raison(err)
			}
		}
		r.redessiner(e)
	})
}

// fusionner glisse les réponses en direct après les livres sûrs du catalogue : les lignes déjà lues ne bougent pas.
func fusionner(l []*Trouvaille, place int, directs []*Trouvaille) []*Trouvaille {
	par := map[string]*Trouvaille{}
	for _, t := range l[:place] {
		if k := titreCle(mots(t.Titre)); par[k] == nil {
			par[k] = t
		}
	}
	var ajout []*Trouvaille
	for _, t := range directs {
		k := titreCle(mots(t.Titre))
		if d := par[k]; d != nil && (t.Auteur == "" || t.Auteur == d.Auteur) {
			// Même œuvre : adresse de secours, ou première si l'autre est lente.
			if t.sur && d.Source == publieurs['e'].nom {
				d.adresses, d.Source = append(t.adresses, d.adresses...), t.Source
			} else {
				d.adresses = append(d.adresses, t.adresses...)
			}
			continue
		}
		par[k] = t
		ajout = append(ajout, t)
	}
	l = slices.Insert(l, place, ajout...)
	// Entre eux, les livres des sources passent le français devant.
	slices.SortStableFunc(l[place:], func(a, b *Trouvaille) int {
		return cmp.Compare(booleen(b.francais), booleen(a.francais))
	})
	return l
}

func booleen(b bool) int {
	if b {
		return 1
	}
	return 0
}

const recu = "Lire"

// demander télécharge un livre, ou l'ouvre s'il est déjà là.
func (r *Reseau) demander(e *Recherche, t *Trouvaille) {
	a := r.a
	nom := t.fichier()
	if f := a.b.fiches[nom]; f != nil {
		a.lire(f)
		return
	}
	if t.etat != "" && t.etat != "Échec" {
		return
	}
	t.etat = "En cours"
	a.montrer(menus)
	r.lancer(9*time.Minute, func(ctx context.Context) error {
		tmp, err := os.CreateTemp(a.b.dossier, "reception-*.tmp")
		if err != nil {
			return err
		}
		tmp.Close()
		return r.w.telecharger(ctx, t, tmp.Name(), filepath.Join(a.b.racine, nom))
	}, func(err error) {
		t.etat = recu
		if err != nil {
			noter("téléchargement", t.Titre, err)
			t.etat = "Échec"
			a.dire("Échec : " + t.Titre)
		} else {
			a.examinerNouveaux()
			a.dire("Reçu : " + t.Titre)
		}
		r.redessiner(e)
	})
}

func (r *Reseau) actualiser() {
	if r.maj {
		return
	}
	a := r.a
	r.maj = true
	a.montrer(menus)
	n := 0
	// Une copie : la recherche garde l'ancien fichier pendant ce temps.
	c := &Catalogue{fichier: r.catalogue.fichier}
	r.lancer(10*time.Minute, func(ctx context.Context) (err error) { n, err = c.actualiser(ctx, r.w); return err }, func(err error) {
		r.maj = false
		r.catalogue = &Catalogue{fichier: c.fichier}
		if err != nil {
			noter("catalogue", err)
		}
		if _, lit := a.haut().(*Lecture); a.endormi || lit {
			return
		}
		switch {
		case err != nil:
			a.dire(raison(err))
		case n == 0:
			a.dire("Rien de nouveau")
		default:
			a.dire(fmt.Sprintf("%d nouveautés", n))
		}
	})
}
