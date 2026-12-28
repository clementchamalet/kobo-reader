package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Vault: an Obsidian folder synchronized through a GitHub repository, kept as text on the e-reader. Nothing happens here until the
// Notes tab is enabled in the settings.
type Vault struct {
	file      string // local copy
	setting   string // "owner/repo", then the branch if it is not main
	tokenDrop string // where the computer drops the token, visible over USB
	tokenSafe string // its final place, off the visible disk
	api       string
	loaded    bool
	d         vaultData
	edits     []Edit            // made here, not sent yet
	records   string            // folder of the book notes, empty if there is none
	views     map[string]*Note  // the notes as displayed, edits included
	names     map[string]string // lowercase note name -> path
	links     map[string][]string
	returns   map[string][]string // notes that link to this one
	done      chan struct{}       // synchronization in progress
	nextTry   time.Time           // no automatic attempt before this
	state     string
	marker    string // present during the first Wi-Fi attempt
	wary      bool   // that attempt ended badly: wait until it is asked for again
}

type vaultData struct {
	Head  string           `json:"tete"`   // last known commit
	Since int64            `json:"depuis"` // first synchronization: book notes written by hand before it are left alone
	Seen  int64            `json:"vu"`
	Notes map[string]*Note `json:"notes"`
}

type Note struct {
	Sha  string `json:"sha"`
	Text string `json:"texte"`
}

func openVault(dir, private string) *Vault {
	c := &Vault{file: filepath.Join(dir, "coffre.json"), setting: filepath.Join(dir, "notes.txt"), tokenDrop: filepath.Join(dir, "jeton"),
		tokenSafe: filepath.Join(private, "jeton"), api: "https://api.github.com", marker: filepath.Join(dir, "wifi.essai")}
	if exists(c.marker) {
		logln("the e-reader stopped during its first Wi-Fi use: automatic sending disabled")
		c.wary, c.state = true, "Wi-Fi interrompu"
	}
	if err := readJSON(c.editsFile(), &c.edits); err != nil && !os.IsNotExist(err) {
		logln("edits", err)
	}
	return c
}

var reRepo = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)

// repo reads the address of the vault, chosen by the reader.
func (c *Vault) repo() (name, branch string) {
	b, _ := os.ReadFile(c.setting)
	l := strings.Fields(strings.TrimPrefix(string(b), "\ufeff"))
	if len(l) == 0 || !reRepo.MatchString(l[0]) {
		return "", ""
	}
	if len(l) > 1 {
		return l[0], l[1]
	}
	return l[0], "main"
}

// due: an automatic exchange is allowed.
func (c *Vault) due() bool { return !c.wary && !time.Now().Before(c.nextTry) }

func (c *Vault) load() {
	if c.loaded {
		return
	}
	c.loaded = true
	if err := readJSON(c.file, &c.d); err != nil && !os.IsNotExist(err) {
		logln("vault", err)
	}
	c.index()
}

func (c *Vault) attemptsFile() string { return filepath.Join(filepath.Dir(c.file), "envoi.json") }

func (c *Vault) editsFile() string {
	return filepath.Join(filepath.Dir(c.file), "editions.json")
}

func (c *Vault) index() {
	c.views = replay(c.d.Notes, c.edits)
	c.records = bookNotesDir(c.views)
	c.names, c.links, c.returns = make(map[string]string, len(c.views)), nil, nil
	for p := range c.views {
		c.names[noteKey(p)] = p
	}
}

func noteKey(p string) string {
	return strings.ToLower(norm.NFC.String(strings.TrimSuffix(path.Base(p), ".md")))
}

func noteName(p string) string { return norm.NFC.String(strings.TrimSuffix(path.Base(p), ".md")) }

var reRank = regexp.MustCompile(`^\d{1,2}\s*[-.)]\s+`)

// folderName removes the number and emoji used for sorting: "3- 🧠 Idées" becomes "Idées".
func folderName(p string) string {
	n := norm.NFC.String(path.Base(p))
	if r := strings.TrimLeftFunc(reRank.ReplaceAllString(n, ""), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }); r != "" {
		return r
	}
	return n
}

// visible: a note, outside hidden folders such as .obsidian and .trash.
func visible(p string) bool {
	return strings.HasSuffix(p, ".md") && p[0] != '.' && !strings.Contains(p, "/.")
}

