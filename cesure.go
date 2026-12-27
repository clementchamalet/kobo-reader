package main

import (
	_ "embed"
	"strings"
	"unicode"
)

//go:embed donnees/cesure-fr.txt
var motifsFR string

// Césure de Liang avec les motifs français de TeX.
type cesure struct {
	motifs map[string][]byte
	max    int
}

func nouvelleCesure(source string) *cesure {
	c := &cesure{motifs: map[string][]byte{}}
	for _, m := range strings.Fields(source) {
		var lettres []rune
		points := []byte{0}
		for _, r := range m {
			if r >= '0' && r <= '9' {
				points[len(points)-1] = byte(r - '0')
			} else {
				lettres = append(lettres, r)
				points = append(points, 0)
			}
		}
		c.motifs[string(lettres)] = points
		c.max = max(c.max, len(lettres))
	}
	return c
}

var cesureFR = nouvelleCesure(motifsFR)

// points renvoie les coupures possibles, en nombre de lettres depuis le début (2 avant, 3 après au minimum).
func (c *cesure) points(mot string) []int {
	r := []rune(mot)
	if len(r) < 6 {
		return nil
	}
	w := make([]rune, 0, len(r)+2)
	w = append(w, '.')
	for _, x := range r {
		if x == '’' {
			x = '\''
		}
		if !unicode.IsLetter(x) && x != '\'' {
			return nil
		}
		w = append(w, unicode.ToLower(x))
	}
	w = append(w, '.')
	v := make([]byte, len(w)+1)
	for i := range w {
		for n := 1; n <= c.max && i+n <= len(w); n++ {
			if p, ok := c.motifs[string(w[i:i+n])]; ok {
				for k, x := range p {
					v[i+k] = max(v[i+k], x)
				}
			}
		}
	}
	var res []int
	for i := 2; i <= len(r)-3; i++ {
		if v[i+1]%2 == 1 && r[i-1] != '\'' && r[i-1] != '’' {
			res = append(res, i)
		}
	}
	return res
}
