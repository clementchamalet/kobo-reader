package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"html"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Dico lit le dictionnaire français déjà présent sur la liseuse.
type Dico struct {
	chemin string
	cache  map[string][]byte
}

var (
	reGuillemets = regexp.MustCompile(`"\s*([^"]*?)\s*"`)
	reBalise     = regexp.MustCompile(`<[^>]*>`)
	reMarque     = regexp.MustCompile(`<a name="([^"]*)"`)
	reVariante   = regexp.MustCompile(`<variant name="([^"]*)"`)
)

func (d *Dico) page(mot string) []byte {
	r := []rune(mot)
	p := string(r[:min(2, len(r))])
	if len(r) == 1 {
		p += "a"
	}
	for _, x := range p {
		if !unicode.IsLetter(x) {
			p = "11"
		}
	}
	if b, ok := d.cache[p]; ok {
		return b
	}
	z, err := zip.OpenReader(d.chemin)
	if err != nil {
		return nil
	}
	defer z.Close()
	var res []byte
	for _, f := range z.File {
		if f.Name != p+".html" {
			continue
		}
		if c, err := f.Open(); err == nil {
			if g, err := gzip.NewReader(c); err == nil {
				res, _ = io.ReadAll(io.LimitReader(g, 32<<20))
			}
			c.Close()
		}
	}
	if len(d.cache) > 3 || d.cache == nil {
		d.cache = map[string][]byte{}
	}
	d.cache[p] = res
	return res
}

func (d *Dico) exact(mot string) (r []string) {
	b := d.page(mot)
	for len(b) > 0 {
		i := bytes.Index(b, []byte("<w>"))
		if i < 0 {
			break
		}
		b = b[i+3:]
		w := b
		if k := bytes.Index(b, []byte("</w>")); k >= 0 {
			w = b[:k]
		}
		tete := w[:min(len(w), 2000)]
		ok := false
		if m := reMarque.FindSubmatch(tete); m != nil && strings.EqualFold(html.UnescapeString(string(m[1])), mot) {
			ok = true
		}
		for _, m := range reVariante.FindAllSubmatch(tete, -1) {
			ok = ok || strings.EqualFold(html.UnescapeString(string(m[1])), mot)
		}
		if ok {
			r = append(r, enClair(string(w))...)
		}
	}
	return r
}

func enClair(s string) (r []string) {
	n := 0
	for _, x := range []string{"<br/>", "<br />", "<li>", "</li>", "</p>", "</ol>"} {
		s = strings.ReplaceAll(s, x, map[bool]string{true: "\n\x01", false: "\n"}[x == "<li>"])
	}
	for _, l := range strings.Split(html.UnescapeString(reBalise.ReplaceAllString(s, "")), "\n") {
		num := strings.Contains(l, "\x01")
		l = strings.ReplaceAll(strings.ReplaceAll(l, "\x01", ""), "_", "\u00a0")
		l = strings.Join(strings.Fields(reGuillemets.ReplaceAllString(l, " «\u00a0$1\u00a0» ")), " ")
		if l == "" {
			continue
		}
		if num {
			n++
			l = string(rune('0'+n%10)) + ". " + l
		}
		r = append(r, l)
	}
	return r
}

// terminaisons : de la forme conjuguée ou accordée vers l'entrée du dictionnaire.
var terminaisons = [][2]string{{"s", ""}, {"x", ""}, {"e", ""}, {"es", ""}, {"aux", "al"}, {"ées", "er"}, {"ée", "er"}, {"és", "er"}, {"é", "er"},
	{"aient", "er"}, {"ait", "er"}, {"ais", "er"}, {"ant", "er"}, {"ent", "er"}, {"ons", "er"}, {"ez", "er"}, {"es", "er"}, {"e", "er"}, {"a", "er"}, {"èrent", "er"}, {"era", "er"}, {"erait", "er"}, {"eraient", "er"}, {"ât", "er"},
	{"eait", "er"}, {"eant", "er"}, {"ea", "er"}, {"çait", "cer"}, {"çant", "cer"}, {"ça", "cer"},
	{"it", "ir"}, {"is", "ir"}, {"i", "ir"}, {"ie", "ir"}, {"ies", "ir"}, {"issait", "ir"}, {"issaient", "ir"}, {"issant", "ir"}, {"issent", "ir"}, {"irent", "ir"}, {"ait", "ir"}, {"aient", "ir"}, {"ant", "ir"}, {"ent", "ir"}, {"u", "ir"}, {"ue", "ir"},
	{"ait", "re"}, {"aient", "re"}, {"ant", "re"}, {"ent", "re"}, {"it", "re"}, {"irent", "re"}, {"u", "re"}, {"ue", "re"}, {"us", "re"}, {"ues", "re"}, {"s", "re"},
	{"euse", "eur"}, {"euses", "eur"}, {"euse", "eux"}, {"euses", "eux"}, {"trice", "teur"}, {"trices", "teur"}, {"ive", "if"}, {"ives", "if"}, {"elle", "el"}, {"elles", "el"}, {"enne", "en"}, {"ennes", "en"}, {"ère", "er"}, {"ères", "er"}}

var irreguliers = map[string]string{"suis": "être", "es": "être", "est": "être", "sont": "être", "était": "être", "étaient": "être", "fut": "être", "furent": "être", "fût": "être", "été": "être", "serait": "être", "sera": "être",
	"ai": "avoir", "as": "avoir", "ont": "avoir", "avait": "avoir", "avaient": "avoir", "eut": "avoir", "eurent": "avoir", "eût": "avoir", "eu": "avoir", "aurait": "avoir",
	"va": "aller", "vont": "aller", "vais": "aller", "ira": "aller", "irait": "aller", "fait": "faire", "font": "faire", "fit": "faire", "firent": "faire", "faisait": "faire", "dit": "dire", "dirent": "dire", "disait": "dire",
	"peut": "pouvoir", "peuvent": "pouvoir", "put": "pouvoir", "pouvait": "pouvoir", "pourrait": "pouvoir", "veut": "vouloir", "voulut": "vouloir", "voulait": "vouloir", "doit": "devoir", "dut": "devoir", "devait": "devoir",
	"vit": "voir", "vu": "voir", "voyait": "voir", "sut": "savoir", "savait": "savoir", "sait": "savoir", "vint": "venir", "vient": "venir", "venait": "venir", "tint": "tenir", "tient": "tenir", "prit": "prendre", "pris": "prendre", "prenait": "prendre",
	"mit": "mettre", "mis": "mettre", "crut": "croire", "croyait": "croire", "yeux": "œil"}

func (d *Dico) chercher(mot string) []string {
	mot = strings.ToLower(strings.TrimSpace(mot))
	if mot == "" {
		return nil
	}
	if r := d.exact(mot); r != nil {
		return r
	}
	if v := irreguliers[mot]; v != "" {
		if r := d.exact(v); r != nil {
			return r
		}
	}
	for _, t := range terminaisons {
		if b, ok := strings.CutSuffix(mot, t[0]); ok && utf8.RuneCountInString(b) > 1 {
			if r := d.exact(b + t[1]); r != nil {
				return r
			}
		}
	}
	return nil
}
