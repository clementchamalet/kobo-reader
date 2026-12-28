package main

import (
	_ "embed"
	"strings"
	"unicode"
)

//go:embed data/hyphenation-fr.txt
var patternsFR string

// Liang hyphenation with the French TeX patterns.
type hyphenator struct {
	patterns map[string][]byte
	max      int
}

func newHyphenator(source string) *hyphenator {
	c := &hyphenator{patterns: map[string][]byte{}}
	for _, m := range strings.Fields(source) {
		var letters []rune
		points := []byte{0}
		for _, r := range m {
			if r >= '0' && r <= '9' {
				points[len(points)-1] = byte(r - '0')
			} else {
				letters = append(letters, r)
				points = append(points, 0)
			}
		}
		c.patterns[string(letters)] = points
		c.max = max(c.max, len(letters))
	}
	return c
}

var hyphenFR = newHyphenator(patternsFR)

// points returns the possible breaks, in number of letters from the start (at least 2 before, 3 after).
func (c *hyphenator) points(word string) []int {
	r := []rune(word)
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
			if p, ok := c.patterns[string(w[i:i+n])]; ok {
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