// contents of a folder, or of the whole vault for "": subfolders then notes, as in Obsidian.
func (c *Vault) contents(d string) (folders, notes []string) {
	m := map[string]bool{}
	if d != "" {
		d += "/"
	}
	for p := range c.views {
		r, ok := strings.CutPrefix(p, d)
		if !ok {
			continue
		}
		if s, _, ok := strings.Cut(r, "/"); ok {
			m[d+s] = true
		} else {
			notes = append(notes, p)
		}
	}
	folders = slices.Collect(maps.Keys(m))
	sortBy := func(l []string, name func(string) string) {
		sort.Slice(l, func(i, j int) bool {
			return naturalLess(stripAccent(name(l[i]))) < naturalLess(stripAccent(name(l[j])))
		})
	}
	sortBy(folders, path.Base)
	sortBy(notes, noteName)
	return folders, notes
}

// target gives the note meant by [[target#title|alias]].
func (c *Vault) target(s string) string {
	s, _, _ = strings.Cut(s, "|")
	s, _, _ = strings.Cut(s, "#")
	return c.names[noteKey(strings.TrimSpace(s))]
}

// linked: the notes this one links to, then those that link to it.
func (c *Vault) linked(p string) []string {
	if c.links == nil {
		c.links, c.returns = map[string][]string{}, map[string][]string{}
		for q, n := range c.views {
			for t := n.Text; ; {
				i := strings.Index(t, "[[")
				if i < 0 {
					break
				}
				k := strings.Index(t[i:], "]]")
				if k < 0 {
					break
				}
				if v := c.target(t[i+2 : i+k]); v != "" && v != q && !slices.Contains(c.links[q], v) {
					c.links[q] = append(c.links[q], v)
					c.returns[v] = append(c.returns[v], q)
				}
				t = t[i+k+2:]
			}
		}
		for _, l := range c.returns {
			sort.Slice(l, func(i, j int) bool { return noteKey(l[i]) < noteKey(l[j]) })
		}
	}
	r := slices.Clone(c.links[p])
	for _, q := range c.returns[p] {
		if !slices.Contains(r, q) {
			r = append(r, q)
		}
	}
	return r
}

// --- Token

var reToken = regexp.MustCompile(`^(github_pat|ghp)_\w{20,}$`)

// token reads the access key. Dropped over USB, it leaves the visible disk at once.
func (c *Vault) token() string {
	if b, err := os.ReadFile(c.tokenDrop); err == nil {
		j := strings.TrimSpace(string(b))
		if !reToken.MatchString(j) {
			logln("token: none in this file")
			c.state = "Jeton illisible"
			return ""
		}
		err := os.MkdirAll(filepath.Dir(c.tokenSafe), 0o755)
		if err == nil {
			err = os.WriteFile(c.tokenSafe, []byte(j), 0o600)
		}
		if err == nil {
			err = os.Chmod(c.tokenSafe, 0o600)
		}
		if err != nil {
			logln("token not stored", err)
			return j
		}
		os.WriteFile(c.tokenDrop, bytes.Repeat([]byte("0"), len(b)), 0o600)
		os.Remove(c.tokenDrop)
		logln("token moved to internal storage")
		c.nextTry = time.Time{}
		return j
	}
	b, _ := os.ReadFile(c.tokenSafe)
	return strings.TrimSpace(string(b))
}

func (c *Vault) summary() string {
	switch {
	case c.done != nil:
		return "Synchronisation"
	case c.state != "":
		return c.state
	case c.d.Seen == 0:
		return "Pas encore reçu"
	}
	t := time.Unix(c.d.Seen, 0)
	if time.Since(t) < 20*time.Hour {
		return t.Format("15:04")
	}
	return shortDate(t)
}

// --- GitHub

type github struct {
	w        *WebClient
	api      string
	repo     string // "/repos/owner/repo"
	branch   string
	token    string
	attempts string // file of the pushes whose answer never came
	older    []attempt
}

var errToken = errors.New("token refused")
var errNotFound = errors.New("not found, or out of reach of the token")
var errOutdated = errors.New("the repository changed in the meantime")

