package main

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"image"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

const (
	toRead = iota
	inProgress
	finished
	// The other tabs.
	byAuthor
	tabManga
	tabNotes
	noTab = -1
)

// Record: what is known of a file without opening it again.
type Record struct {
	Path     string `json:"-"`              // normalized form, used as identifier
	DiskName string `json:"reel,omitempty"` // exact name on disk, if it differs
	Size     int64  `json:"taille"`
	Date     int64  `json:"date"`
	Title    string `json:"titre"`
	Author   string `json:"auteur,omitempty"`
	Series   string `json:"serie,omitempty"`
	Volume   int    `json:"volume,omitempty"`
	name     string // family name
	key      string // normalized author, to group spellings
}

func (b *Library) openPath(f *Record) string {
	if f.DiskName != "" {
		return filepath.Join(b.root, f.DiskName)
	}
	return filepath.Join(b.root, f.Path)
}

func (f *Record) manga() bool { return f.Series != "" }

// Progress: where the reader is in a book.
type Progress struct {
	State    int     `json:"etat"`
	Chap     int     `json:"chap,omitempty"`
	Pos      int     `json:"pos,omitempty"`
	Pct      float64 `json:"pct,omitempty"`
	ReadTime int     `json:"temps,omitempty"` // seconds
	Seen     int64   `json:"vu,omitempty"`
	Start    int64   `json:"debut,omitempty"` // first day of reading
	Finished int64   `json:"fini,omitempty"`
	// Taken from the Kobo software: position to find at the first opening.
	File string `json:"fichier,omitempty"`
}

// Highlighted passage. Start < 0: to be found by its text when the book opens.
type Passage struct {
	Book  string `json:"livre"`
	Chap  int    `json:"chap"`
	Start int    `json:"debut"`
	End   int    `json:"fin"`
	Text  string `json:"texte"`
	Date  int64  `json:"date"`
	Where string `json:"ou,omitempty"` // chapter, written as in a book note
	// What the book note already contains; several texts if passages were merged since.
	Sent []string `json:"envoye,omitempty"`
}

type Light struct {
	Brightness int `json:"intensite"`
	Warmth     int `json:"chaleur"`
	Mode       int `json:"mode"` // 0 day, 1 night, 2 auto
}

type State struct {
	Text       Text                 `json:"texte"`
	Light      Light                `json:"lumiere"`
	SleepAfter int                  `json:"veille"`       // minutes
	Screen     int                  `json:"ecran_veille"` // 0 passage, 1 cover, 2 current page, 3 photo
	Cleanup    int                  `json:"nettoyage"`    // 0 at each chapter, 1 every 20 pages, 2 never
	Progress   map[string]*Progress `json:"suivis"`
	Speed      float64              `json:"vitesse,omitempty"` // characters read per second
	TimeLeft   bool                 `json:"reste,omitempty"`   // time left instead of the percentage
	// Obsidian notes: note of each book, and names of the books no longer on the e-reader.
	BookNotes map[string]*NoteLink `json:"fiches,omitempty"`
	Names     map[string][2]string `json:"noms,omitempty"`
	// Wi-Fi has already worked on this device: no need to be wary anymore.
	WifiProven bool `json:"wifi_sur,omitempty"`
	// Sections hidden until the settings ask for them.
	Mangas bool `json:"mangas,omitempty"`
	Notes  bool `json:"notes,omitempty"`
}

type Library struct {
	root, dir string
	private   string // off the disk visible over USB
	records   map[string]*Record
	state     State
	passages  []*Passage
	covers    map[string]*image.Gray
}

// sleep photos: those of the veilles folder, otherwise veille.jpg.
func (b *Library) photos() (r []string) {
	l, _ := os.ReadDir(filepath.Join(b.dir, "veilles"))
	for _, f := range l {
		switch strings.ToLower(filepath.Ext(f.Name())) {
		case ".jpg", ".jpeg", ".png":
			if !f.IsDir() && f.Name()[0] != '.' { // macOS leaves "._" duplicates
				r = append(r, filepath.Join(b.dir, "veilles", f.Name()))
			}
		}
	}
	if f := filepath.Join(b.dir, "veille.jpg"); len(r) == 0 && exists(f) {
		r = append(r, f)
	}
	return r
}

func exists(f string) bool { _, err := os.Stat(f); return err == nil }

func readJSON(f string, v any) error {
	b, err := os.ReadFile(f)
	if err != nil {
		if b, err = os.ReadFile(f + ".avant"); err != nil {
			return err
		}
	}
	if json.Unmarshal(b, v) == nil {
		return nil
	}
	if b, err = os.ReadFile(f + ".avant"); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeFile never leaves a half-written file, even if the battery dies.
func writeFile(f string, b []byte) error {
	t := f + ".nouveau"
	h, err := os.Create(t)
	if err != nil {
		return err
	}
	_, err = h.Write(b)
	if e := h.Sync(); err == nil {
		err = e
	}
	if e := h.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(t)
		return err
	}
	os.Rename(f, f+".avant")
	return os.Rename(t, f)
}

