package main

import (
	"strconv"
	"strings"
	"time"
)

const (
	toucheMarche = 116
	toucheRabat  = 59
	toucheRabat2 = 35
	appuiLong    = 2 * time.Second
)

type evenement struct {
	typ, code uint16
	val       int32
}

// aTouche lit un masque « capabilities/key » du noyau : mots de 32 bits en hexadécimal, le plus fort en tête.
func aTouche(masque string, code int) bool {
	m := strings.Fields(masque)
	i := len(m) - 1 - code/32
	if i < 0 {
		return false
	}
	v, _ := strconv.ParseUint(m[i], 16, 32)
	return v>>(code%32)&1 == 1
}

// trierBoutons : appui court relâché, veille ou réveil ; appui de deux secondes, extinction.
func trierBoutons(emettre func(touche)) func(evenement) {
	var long *time.Timer
	return func(e evenement) {
		if e.typ != 1 {
			return
		}
		switch e.code {
		case toucheMarche:
			switch e.val {
			case 1:
				if long != nil {
					long.Stop()
				}
				long = time.AfterFunc(appuiLong, func() { emettre(extinction) })
			case 0: // un relâchement seul compte aussi : l'appui a pu se perdre dans le réveil
				if long == nil || long.Stop() {
					emettre(marche)
				}
				long = nil
			}
		case toucheRabat, toucheRabat2:
			switch e.val {
			case 1:
				emettre(rabatFerme)
			case 0:
				emettre(rabatOuvert)
			}
		}
	}
}