func (g *github) request(ctx context.Context, verb, path, shape string, body any, f func(io.Reader) error) error {
	var c io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		c = bytes.NewReader(b)
	}
	q, err := http.NewRequestWithContext(ctx, verb, g.api+path, c)
	if err != nil {
		return err
	}
	q.Header.Set("Authorization", "Bearer "+g.token)
	q.Header.Set("Accept", shape)
	q.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	q.Header.Set("User-Agent", "liseuse/1.0")
	p, err := g.w.c.Do(q)
	if err != nil {
		return err
	}
	defer p.Body.Close()
	switch p.StatusCode {
	case 200, 201:
		return f(p.Body)
	case 404:
		return fmt.Errorf("%w (%s)", errNotFound, verb)
	case 401, 403:
		if p.Header.Get("X-RateLimit-Remaining") == "0" {
			return httpError(429)
		}
		return fmt.Errorf("%w (%d, %s)", errToken, p.StatusCode, verb)
	case 409, 422:
		if verb == "PATCH" {
			return errOutdated
		}
	}
	return httpError(p.StatusCode)
}

func (g *github) json(ctx context.Context, verb, path string, body, res any) error {
	return g.request(ctx, verb, path, "application/vnd.github+json", body, func(r io.Reader) error {
		return json.NewDecoder(io.LimitReader(r, 32<<20)).Decode(res)
	})
}

type gitObject struct {
	Sha string `json:"sha"`
}

func gitSHA(b string) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00%s", len(b), b)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// notes rereads the file list and only downloads new or modified notes.
func (g *github) notes(ctx context.Context, tree string, before map[string]*Note) (map[string]*Note, error) {
	var a struct {
		Truncated bool `json:"truncated"`
		Files     []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			Sha  string `json:"sha"`
		} `json:"tree"`
	}
	if err := g.json(ctx, "GET", g.repo+"/git/trees/"+tree+"?recursive=1", nil, &a); err != nil {
		return nil, err
	}
	if a.Truncated {
		return nil, errors.New("incomplete list of notes")
	}
	known := map[string]*Note{} // a moved note keeps its content
	for _, n := range before {
		known[n.Sha] = n
	}
	r := map[string]*Note{}
	missing := map[string]*Note{}
	for _, f := range a.Files {
		if f.Type != "blob" || !visible(f.Path) {
			continue
		}
		n := known[f.Sha]
		if n == nil {
			n = &Note{Sha: f.Sha}
			known[f.Sha], missing[f.Sha] = n, n
		}
		r[f.Path] = n
	}
	var w sync.WaitGroup
	var mu sync.Mutex
	var failure error
	file := make(chan *Note)
	for range min(6, len(missing)) {
		w.Go(func() {
			for n := range file {
				err := g.request(ctx, "GET", g.repo+"/git/blobs/"+n.Sha, "application/vnd.github.raw+json", nil, func(r io.Reader) error {
					b, err := io.ReadAll(io.LimitReader(r, 4<<20))
					if err == nil && gitSHA(string(b)) != n.Sha {
						err = errors.New("note damaged during transfer")
					}
					n.Text = string(b)
					return err
				})
				if err != nil {
					mu.Lock()
					failure = err
					mu.Unlock()
				}
			}
		})
	}
	for _, n := range missing {
		file <- n
	}
	close(file)
	w.Wait()
	if failure != nil {
		return nil, failure
	}
	return r, nil
}

// publish adds a commit on top of the one just read. If someone else pushed in between, nothing is written.
// attempt: a commit we asked to publish. If the answer is lost (Wi-Fi cut, shutdown), the next run checks whether it
// went through, so as not to replay edits already sent.
type attempt struct {
	Sha         string `json:"sha"`
	N           int    `json:"n"`
	Fingerprint string `json:"empreinte"`
}

func fingerprint(eds []Edit) string {
	b, _ := json.Marshal(eds)
	return gitSHA(string(b))
}

// alreadySent tells how many edits, from the first one, are already in the branch.
func (g *github) alreadySent(ctx context.Context, head string, eds []Edit) (int, error) {
	for _, t := range g.older {
		if t.N > len(eds) || fingerprint(eds[:t.N]) != t.Fingerprint {
			continue
		}
		var r struct{ Status string }
		err := g.json(ctx, "GET", g.repo+"/compare/"+t.Sha+"..."+head+"?per_page=1", nil, &r)
		if errors.Is(err, errNotFound) { // unknown commit: it never went through
			continue
		}
		if err != nil {
			return 0, err
		}
		if r.Status == "ahead" || r.Status == "identical" {
			return t.N, nil
		}
	}
	return 0, nil
}

