package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Catalog: the books of the sources that publish their list, in a text file read without copying (mmap). One line per work,
// French first, then in alphabetical order:
//
//	le pere goriot| honore de balzac<TAB>f e123 g456<TAB>Le Père Goriot<TAB>Honoré de Balzac
//
// The first fields, without accents, are for searching: finding a book means scanning the file once.
type Catalog struct {
	file    string
	b       []byte
	english int // where the English books start
}

// publishers: letter used in the catalog, displayed name, addresses of a book.
var publishers = map[byte]struct {
	name      string
	addresses []string
}{
	'e': {"Ebooks gratuits", []string{rootELG + "newsendbook.php?id=%s&format=epub"}},
	'g': {"Gutenberg", []string{rootGutenberg + "cache/epub/%[1]s/pg%[1]s-images-3.epub", rootGutenberg + "ebooks/%s.epub3.images"}},
}

// Ebooks gratuits takes five to fifty seconds to answer: never first if there is anything better.
var waitNames = map[byte]int{'g': 0, 'e': 1}

const (
	rootELG       = "https://www.ebooksgratuits.com/"
	rootGutenberg = "https://www.gutenberg.org/"
)

func openCatalog(dir string) *Catalog {
	return &Catalog{file: filepath.Join(dir, "catalogue.tsv")}
}

