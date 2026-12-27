// Liseuse : lecture d'EPUB et de mangas pour Kobo Clara BW.
//
//	liseuse                              sur la liseuse
//	liseuse catalogue <dossier>          crée ou complète le catalogue des livres à télécharger
//	liseuse preparer <disque> <dossier>  depuis un ordinateur : couvertures et fiches faites d'avance
//	liseuse lieux <disque> <dossier>     depuis un ordinateur : place et chapitre des passages repris du logiciel Kobo

//go:debug x509usefallbackroots=1
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
)

func main() {
	if len(os.Args) == 4 && os.Args[1] == "preparer" {
		preparer(ouvrirBiblio(os.Args[2], os.Args[3]))
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "lieux" {
		lieux(ouvrirBiblio(os.Args[2], os.Args[3]))
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "catalogue" {
		n, err := ouvrirCatalogue(os.Args[2]).actualiser(context.Background(), nouveauToileur())
		fmt.Println(n, "livres ajoutés au catalogue")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	const racine = "/mnt/onboard"
	b := ouvrirBiblio(racine, filepath.Join(racine, ".adds/liseuse"))
	b.prive = "/usr/local/liseuse"
	debug.SetGCPercent(200)
	debug.SetMemoryLimit(160 << 20)
	ap, err := ouvrirAppareil()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	a := nouvelleApp(ap, b)
	a.montrer(propre)
	a.examinerNouveaux()
	if existe(a.coffre.jetonIci) && a.coffre.jeton() != "" { // il vient d'être déposé : il quitte le disque visible dans tous les cas
		a.synchroniser()
	}
	a.boucle()
	a.reseau.couper()
	os.Exit(a.sortie)
}

// lieux complète les passages repris du logiciel Kobo : place exacte dans le livre et nom du chapitre.
func lieux(b *Biblio) {
	par := map[string][]*Passage{}
	for _, p := range b.passages {
		if f := b.fiches[p.Livre]; p.Ou == "" && f != nil && !f.manga() {
			par[p.Livre] = append(par[p.Livre], p)
		}
	}
	n, total := 0, 0
	for c, ps := range par {
		f := b.fiches[c]
		l, err := ouvrirLivre(b.ouvrable(f))
		if err != nil {
			noter(c, err)
			continue
		}
		e := &Lecture{f: f, l: l, chaps: map[int]*chap{}, toc: l.sommaireBrut, j: nouveauJeu(b.etat.Texte)}
		if len(e.toc) < 3 && len(l.epine) > 3 {
			if t := l.sommaireDeduit(); len(t) > len(e.toc) {
				e.toc = t
			}
		}
		for _, p := range ps {
			total++
			if p.Debut < 0 && !e.situer(p) {
				continue
			}
			if p.Ou = lieu(f.Titre, e.titreChapitre(p.Chap, p.Debut)); p.Ou != "" {
				n++
			}
		}
		l.fermer()
	}
	a := &App{b: b, salePass: total > 0}
	a.enregistrer()
	fmt.Println(n, "chapitres trouvés pour", total, "passages")
}

func preparer(b *Biblio) {
	l, _ := b.parcourir()
	for _, f := range l {
		b.examiner(f)
		b.fiches[f.Chemin] = f
	}
	a := &App{b: b, saleBib: true}
	a.enregistrer()
	fmt.Println(len(l), "fichiers examinés,", len(b.fiches), "en tout")
}