func (g *github) publish(ctx context.Context, head, tree, message string, changes map[string]string, eds []Edit) (string, error) {
	type entry struct {
		Path    string `json:"path"`
		Mode    string `json:"mode"`
		Type    string `json:"type"`
		Content string `json:"content"`
	}
	var l []entry
	for _, p := range slices.Sorted(maps.Keys(changes)) {
		l = append(l, entry{p, "100644", "blob", changes[p]})
	}
	var t, c, ref gitObject
	if err := g.json(ctx, "POST", g.repo+"/git/trees", map[string]any{"base_tree": tree, "tree": l}, &t); err != nil {
		return "", err
	}
	if err := g.json(ctx, "POST", g.repo+"/git/commits", map[string]any{"message": message, "tree": t.Sha, "parents": []string{head}}, &c); err != nil {
		return "", err
	}
	if g.attempts != "" && len(eds) > 0 {
		b, err := json.Marshal([]attempt{{c.Sha, len(eds), fingerprint(eds)}})
		if err == nil {
			err = writeFile(g.attempts, b)
		}
		if err != nil {
			return "", err
		}
	}
	return c.Sha, g.json(ctx, "PATCH", g.repo+"/git/refs/heads/"+g.branch, map[string]any{"sha": c.Sha, "force": false}, &ref)
}

// --- Synchronization

type outcome struct {
	d       vaultData
	reqs    []*noteRequest // completed: book note chosen
	changed bool
	sent    int
	applied int // edits included in what was received
}

func (g *github) sync(ctx context.Context, d vaultData, wantedAll []*noteRequest, eds []Edit) (*outcome, error) {
	remaining, sentCount := eds, 0
	for trial := 0; ; trial++ {
		reqs := make([]*noteRequest, len(wantedAll)) // a refused push leaves no trace in the next attempt
		for i, x := range wantedAll {
			reqs[i] = x.copyOf()
		}
		var ref struct{ Object gitObject }
		if err := g.json(ctx, "GET", g.repo+"/git/ref/heads/"+g.branch, nil, &ref); err != nil {
			return nil, err
		}
		head := ref.Object.Sha
		if len(g.older) > 0 {
			n, err := g.alreadySent(ctx, head, eds)
			if err != nil {
				return nil, err
			}
			sentCount, g.older = n, nil
			remaining = eds[n:]
		}
		if head == d.Head && len(reqs)+len(remaining) == 0 {
			d.Seen = time.Now().Unix()
			return &outcome{d: d, applied: sentCount}, nil
		}
		var c struct{ Tree gitObject }
		if err := g.json(ctx, "GET", g.repo+"/git/commits/"+head, nil, &c); err != nil {
			return nil, err
		}
		notes := d.Notes
		if head != d.Head {
			var err error
			if notes, err = g.notes(ctx, c.Tree.Sha, d.Notes); err != nil {
				return nil, err
			}
		}
		if d.Since == 0 {
			d.Since = time.Now().Unix()
		}
		d.Head, d.Notes, d.Seen = head, notes, time.Now().Unix() // kept, even if the push has to be redone
		after := replay(notes, remaining)
		changes, message := writeBookNotes(after, reqs, d.Since)
		if changes == nil {
			changes = map[string]string{}
		}
		if len(changes) == 0 {
			message = ""
		}
		var mine []string
		for p, n := range after {
			if notes[p] == nil || notes[p].Text != n.Text {
				mine = append(mine, p)
				if _, ok := changes[p]; !ok {
					changes[p] = n.Text
				}
			}
		}
		if len(mine) > 0 {
			slices.Sort(mine)
			message = strings.TrimSuffix(notesMessage(mine)+" · "+message, " · ")
		}
		if len(changes) == 0 {
			return &outcome{d: d, reqs: reqs, changed: true, applied: len(eds)}, nil
		}
		create, err := g.publish(ctx, head, c.Tree.Sha, message, changes, eds)
		if errors.Is(err, errOutdated) && trial < 4 {
			continue
		}
		if err != nil {
			return nil, err
		}
		notes = maps.Clone(notes)
		for p, t := range changes {
			notes[p] = &Note{gitSHA(t), t}
		}
		for _, x := range reqs {
			if n := notes[x.bookNote]; n != nil {
				x.sha = n.Sha
			}
		}
		d.Head, d.Notes = create, notes
		return &outcome{d: d, reqs: reqs, changed: true, sent: len(changes), applied: len(eds)}, nil
	}
}