func (c *Catalog) load() []byte {
	if c.b == nil {
		if f, err := os.Open(c.file); err == nil {
			defer f.Close()
			if i, err := f.Stat(); err == nil && i.Size() > 0 {
				c.b, err = syscall.Mmap(int(f.Fd()), 0, int(i.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
				if err != nil {
					logln("catalog", err)
				}
				c.english = languageBoundary(c.b)
			}
		}
	}
	return c.b
}

// languageBoundary: position of the first line that is not in French, by bisection.
func languageBoundary(b []byte) int {
	bottom, top := 0, len(b) // bottom: start of a French line, or zero
	for bottom < top {
		m := bytes.LastIndexByte(b[bottom:(bottom+top)/2], '\n') + 1 + bottom
		end := len(b)
		if n := bytes.IndexByte(b[m:], '\n'); n >= 0 {
			end = m + n + 1
		}
		if bytes.Contains(b[m:end], []byte("\tf ")) {
			bottom = end
		} else {
			top = m
		}
	}
	return bottom
}

// warm brings the file into memory while the query is being typed.
func (c *Catalog) warm() {
	if b := c.load(); b != nil {
		go bytes.IndexByte(b[:c.english], 0)
	}
}

func (c *Catalog) date() string {
	i, err := os.Stat(c.file)
	if err != nil {
		return "Absent"
	}
	return shortDate(i.ModTime())
}

func shortDate(t time.Time) string {
	return fmt.Sprint(t.Day(), " ", [...]string{"janv.", "févr.", "mars", "avr.", "mai", "juin", "juil.", "août", "sept.", "oct.", "nov.", "déc."}[t.Month()-1], " ", t.Year())
}

// words: lowercase without accents, letters and digits only.
func words(s string) []string {
	return strings.FieldsFunc(stripAccent(s), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
}

const stopWords = " le la les l un une des de du d et a the of and "

func usable(m []string) []string {
	r := make([]string, 0, len(m))
	for _, x := range m {
		if !strings.Contains(stopWords, " "+x+" ") {
			r = append(r, x)
		}
	}
	if len(r) == 0 {
		return m
	}
	return r
}

// titleKey is the same for two editions of a work: articles and punctuation are ignored.
func titleKey(m []string) string { return strings.Join(usable(m), " ") }

// wordMatch: 0 absent, 1 start of a word, 2 whole word.
func wordMatch(s []byte, word string) (r int) {
	for i := 0; ; {
		k := bytes.Index(s[i:], []byte(word))
		if k < 0 {
			return r
		}
		i += k
		end := i + len(word)
		if s[i-1] == ' ' {
			if end == len(s) || s[end] == ' ' || s[end] == '|' {
				return 2
			}
			r = 1
		}
		i = end
		if i >= len(s) {
			return r
		}
	}
}

const maxResults = 40

// search returns the books found, best matches first, and the rank where results from live sources should be inserted.
// English books, nine tenths of the file, are only read if nothing fits in French.
func (c *Catalog) search(q string) (r []*Result, room int) {
	wanted := usable(words(q))
	b := c.load()
	if len(wanted) == 0 || b == nil {
		return nil, 0
	}
	needle := []byte(slices.MaxFunc(wanted, func(a, b string) int { return cmp.Compare(len(a), len(b)) }))
	if len(needle) < 2 {
		return nil, 0
	}
	r, room = crawlCatalog(b[:c.english], needle, wanted)
	if room == 0 {
		as, _ := crawlCatalog(b[c.english:], needle, wanted)
		r = append(r, as...)
	}
	return r, room
}

func crawlCatalog(b, needle []byte, wanted []string) (r []*Result, sure int) {
	var buckets [4][][]byte // by match rank: the file is already sorted, so there is nothing to sort
	for i := 0; i < len(b); {
		k := bytes.Index(b[i:], needle)
		if k < 0 {
			break
		}
		k += i
		d := bytes.LastIndexByte(b[i:k], '\n') + 1 + i
		z := len(b)
		if n := bytes.IndexByte(b[k:], '\n'); n >= 0 {
			z = k + n
		}
		i = min(z+1, len(b))
		t := bytes.IndexByte(b[d:z], '\t')
		if k-d >= t {
			continue // found in the displayed part
		}
		if p, ok := matchRank(b[d:d+t], wanted); ok && len(buckets[p]) < maxResults {
			buckets[p] = append(buckets[p], b[d:z])
		}
	}
	for p, s := range buckets {
		for _, l := range s {
			if t := parseLine(l); t != nil && len(r) < maxResults {
				r = append(r, t)
			}
		}
		if p == 2 {
			sure = len(r)
		}
	}
	return r, sure
}

// matchRank: 0 exact title, 1 start of the title or the author, 2 the same words elsewhere, 3 word prefixes.
func matchRank(l []byte, wanted []string) (int, bool) {
	bar := bytes.IndexByte(l, '|')
	if bar < 0 {
		return 0, false
	}
	title, author := l[:bar], l[bar+1:]
	wholeWords, inAuthor := true, true
	for _, m := range wanted {
		p, q := wordMatch(title, m), wordMatch(author, m)
		if p == 0 && q == 0 {
			return 0, false
		}
		wholeWords = wholeWords && max(p, q) == 2
		inAuthor = inAuthor && q == 2
	}
	if !wholeWords {
		return 3, true
	}
	n, outside, first := 0, 0, false
	for m := range bytes.FieldsSeq(title) {
		if strings.Contains(stopWords, " "+string(m)+" ") {
			continue
		}
		knownNet := slices.Contains(wanted, string(m))
		if n == 0 {
			first = knownNet
		}
		if !knownNet {
			outside++
		}
		n++
	}
	switch {
	case n > 0 && outside == 0:
		return 0, true
	case first || inAuthor:
		return 1, true
	}
	return 2, true
}

func parseLine(l []byte) *Result {
	c := strings.Split(string(l), "\t")
	if len(c) != 4 {
		return nil
	}
	refs := strings.Fields(c[1])
	slices.SortStableFunc(refs[1:], func(a, b string) int { return cmp.Compare(waitNames[a[0]], waitNames[b[0]]) })
	t := &Result{Title: c[2], Author: c[3], french: refs[0] == "f"}
	for _, r := range refs[1:min(len(refs), 4)] { // three editions are enough as fallbacks
		p := publishers[r[0]]
		if t.Source == "" {
			t.Source = p.name
		}
		for _, a := range p.addresses {
			t.addresses = append(t.addresses, fmt.Sprintf(a, r[1:]))
		}
	}
	return t
}

// --- Update

type listing struct{ ref, title, author, lang string }

// English names used by Gutenberg: the French form is added to the index.
var shapes = map[string]string{"tolstoy": "tolstoi", "dostoyevsky": "dostoievski dostoievsky", "turgenev": "tourgueniev", "chekhov": "tchekhov",
	"pushkin": "pouchkine", "gorky": "gorki", "homer": "homere", "plato": "platon", "aristotle": "aristote", "virgil": "virgile", "ovid": "ovide",
	"sophocles": "sophocle", "euripides": "euripide", "aeschylus": "eschyle", "herodotus": "herodote", "plutarch": "plutarque", "cicero": "ciceron",
	"seneca": "seneque", "epictetus": "epictete", "livy": "tite live", "lucretius": "lucrece", "augustine": "augustin", "machiavelli": "machiavel",
	"petrarca": "petrarque", "boccaccio": "boccace", "aristophanes": "aristophane", "thucydides": "thucydide"}

func shape(m string) string {
	if f := shapes[m]; f != "" {
		return strings.Fields(f)[0]
	}
	return m
}

var reBrackets = regexp.MustCompile(`\([^)]*\)|\[[^\]]*\]`)

// readableAuthor: "Tolstoy, Leo, graf, 1828-1910" gives "Leo Tolstoy".
func readableAuthor(s string) string {
	var p []string
	for x := range strings.SplitSeq(reBrackets.ReplaceAllString(s, ""), ",") {
		if x = squeezeSpaces(x); x != "" && !strings.ContainsAny(x, "0123456789") {
			p = append(p, x)
		}
	}
	if len(p) > 1 {
		return p[1] + " " + p[0]
	}
	return strings.Join(p, "")
}

type work struct{ normalized, refs, title, author, sortKey, key string }

func (l *work) complete() {
	title, _, _ := strings.Cut(l.normalized, "|")
	u := usable(strings.Fields(title))
	name := ""
	for _, m := range words(l.author) {
		name = shape(m)
	}
	l.key = l.refs[:1] + strings.Join(u, " ") + "|" + name
	tome := false
	for i, m := range u { // "tome ix" sorts between viii and x
		if tome {
			if n := parseNumber(m); n > 0 {
				u[i] = fmt.Sprintf("%03d", n)
			}
		}
		tome = m == "tome" || m == "volume" || m == "livre" || m == "partie" || m == "vol"
	}
	l.sortKey = strings.Join(u, " ")
}

// add completes the catalog with what it does not know yet and returns the number of new books.
func (c *Catalog) add(newItems []listing) (int, error) {
	var ls []*work
	by := map[string]*work{}
	for l := range strings.Lines(string(c.load())) {
		if x := strings.Split(strings.TrimSuffix(l, "\n"), "\t"); len(x) == 4 {
			n := &work{normalized: x[0], refs: x[1], title: x[2], author: x[3]}
			n.complete()
			ls, by[n.key] = append(ls, n), n
		}
	}
	n := 0
	for _, x := range newItems {
		m := words(x.title)
		if len(m) == 0 {
			continue // title without a single Latin letter: impossible to find with the keyboard
		}
		n++
		o := &work{refs: x.lang[:1] + " " + x.ref, title: squeezeSpaces(x.title), author: readableAuthor(x.author)}
		o.normalized = " " + strings.Join(m, " ") + "|"
		for _, a := range words(o.author) {
			o.normalized += " " + a
			if f := shapes[a]; f != "" {
				o.normalized += " " + f
			}
		}
		o.complete()
		if d := by[o.key]; d != nil {
			d.refs += " " + x.ref
			continue
		}
		ls, by[o.key] = append(ls, o), o
	}
	slices.SortStableFunc(ls, func(a, b *work) int {
		return cmp.Or(-cmp.Compare(a.refs[0], b.refs[0]), cmp.Compare(a.sortKey, b.sortKey), cmp.Compare(a.author, b.author))
	})
	var b bytes.Buffer
	for _, l := range ls {
		b.WriteString(l.normalized + "\t" + l.refs + "\t" + l.title + "\t" + l.author + "\n")
	}
	tmp := c.file + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	_, err = f.Write(b.Bytes())
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(tmp, c.file)
	}
	return n, err
}

// known: identifiers already present, "g456".
func (c *Catalog) known() map[string]bool {
	r := map[string]bool{}
	for l := range bytes.Lines(c.load()) {
		if x := bytes.SplitN(l, []byte("\t"), 3); len(x) == 3 {
			for i, f := range strings.Fields(string(x[1])) {
				if i > 0 {
					r[f] = true
				}
			}
		}
	}
	return r
}

// refresh fetches what is new in both catalogs. A failing source does not block the other one.
func (c *Catalog) refresh(ctx context.Context, w *WebClient) (int, error) {
	known := c.known()
	e, err1 := newFromELG(ctx, w, known)
	g, err2 := newFromGutenberg(ctx, w, known)
	err := errors.Join(err1, err2)
	if err1 != nil && err2 != nil {
		return 0, err
	}
	n, err3 := c.add(append(e, g...))
	return n, errors.Join(err, err3)
}

var reLifespan = regexp.MustCompile(`(\d{3,4})\??-(\d{4})?`)

// isFree: Gutenberg follows US law; France also requires 70 full years since the death of every author.
func isFree(authors string, year int) bool {
	for _, m := range reLifespan.FindAllStringSubmatch(authors, -1) {
		ne, _ := strconv.Atoi(m[1])
		deadline, _ := strconv.Atoi(m[2])
		if deadline > 0 && deadline+70 >= year || deadline == 0 && ne >= 1850 {
			return false
		}
	}
	return true
}

func newFromGutenberg(ctx context.Context, w *WebClient, known map[string]bool) (r []listing, err error) {
	err = w.read(ctx, rootGutenberg+"cache/epub/feeds/pg_catalog.csv.gz", func(c io.Reader) error {
		z, err := gzip.NewReader(c)
		if err != nil {
			return err
		}
		x := csv.NewReader(z)
		x.ReuseRecord = true
		head, err := x.Read()
		if err != nil {
			return err
		}
		column := map[string]int{}
		for i, n := range head {
			column[strings.TrimPrefix(n, "\ufeff")] = i
		}
		for _, n := range []string{"Text#", "Type", "Title", "Language", "Authors"} {
			if _, ok := column[n]; !ok {
				return errors.New("Gutenberg catalog: missing column " + n)
			}
		}
		year := time.Now().Year()
		for {
			l, err := x.Read()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			lang := ""
			for _, y := range strings.Split(l[column["Language"]], "; ") {
				if y == "fr" || y == "en" && lang == "" {
					lang = y
				}
			}
			ref, authors := "g"+l[column["Text#"]], l[column["Authors"]]
			if lang == "" || known[ref] || l[column["Type"]] != "Text" || !isFree(authors, year) {
				continue
			}
			first, _, _ := strings.Cut(authors, ";")
			r = append(r, listing{ref, strings.Join(strings.FieldsFunc(l[column["Title"]], func(r rune) bool { return r == '\n' || r == '\r' }), " : "), first, lang})
		}
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

var reID = regexp.MustCompile(`[?&]id=(\d+)`)

// newFromELG reads the site feed, newest first, and stops at the first page already known.
func newFromELG(ctx context.Context, w *WebClient, known map[string]bool) (r []listing, err error) {
	u, views := rootELG+"opds/feed.php", map[string]bool{}
	for u != "" && !views[u] && len(views) < 100 {
		if len(views) > 0 { // ten seconds between two pages, as its robots.txt asks
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(10 * time.Second):
			}
		}
		views[u] = true
		f, err := w.opds(ctx, u)
		if err != nil {
			return nil, err // nothing rather than a gap: the next run would stop before it
		}
		newcomers := 0
		for _, x := range f.books {
			if m := reID.FindStringSubmatch(x.addresses[0]); m != nil && !known["e"+m[1]] {
				known["e"+m[1]] = true
				r = append(r, listing{"e" + m[1], x.Title, x.Author, "fr"})
				newcomers++
			}
		}
		if newcomers == 0 {
			break
		}
		u = f.next
	}
	return r, nil
}