func openLibrary(root, dir string) *Library {
	b := &Library{root: root, dir: dir, private: filepath.Join(dir, "prive"), records: map[string]*Record{}, covers: map[string]*image.Gray{}}
	b.state = State{Text: defaultText, Light: Light{20, 40, 0}, SleepAfter: 15}
	os.MkdirAll(filepath.Join(dir, "couvertures"), 0o755)
	readJSON(filepath.Join(dir, "etat.json"), &b.state)
	readJSON(filepath.Join(dir, "passages.json"), &b.passages)
	readJSON(filepath.Join(dir, "biblio.json"), &b.records)
	if b.state.Progress == nil {
		b.state.Progress = map[string]*Progress{}
	}
	if b.state.BookNotes == nil {
		b.state.BookNotes = map[string]*NoteLink{}
	}
	if b.state.Names == nil {
		b.state.Names = map[string][2]string{}
	}
	t := &b.state.Text
	t.Font, t.Size = clamp(t.Font, 0, 1), clamp(t.Size, 11, 24)
	t.LineSpacing, t.Margins = clamp(t.LineSpacing, 1.2, 2), clamp(t.Margins, 2, 14)
	b.state.SleepAfter = clamp(b.state.SleepAfter, 5, 60)
	for c, f := range b.records {
		if f == nil {
			delete(b.records, c)
			continue
		}
		f.Path = c
		f.complete()
	}
	return b
}

func clamp[T int | float64](v, a, b T) T { return min(max(v, a), b) }

// walk compares the disk with what is known and returns the files to examine.
func (b *Library) walk() (addedAll []*Record, changed bool) {
	seen := map[string]bool{}
	failure := filepath.WalkDir(b.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == b.root {
				return err
			}
			return nil
		}
		n := d.Name()
		if strings.HasPrefix(n, ".") && p != b.root {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		x := strings.ToLower(filepath.Ext(n))
		if d.IsDir() || (x != ".epub" && x != ".cbz") {
			return nil
		}
		i, err := d.Info()
		if err != nil {
			return nil
		}
		diskName, _ := filepath.Rel(b.root, p)
		c := norm.NFC.String(diskName)
		if diskName == c {
			diskName = ""
		}
		seen[c] = true
		if f := b.records[c]; f == nil || f.Size != i.Size() {
			addedAll = append(addedAll, &Record{Path: c, DiskName: diskName, Size: i.Size(), Date: i.ModTime().Unix()})
		} else {
			f.DiskName = diskName
		}
		return nil
	})
	if failure != nil { // disk missing: touch nothing
		return nil, false
	}
	for c := range b.records {
		if !seen[c] {
			b.rememberName(c)
			delete(b.records, c)
			changed = true
		}
	}
	return addedAll, changed
}

var reVolume = regexp.MustCompile(`(?i)^(.*?)[\s_.,-]*(?:volume|vol|tome|t|v|#)?[\s_.-]*0*(\d{1,4})\D*$`)

// examine opens the file only once: title, author, covers in both sizes.
func (b *Library) examine(f *Record) {
	name := strings.TrimSuffix(path.Base(filepath.ToSlash(f.Path)), filepath.Ext(f.Path))
	file := b.openPath(f)
	var img image.Image
	if strings.EqualFold(filepath.Ext(f.Path), ".cbz") {
		f.Series, f.Title = name, name
		if m := reVolume.FindStringSubmatch(name); m != nil {
			f.Series = titleCase(m[1])
			if f.Series == "" { // "Vol. 51.cbz": the series is the name of the folder
				if f.Series = titleCase(path.Base(path.Dir(filepath.ToSlash(f.Path)))); f.Series == "." {
					f.Series = "Mangas"
				}
			}
			f.Volume, _ = strconv.Atoi(m[2])
			f.Title = "Volume " + strconv.Itoa(f.Volume)
		}
		if z, err := zip.OpenReader(file); err == nil {
			if ps := comicPages(&z.Reader); len(ps) > 0 {
				img, _ = readZip(ps[0])
			}
			z.Close()
		}
	} else if l, err := openBook(file); err == nil {
		f.Title, f.Author = cleanTitle(l.title), l.author
		if l.cover != "" {
			img, _ = l.readImage(l.cover)
		}
		l.close()
	} else {
		logln("unreadable book", f.Path, err)
	}
	if f.Title == "" {
		f.Title, _, _ = strings.Cut(name, " -- ")
	}
	f.Title, f.Author, f.Series = norm.NFC.String(f.Title), norm.NFC.String(f.Author), norm.NFC.String(f.Series)
	f.complete()
	for _, t := range sizes {
		c := b.coverFile(f.Path, t.suffix)
		if img == nil {
			os.Remove(c)
			continue
		}
		g := fillFrame(toGray(img), t.w, t.h)
		stretchContrast(g)
		dither(g)
		os.WriteFile(c, g.Pix, 0o644)
	}
}