// --- Book notes

// Link from a book to its note. Path "-": the note was deleted from the vault, it is not created again.
type NoteLink struct {
	Path string `json:"chemin"`
	Sha  string `json:"sha,omitempty"`
}

type quote struct {
	p     *Passage
	text  string
	where string
	date  int64
	older []string // versions already written in the note
	fresh bool     // to send
}

// noteRequest: what a book expects from the vault, copied for the goroutine that talks to GitHub.
type noteRequest struct {
	book, title, author string
	bookNote, sha       string
	quotes              []*quote
}

func (d *noteRequest) copyOf() *noteRequest {
	n := *d
	n.quotes = make([]*quote, len(d.quotes))
	for i, c := range d.quotes {
		x := *c
		n.quotes[i] = &x
	}
	return &n
}

const noBookNote = "-"

func (p *Passage) toSend() bool { return len(p.Sent) != 1 || p.Sent[0] != p.clean() }

// requests: the books with a quote to send, or that just passed 10%. Never a manga.
func (a *App) requests() (r []*noteRequest) {
	b := a.b
	by := map[string][]*Passage{}
	for _, p := range b.passages {
		by[p.Book] = append(by[p.Book], p)
	}
	books := map[string]bool{}
	for c, l := range by {
		if slices.ContainsFunc(l, (*Passage).toSend) {
			books[c] = true
		}
	}
	for c, s := range b.state.Progress {
		if _, knownNet := b.state.Names[c]; b.records[c] == nil && !knownNet { // gone without leaving a title
			continue
		}
		if s != nil && b.state.BookNotes[c] == nil && (s.State == finished || s.State == inProgress && s.Pct >= 10) {
			books[c] = true
		}
	}
	for _, c := range slices.Sorted(maps.Keys(books)) {
		f, l := b.records[c], b.state.BookNotes[c]
		if f != nil && f.manga() || strings.EqualFold(path.Ext(c), ".cbz") || l != nil && l.Path == noBookNote {
			continue
		}
		d := &noteRequest{book: c}
		d.title, d.author = b.identity(c)
		d.title = uncapitalize(d.title)
		if l != nil {
			d.bookNote, d.sha = l.Path, l.Sha
		}
		for _, p := range b.passagesOf(c) {
			d.quotes = append(d.quotes, &quote{p: p, text: p.clean(), where: p.Where, date: p.Date, older: slices.Clone(p.Sent), fresh: p.toSend()})
		}
		r = append(r, d)
	}
	return r
}

var reForbidden = regexp.MustCompile(`[\\/:*?"<>|#^\[\]]+`)

// bookNoteName: the title, without what Obsidian refuses in a file name.
func bookNoteName(t string) string {
	t = strings.ReplaceAll(norm.NFC.String(t), "’", "'")
	return strings.Trim(squeezeSpaces(reForbidden.ReplaceAllString(t, " ")), " .")
}

// uncapitalize: "LES FRÈRES KARAMAZOV" becomes "Les Frères Karamazov".
func uncapitalize(t string) string {
	if t != strings.ToUpper(t) || len(strings.Fields(t)) < 2 {
		return t
	}
	m := strings.Fields(strings.ToLower(t))
	for i, x := range m {
		if r := []rune(x); i == 0 || len(r) > 3 && !strings.Contains(" dans pour avec sans sous chez ", " "+x+" ") {
			m[i] = string(unicode.ToUpper(r[0])) + string(r[1:])
		}
	}
	return strings.Join(m, " ")
}

func shortTitle(t string) string {
	for _, s := range []string{" : ", ": ", " suivi de ", " suivi du "} {
		if i := strings.Index(t, s); i > 0 {
			t = t[:i]
		}
	}
	return t
}

// bookNotesDir: creating a "Fiches de lecture" folder in the vault is enough to ask for book notes.
func bookNotesDir(notes map[string]*Note) (r string) {
	for p := range notes {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			if folderName(d) == "Fiches de lecture" && (r == "" || d < r) {
				r = d
			}
		}
	}
	return r
}

// writeBookNotes computes the files to write. It also completes each request: the note chosen, or "-".
func writeBookNotes(notes map[string]*Note, reqs []*noteRequest, since int64) (map[string]string, string) {
	changes := map[string]string{}
	base := bookNotesDir(notes)
	if base == "" { // no "Fiches de lecture" folder: the reader does not want them
		return nil, ""
	}
	unfinished := base // or its "Pas terminé" subfolder, if there is one
	records := []string{}
	for p := range notes {
		if strings.HasPrefix(p, base+"/") {
			records = append(records, p)
			if d := path.Dir(p); path.Dir(d) == base && norm.NFC.String(path.Base(d)) == "Pas terminé" {
				unfinished = d
			}
		}
	}
	sort.Strings(records)
	read := func(p string) string {
		if t, ok := changes[p]; ok {
			return t
		}
		return notes[p].Text
	}
	books, quotes, title := 0, 0, ""
	for _, d := range reqs {
		newItems := 0
		for _, c := range d.quotes {
			if c.fresh {
				newItems++
			}
		}
		if d.bookNote != "" {
			d.bookNote = followBookNote(notes, records, d.bookNote, d.sha)
			if d.bookNote == "" { // deleted in Obsidian: that is a choice
				d.bookNote = noBookNote
				continue
			}
		} else if d.bookNote = findBookNote(notes, records, d.title, d.author); d.bookNote != "" {
			// A note written by hand keeps its quotes as they are; only those made after setup are added.
			empty := emptySection(read(d.bookNote))
			for _, c := range d.quotes {
				if c.fresh && !empty && c.date < since {
					c.fresh = false
					newItems--
				}
			}
		}
		before, created := "", false
		if d.bookNote == "" {
			name := bookNoteName(d.title)
			if name == "" {
				continue
			}
			for p := range notes {
				if noteKey(p) == strings.ToLower(name) { // two notes with the same name would make links ambiguous
					name += " (livre)"
					break
				}
			}
			d.bookNote, created = unfinished+"/"+name+".md", true
			if _, ok := changes[d.bookNote]; ok {
				d.bookNote = unfinished + "/" + name + " - " + bookNoteName(d.author) + ".md"
			}
			before = blankBookNote(d.author)
		} else {
			before = read(d.bookNote)
		}
		after := before
		if newItems > 0 {
			after = addQuotes(before, d.quotes)
		}
		if created || after != before {
			changes[d.bookNote] = after
			books++
			quotes += newItems
			title = d.title
		}
	}
	m := "📖 lecture: "
	if books == 1 {
		m += title
	} else {
		m += fmt.Sprint(books, " fiches")
	}
	if quotes > 0 {
		m += ", " + plural(quotes, "citation", "citations")
	}
	return changes, m
}

// followBookNote finds a note that was moved or renamed.
func followBookNote(notes map[string]*Note, records []string, p, sha string) string {
	if notes[p] != nil {
		return p
	}
	for _, f := range records {
		if noteKey(f) == noteKey(p) {
			return f
		}
	}
	for _, f := range records {
		if sha != "" && notes[f].Sha == sha {
			return f
		}
	}
	return ""
}

// findBookNote looks for an existing note for this book, from its full or shortened title.
func findBookNote(notes map[string]*Note, records []string, title, author string) string {
	key := func(s string) string { return titleKey(words(s)) } // without the articles
	t, short := key(title), key(shortTitle(title))
	for _, f := range records {
		if n := key(noteName(f)); n != "" && n == t {
			return f
		}
	}
	name := words(author)
	for _, f := range records {
		n := key(noteName(f))
		if n == "" || n != short && !strings.HasPrefix(t+" ", n+" ") && !strings.HasPrefix(n+" ", t+" ") {
			continue
		}
		if len(name) > 0 && slices.Contains(words(notes[f].Text), name[len(name)-1]) {
			return f
		}
	}
	return ""
}

func blankBookNote(author string) string {
	if author != "" {
		author += "\n\n"
	}
	return author + "## Résumé\n\n## Citations\n\n---\n#lecture\n"
}