func titleCase(s string) string {
	m := strings.Fields(strings.ReplaceAll(s, "_", " "))
	for i, x := range m {
		r := []rune(x)
		r[0] = unicode.ToUpper(r[0])
		m[i] = string(r)
	}
	return strings.Join(m, " ")
}

// cleanTitle removes the collection or edition mention that often lingers in metadata.
func cleanTitle(t string) string {
	t = strings.TrimSpace(strings.ReplaceAll(t, "'", "’"))
	for _, sep := range []string{" (", " -- "} {
		if i := strings.Index(t, sep); i > 3 {
			t = t[:i]
		}
	}
	return t
}

var sizes = []struct {
	suffix string
	w, h   int
}{{".p", u(38), u(57)}, {".g", u(118), u(184)}}

func (b *Library) coverFile(c, suffix string) string {
	h := fnv.New64a()
	h.Write([]byte(c))
	return filepath.Join(b.dir, "couvertures", fmt.Sprintf("%016x%s", h.Sum64(), suffix))
}

func (b *Library) cover(c string, big bool) *image.Gray {
	t := sizes[0]
	if big {
		t = sizes[1]
	}
	key := c + t.suffix
	g, ok := b.covers[key]
	if !ok {
		if p, err := os.ReadFile(b.coverFile(c, t.suffix)); err == nil && len(p) == t.w*t.h {
			g = &image.Gray{Pix: p, Stride: t.w, Rect: image.Rect(0, 0, t.w, t.h)}
		}
		if len(b.covers) > 200 {
			clear(b.covers)
		}
		b.covers[key] = g
	}
	return g
}

func (b *Library) progress(c string) *Progress {
	s := b.state.Progress[c]
	if s == nil {
		s = &Progress{}
		b.state.Progress[c] = s
	}
	return s
}

// --- Authors

func stripAccent(s string) string {
	t, _, err := transform.String(transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC), s)
	if err != nil {
		t = s
	}
	return strings.ToLower(strings.NewReplacer("œ", "oe", "Œ", "oe", "æ", "ae", "’", " ", "'", " ", "-", " ").Replace(t))
}

var transliterations = map[string]string{"tolstoy": "tolstoi", "tolstoj": "tolstoi", "dostoevsky": "dostoievski", "dostoyevsky": "dostoievski",
	"dostoevski": "dostoievski", "dostoïevsky": "dostoievski", "chekhov": "tchekhov", "turgenev": "tourgueniev", "pushkin": "pouchkine", "gorky": "gorki", "nietzche": "nietzsche"}

var reParentheses = regexp.MustCompile(`\s*[\(\[].*?[\)\]]`)
var reCoauthor = regexp.MustCompile(`\s+(?:et|and|&)\s+|\s*;\s*`)

func (f *Record) complete() {
	f.name, f.key = "", ""
	a := strings.TrimSpace(reParentheses.ReplaceAllString(f.Author, ""))
	a = reCoauthor.Split(a, 2)[0]
	if a == "" {
		return
	}
	if n, p, ok := strings.Cut(a, ","); ok {
		f.name = strings.TrimSpace(n)
		f.Author = strings.TrimSpace(strings.TrimSpace(p) + " " + f.name)
	} else {
		m := strings.Fields(a)
		i := len(m) - 1
		for i > 1 && unicode.IsLower([]rune(m[i-1])[0]) && len(m[i-1]) < 5 {
			i--
		}
		f.name, f.Author = strings.Join(m[i:], " "), a
	}
	c := stripAccent(f.name)
	if v := transliterations[c]; v != "" {
		c = v
	}
	f.key = c
}

type author struct {
	name string
	key  string
	list []*Record
	n    [3]int
}

func (b *Library) books(keep func(*Record, *Progress) bool) (r []*Record) {
	for c, f := range b.records {
		s := b.state.Progress[c]
		if s == nil {
			s = &Progress{}
		}
		if keep(f, s) {
			r = append(r, f)
		}
	}
	return r
}