// section gives the bounds of the content of "## Citations", or -1.
func section(t string) (int, int) {
	start, pos := -1, 0
	for _, l := range strings.SplitAfter(t, "\n") {
		s := strings.TrimSpace(l)
		if start < 0 {
			if strings.HasPrefix(s, "#") && strings.EqualFold(strings.TrimSpace(strings.Trim(s, "#")), "citations") {
				start = pos + len(l)
			}
		} else if s == "---" || strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "## ") {
			return start, pos
		}
		pos += len(l)
	}
	if start < 0 {
		return -1, -1
	}
	return start, len(t)
}

func emptySection(t string) bool {
	a, z := section(t)
	return a >= 0 && strings.TrimSpace(t[a:z]) == ""
}

// letters: what is left of a text without formatting or punctuation, for comparison.
func letters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, norm.NFC.String(s))
}

func (c *quote) line() string { return "- \"" + c.text + "\"" }

// addQuotes appends new quotes to the section. An extended quote replaces its own line; nothing else changes.
func addQuotes(t string, quotes []*quote) string {
	if a, _ := section(t); a < 0 { // no such section: just before the footer of the note
		footer := len(t)
		if i := strings.LastIndex("\n"+t, "\n---\n"); i >= 0 {
			footer = i
		}
		head := strings.TrimRight(t[:footer], "\n")
		if head != "" {
			head += "\n\n"
		}
		t = head + "## Citations\n\n" + t[footer:]
	}
	var already []string
	for l := range strings.SplitSeq(t, "\n") {
		already = append(already, letters(l))
	}
	present := func(c string) bool {
		c = letters(c)
		return slices.ContainsFunc(already, func(l string) bool { return l == c || len(c) > 25 && strings.Contains(l, c) })
	}
	var b strings.Builder
	for _, c := range quotes {
		if !c.fresh {
			continue
		}
		placed := false
		for _, v := range c.older {
			stale := "\n- \"" + v + "\"\n"
			i := strings.Index(t, stale)
			if i < 0 {
				continue
			}
			if !placed {
				t = t[:i+1] + c.line() + "\n" + t[i+len(stale):]
				placed = true
				continue
			}
			end := i + len(stale) // two merged quotes become one: the page and blank line of the second go too
			for k := 0; k < 2; k++ {
				n := strings.IndexByte(t[end:], '\n')
				if n < 0 || k == 0 && !strings.HasPrefix(t[end:], "\t") {
					continue
				}
				if k == 1 && n > 0 {
					break
				}
				end += n + 1
			}
			t = t[:i+1] + t[end:]
		}
		if placed || present(c.text) {
			continue
		}
		b.WriteString(c.line() + "\n")
		if c.where != "" {
			b.WriteString("\t" + c.where + "\n")
		}
		b.WriteByte('\n')
	}
	if b.Len() == 0 {
		return t
	}
	a, z := section(t)
	body := strings.TrimRight(t[a:z], " \t\n")
	if body != "" {
		body += "\n\n"
	}
	return t[:a] + body + b.String() + t[z:]
}

// These titles already say what they are.
var rePart = regexp.MustCompile(`(?i)^(?:chapitre|chap\.|partie|livre|acte|scène|tome|section|introduction|préface|prologue|préambule|présentation|avant-propos|conclusion|épilogue|postface|annexe|(?:premi|deuxi|second|troisi|quatri|cinqui|sixi|septi|huiti)\S*\s+(?:partie|livre|section|carnet))(?:[^\pL]|$)`)

// place writes where a quote is, as existing notes do: Chapitre "Le passeur".
func place(book, title string) string {
	t := squeezeSpaces(strings.NewReplacer("\u00a0", " ", "\u202f", " ").Replace(title))
	if n := len(book); n > 0 && len(t) > n+2 && strings.EqualFold(t[:n], book) && t[n:n+2] == ", " { // the book as only parent
		t = t[n+2:]
	}
	roman := func(m string) bool { return reRoman.MatchString(strings.Trim(m, ",.: ")) }
	switch {
	case t == "":
		return ""
	case rePart.MatchString(t):
		if t == strings.ToUpper(t) { // "PREMIÈRE PARTIE, IV"
			m := strings.Fields(t)
			for i, x := range m {
				if !roman(x) {
					m[i] = strings.ToLower(x)
				}
			}
			r := []rune(strings.Join(m, " "))
			t = string(unicode.ToUpper(r[0])) + string(r[1:])
		}
		return t
	case parseNumber(t) > 0:
		return "Chapitre " + strings.TrimRight(t, ".")
	}
	return "Chapitre \"" + strings.ReplaceAll(t, "\"", "'") + "\""
}

// --- Interface side

// toSync tells whether there is something to send, and whether it is time to try.
func (a *App) toSync() bool {
	c := a.vault
	if !a.b.state.Notes || !c.due() {
		return false
	}
	c.load()
	return (len(c.edits) > 0 || c.records != "" && len(a.requests()) > 0) && c.token() != ""
}

// sync talks to GitHub in the background. The returned channel closes as soon as the network is no longer needed.
func (a *App) sync() chan struct{} {
	c := a.vault
	if !a.b.state.Notes {
		return nil
	}
	if c.done != nil {
		return c.done
	}
	j := c.token()
	repo, branch := c.repo()
	switch {
	case repo == "":
		c.state = "Dépôt à indiquer"
		return nil
	case j == "":
		if c.state != "Jeton illisible" {
			c.state = "Jeton absent"
		}
		return nil
	}
	c.load()
	g := &github{w: a.network.w, api: c.api, repo: "/repos/" + repo, branch: branch, token: j, attempts: c.attemptsFile()}
	if err := readJSON(g.attempts, &g.older); err != nil && !os.IsNotExist(err) {
		logln("previous push", err)
	}
	reqs, d, eds := a.requests(), c.d, slices.Clone(c.edits)
	if !a.b.state.WifiProven {
		if f, err := os.Create(c.marker); err == nil {
			f.Sync()
			f.Close()
			syscall.Sync()
		}
	}
	var r *outcome
	c.done = a.network.launch(90*time.Second, func(ctx context.Context) (err error) {
		if r, err = g.sync(ctx, d, reqs, eds); err == nil {
			var b []byte
			if b, err = json.Marshal(&r.d); err == nil {
				err = writeFile(c.file, b)
			}
		}
		return err
	}, func(err error) { a.synced(r, err) })
	return c.done
}

func (a *App) synced(r *outcome, err error) {
	c := a.vault
	c.done, c.state, c.wary = nil, "", false
	os.Remove(c.marker)
	if err != nil {
		logln("vault", err)
		c.nextTry = time.Now().Add(30 * time.Minute)
		switch {
		case errors.Is(err, errToken):
			c.state = "Jeton refusé"
		case errors.Is(err, errNotFound):
			c.state = "Dépôt introuvable"
		case errors.Is(err, errUnknown):
			c.state = "Aucun Wi-Fi connu"
		case errors.Is(err, errWifi):
			c.state = "Wi-Fi indisponible"
		default:
			c.state = "Pas de réponse"
		}
	}
	if r != nil {
		c.d = r.d
		if !a.b.state.WifiProven {
			a.b.state.WifiProven, a.dirty = true, true
		}
		c.nextTry = time.Time{}
		if r.applied > 0 { // those made during the exchange wait for the next one
			c.edits = slices.Clone(c.edits[r.applied:])
			a.dirtyEdits = true
		}
		if r.changed {
			c.index()
		}
		for _, d := range r.reqs {
			if d.bookNote == "" {
				continue
			}
			if d.bookNote == noBookNote {
				a.b.state.BookNotes[d.book] = &NoteLink{Path: noBookNote}
			} else {
				a.b.state.BookNotes[d.book] = &NoteLink{d.bookNote, d.sha}
			}
			for _, x := range d.quotes {
				x.p.Sent = []string{x.text}
			}
			a.dirty, a.dirtyPassages = true, true
		}
		if r.sent > 0 {
			logln("vault:", plural(r.sent, "note sent", "notes sent"))
		}
		a.save()
		os.Remove(c.attemptsFile())
		os.Remove(c.attemptsFile() + ".avant")
	}
	if a.asleep {
		return
	}
	switch e := a.top().(type) {
	case *List:
		if e.notes && (err != nil || r != nil && r.changed) {
			a.show(menus)
		}
	case *Settings:
		a.show(menus)
	}
}

// identity: title and author of a book, even if it has left the e-reader.
func (b *Library) identity(c string) (string, string) {
	if f := b.records[c]; f != nil {
		return f.Title, f.Author
	}
	if n, ok := b.state.Names[c]; ok {
		return n[0], n[1]
	}
	t, _, _ := strings.Cut(strings.TrimSuffix(path.Base(c), ".epub"), " -- ")
	return t, ""
}