// byState: in progress (last opened first), to read (last arrived first), read (last finished first).
func (b *Library) byState(state int) []*Record {
	r := b.books(func(f *Record, s *Progress) bool { return !f.manga() && s.State == state })
	date := func(f *Record) int64 {
		s := b.state.Progress[f.Path]
		switch {
		case s == nil || state == toRead:
			return f.Date
		case state == finished:
			return s.Finished
		}
		return s.Seen
	}
	sort.Slice(r, func(i, j int) bool {
		if a, z := date(r[i]), date(r[j]); a != z {
			return a > z
		}
		return r[i].Title < r[j].Title
	})
	return r
}

func (b *Library) authors() []*author {
	m := map[string]*author{}
	for _, f := range b.books(func(f *Record, _ *Progress) bool { return !f.manga() && f.key != "" }) {
		a := m[f.key]
		if a == nil {
			a = &author{key: f.key}
			m[f.key] = a
		}
		a.list = append(a.list, f)
		a.n[b.progress(f.Path).State]++
	}
	r := make([]*author, 0, len(m))
	for _, a := range m {
		voice := map[string]int{} // the most frequent form gives the displayed name
		for _, f := range a.list {
			voice[f.Author]++
		}
		for n, v := range voice {
			if a.name == "" || v > voice[a.name] || v == voice[a.name] && (len(n) > len(a.name) || len(n) == len(a.name) && n < a.name) {
				a.name = n
			}
		}
		order := [3]int{1, 0, 2} // in progress, to read, read
		sort.Slice(a.list, func(i, j int) bool {
			x, y := b.progress(a.list[i].Path), b.progress(a.list[j].Path)
			if x.State != y.State {
				return order[x.State] < order[y.State]
			}
			if x.State == inProgress && x.Seen != y.Seen {
				return x.Seen > y.Seen
			}
			return a.list[i].Title < a.list[j].Title
		})
		r = append(r, a)
	}
	sort.Slice(r, func(i, j int) bool {
		if len(r[i].list) != len(r[j].list) {
			return len(r[i].list) > len(r[j].list)
		}
		return r[i].key < r[j].key
	})
	return r
}

func (b *Library) series() map[string][]*Record {
	m := map[string][]*Record{}
	for _, f := range b.books(func(f *Record, _ *Progress) bool { return f.manga() }) {
		k := stripAccent(f.Series)
		m[k] = append(m[k], f)
	}
	for _, v := range m {
		sort.Slice(v, func(i, j int) bool {
			x, y := b.progress(v[i].Path), b.progress(v[j].Path)
			if (x.State == inProgress) != (y.State == inProgress) {
				return x.State == inProgress
			}
			if x.State == inProgress {
				return x.Seen > y.Seen
			}
			return v[i].Volume < v[j].Volume
		})
	}
	return m
}

func (b *Library) passagesOf(c string) (r []*Passage) {
	for _, p := range b.passages {
		if p.Book == c {
			r = append(r, p)
		}
	}
	sort.SliceStable(r, func(i, j int) bool {
		if r[i].Chap != r[j].Chap {
			return r[i].Chap < r[j].Chap
		}
		return r[i].Start < r[j].Start
	})
	return r
}

// rememberName keeps the title and author of a book that goes away, for its passages.
func (b *Library) rememberName(c string) {
	if f := b.records[c]; f != nil && len(b.passagesOf(c)) > 0 {
		b.state.Names[c] = [2]string{f.Title, f.Author}
	}
}

func (b *Library) remove(p *Passage) {
	for i, q := range b.passages {
		if q == p {
			b.passages = append(b.passages[:i:i], b.passages[i+1:]...)
			return
		}
	}
}

// --- Comics

func comicPages(z *zip.Reader) (r []*zip.File) {
	for _, f := range z.File {
		switch strings.ToLower(path.Ext(f.Name)) {
		case ".jpg", ".jpeg", ".png", ".webp", ".gif":
			if !strings.HasPrefix(path.Base(f.Name), ".") && !strings.HasPrefix(f.Name, "__MACOSX") {
				r = append(r, f)
			}
		}
	}
	sort.SliceStable(r, func(i, j int) bool { return naturalLess(r[i].Name) < naturalLess(r[j].Name) })
	return r
}

var reNumberValue = regexp.MustCompile(`\d+`)

// naturalLess: "page 2" before "page 10".
func naturalLess(s string) string {
	return reNumberValue.ReplaceAllStringFunc(strings.ToLower(s), func(n string) string {
		return strings.Repeat("0", max(0, 12-len(n))) + n
	})
}

func readZip(f *zip.File) (image.Image, error) {
	b, err := extract(f)
	if err != nil {
		return nil, err
	}
	return decodeImage(b)
}

// extract allocates the right size upfront.
func extract(f *zip.File) ([]byte, error) {
	if f.UncompressedSize64 > maxFile {
		return nil, errors.New("internal file too large")
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	b := make([]byte, f.UncompressedSize64)
	_, err = io.ReadFull(r, b)
	return b, err
}
