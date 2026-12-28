package main

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/crypto/x509roots/fallback"
	"golang.org/x/text/unicode/norm"
)

// Result: a book that can be downloaded.
type Result struct {
	Title, Author, Source, Detail string
	french, on                    bool
	addresses                     []string // tried in order
	state, name                   string
}

func (t *Result) subtitle() string {
	return strings.Join(slices.DeleteFunc([]string{t.Author, t.Source, t.Detail}, func(s string) bool { return s == "" }), ", ")
}

var reForbiddenChars = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)

// file: name of the book once on the e-reader.
func (t *Result) file() string {
	if t.name != "" {
		return t.name
	}
	s := t.Title
	if t.Author != "" {
		s += " - " + t.Author
	}
	s = strings.Trim(squeezeSpaces(reForbiddenChars.ReplaceAllString(norm.NFC.String(s), " ")), " .")
	for len(s) > 180 {
		r := []rune(s)
		s = strings.TrimSpace(string(r[:len(r)-1]))
	}
	t.name = s + ".epub"
	return t.name
}

// Source queried at each search, on top of the bundled catalog. To add one: write this method and register it in openSources.
// An OPDS catalog (Calibre-Web for example) needs no code: one "name address" line in sources.txt.
type Source interface {
	search(ctx context.Context, w *WebClient, q string) ([]*Result, error)
}

func openSources(dir string) []Source {
	r := []Source{wikisource{}, archives{}}
	b, _ := os.ReadFile(filepath.Join(dir, "sources.txt"))
	for l := range strings.Lines(string(b)) {
		if c := strings.Fields(l); len(c) == 2 && strings.HasPrefix(c[1], "http") {
			r = append(r, &opds{name: c[0], root: c[1]})
		}
	}
	return r
}

// WebClient: web requests.
type WebClient struct{ c *http.Client }

func newWebClient() *WebClient {
	return &WebClient{&http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 60 * time.Second, IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true}}}
}

type httpError int

func (e httpError) Error() string { return fmt.Sprint("réponse ", int(e)) }

func (w *WebClient) read(ctx context.Context, address string, f func(io.Reader) error) error {
	for trial := 0; ; trial++ {
		q, err := http.NewRequestWithContext(ctx, "GET", address, nil)
		if err != nil {
			return err
		}
		q.Header.Set("User-Agent", "liseuse/1.0")
		p, err := w.c.Do(q)
		if err != nil {
			return err
		}
		if p.StatusCode == 200 {
			defer p.Body.Close()
			return f(p.Body)
		}
		p.Body.Close()
		n, err := strconv.Atoi(p.Header.Get("Retry-After"))
		if err != nil {
			n = 2
		}
		if trial > 0 || p.StatusCode != 429 || n > 8 {
			return httpError(p.StatusCode)
		}
		select { // the site asks to wait a little
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(n+1) * time.Second):
		}
	}
}

func (w *WebClient) all(ctx context.Context, address string) (b []byte, err error) {
	err = w.read(ctx, address, func(c io.Reader) error { b, err = io.ReadAll(io.LimitReader(c, 8<<20)); return err })
	return b, err
}

// download saves the book, checks that it opens, then gives it its final name.
func (w *WebClient) download(ctx context.Context, t *Result, tmp, dest string) (err error) {
	defer os.Remove(tmp)
	for _, a := range t.addresses {
		err = w.read(ctx, a, func(c io.Reader) error {
			f, err := os.Create(tmp)
			if err != nil {
				return err
			}
			n, err := io.Copy(f, io.LimitReader(c, 200<<20))
			if n == 200<<20 {
				err = errors.New("file too large")
			}
			return errors.Join(err, f.Sync(), f.Close())
		})
		if err == nil {
			var l *Book
			if l, err = openBook(tmp); err == nil {
				l.close()
				return os.Rename(tmp, dest)
			}
		}
		if ctx.Err() != nil {
			break
		}
		logln("download", a, err)
	}
	return err
}

// --- Wikisource: search through its API, EPUB built by the official export.

type wikisource struct{}

var reEdition = regexp.MustCompile(`\s*\(((?:trad\.|éd\.|édition)[^)]*)\)`)

const apiWikisource = "https://fr.wikisource.org/w/api.php?action=query&format=json&formatversion=2&"

type wikiResponse struct {
	Search []struct{ Title string }
	Pages  []struct {
		Title      string
		Missing    bool
		Pageprops  map[string]string
		Categories []struct{ Title string }
	}
}

func (wikisource) request(ctx context.Context, w *WebClient, v url.Values) (*wikiResponse, error) {
	for range 2 { // the API sometimes returns a transient error instead of the results
		b, err := w.all(ctx, apiWikisource+v.Encode())
		if err != nil {
			return nil, err
		}
		var r struct{ Query *wikiResponse }
		if json.Unmarshal(b, &r) == nil && r.Query != nil {
			return r.Query, nil
		}
		time.Sleep(time.Second)
	}
	return nil, errors.New("unreadable answer from Wikisource")
}

func (s wikisource) search(ctx context.Context, w *WebClient, q string) (r []*Result, err error) {
	rep, err := s.request(ctx, w, url.Values{"list": {"search"}, "srsearch": {q}, "srnamespace": {"0"}, "srlimit": {"50"}, "srprop": {""}, "srinfo": {""}})
	if err != nil {
		return nil, err
	}
	wanted := usable(words(q))
	var pages []string
	for _, x := range rep.Search {
		page, _, _ := strings.Cut(x.Title, "/") // "Book/Chapter 3": the book
		if !slices.Contains(pages, page) && slices.ContainsFunc(words(page), func(m string) bool { return slices.Contains(wanted, m) }) {
			pages = append(pages, page)
		}
	}
	if len(pages) == 0 {
		return nil, nil
	}
	// Many well-known titles lead to a mere list of editions: those are not books.
	rep, err = s.request(ctx, w, url.Values{"titles": {strings.Join(pages, "|")}, "prop": {"pageprops|categories"}, "ppprop": {"disambiguation"},
		"clcategories": {"Catégorie:Bon pour export"}, "cllimit": {"50"}})
	if err != nil {
		return nil, err
	}
	books := map[string]bool{} // true: proofread and ready for export
	for _, p := range rep.Pages {
		if _, list := p.Pageprops["disambiguation"]; !list && !p.Missing {
			books[p.Title] = len(p.Categories) > 0
		}
	}
	for _, page := range pages {
		on, ok := books[page]
		if !ok || len(r) == 8 {
			continue
		}
		t := &Result{Title: reEdition.ReplaceAllString(page, ""), Source: "Wikisource", french: true, on: on,
			addresses: []string{"https://ws-export.wmcloud.org/?lang=fr&format=epub-3&page=" + url.QueryEscape(page)}}
		if m := reEdition.FindStringSubmatch(page); m != nil {
			t.Detail = m[1]
		}
		r = append(r, t)
	}
	return r, nil
}

// --- Internet Archive: its index, then the free EPUB of each item.

type archives struct{}

type archiveItem struct {
	Identifier, Title string
	Creator, Language json.RawMessage
	Restricted        json.RawMessage `json:"access-restricted-item"`
}

type archiveResponse struct {
	Response struct{ Docs []archiveItem } `json:"response"`
}

const apiArchive = "https://archive.org/advancedsearch.php"

func (archives) search(ctx context.Context, w *WebClient, q string) (r []*Result, err error) {
	var conditions []string
	for _, m := range words(q) {
		conditions = append(conditions, `(title:("`+m+`") OR creator:("`+m+`"))`)
	}
	if len(conditions) == 0 {
		return nil, nil
	}
	v := url.Values{"q": {strings.Join(conditions, " AND ") + " AND format:(EPUB) AND mediatype:texts"},
		"fl[]": {"identifier", "title", "creator", "language", "access-restricted-item"}, "rows": {"10"}, "sort": {"downloads desc"}, "output": {"json"}}
	b, err := w.all(ctx, apiArchive+"?"+v.Encode())
	if err != nil {
		return nil, err
	}
	var x archiveResponse
	if err := json.Unmarshal(b, &x); err != nil {
		return nil, fmt.Errorf("unreadable answer from the Internet Archive: %w", err)
	}
	docs := x.Response.Docs
	slices.SortStableFunc(docs, func(a, b archiveItem) int {
		return cmp.Compare(triState(jsonText(a.Restricted) != ""), triState(jsonText(b.Restricted) != ""))
	})
	var pending sync.WaitGroup
	var mu sync.Mutex
	started := 0
	for _, d := range docs {
		if started == 4 {
			break
		}
		if jsonText(d.Restricted) != "" {
			continue
		}
		started++
		pending.Go(func() {
			if t := w.file(ctx, d.Identifier, squeezeSpaces(d.Title), readableAuthor(jsonText(d.Creator)), jsonText(d.Language)); t != nil {
				mu.Lock()
				r = append(r, t)
				mu.Unlock()
			}
		})
	}
	pending.Wait()
	frenchFirst(r)
	return r[:min(len(r), 6)], nil
}

// file returns the item if it offers a downloadable EPUB; nil otherwise.
func (w *WebClient) file(ctx context.Context, id, title, author, lang string) *Result {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	b, err := w.all(ctx, "https://archive.org/metadata/"+url.PathEscape(id))
	if err != nil {
		return nil
	}
	var m struct {
		Metadata struct {
			Language json.RawMessage
			Year     string
		}
		Files []struct {
			Name, Format, Size string
			Private            bool
		}
	}
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	if l := jsonText(m.Metadata.Language); l != "" {
		lang = l
	}
	best := -1
	for i, f := range m.Files {
		size, _ := strconv.Atoi(f.Size)
		if f.Format == "EPUB" && !f.Private && (best < 0 || size < sizeOf(m.Files[best].Size)) && size <= 6<<20 {
			best = i
		}
	}
	if best < 0 {
		return nil
	}
	base := "https://archive.org/download/" + url.PathEscape(id) + "/"
	names := []string{url.PathEscape(m.Files[best].Name)}
	if names[0] != url.PathEscape(id)+".epub" {
		names = append(names, url.PathEscape(id)+".epub")
	}
	addresses := make([]string, len(names))
	for i, n := range names {
		addresses[i] = base + n
	}
	return &Result{Title: title, Author: author, Source: "Internet Archive", Detail: m.Metadata.Year,
		french: slices.Contains([]string{"fre", "fra", "fr", "French"}, lang), addresses: addresses}
}

func sizeOf(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// jsonText: a field of the index, which can be a string or a list.
func jsonText(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	var l []string
	if json.Unmarshal(v, &l) == nil && len(l) > 0 {
		return l[0]
	}
	return ""
}

// frenchFirst puts French books first.
func frenchFirst(r []*Result) {
	slices.SortStableFunc(r, func(a, b *Result) int {
		return cmp.Compare(triState(b.french), triState(a.french))
	})
}

// --- OPDS catalogs

type opds struct{ name, root, template string }

type atomFeed struct {
	books       []*Result
	next, query string
}

type link struct {
	Rel      string `xml:"rel,attr"`
	Type     string `xml:"type,attr"`
	Href     string `xml:"href,attr"`
	Template string `xml:"template,attr"`
}

func (w *WebClient) opds(ctx context.Context, address string) (*atomFeed, error) {
	b, err := w.all(ctx, address)
	if err != nil {
		return nil, err
	}
	base, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	absolute := func(h string) string {
		if u, err := base.Parse(h); err == nil {
			return strings.NewReplacer("%7B", "{", "%7D", "}").Replace(u.String())
		}
		return ""
	}
	var x struct {
		Link  []link `xml:"http://www.w3.org/2005/Atom link"`
		Entry []struct {
			Title  string `xml:"http://www.w3.org/2005/Atom title"`
			Author string `xml:"http://www.w3.org/2005/Atom author>name"`
			Lang   string `xml:"http://purl.org/dc/terms/ language"`
			Link   []link `xml:"http://www.w3.org/2005/Atom link"`
		} `xml:"http://www.w3.org/2005/Atom entry"`
	}
	if err := xml.Unmarshal(b, &x); err != nil {
		return nil, fmt.Errorf("unreadable catalog: %w", err)
	}
	f := &atomFeed{}
	for _, l := range x.Link {
		switch l.Rel {
		case "next":
			f.next = absolute(l.Href)
		case "search":
			f.query = absolute(l.Href)
		}
	}
	for _, n := range x.Entry {
		for _, l := range n.Link {
			if l.Type == "application/epub+zip" && strings.HasPrefix(l.Rel, "http://opds-spec.org/acquisition") {
				f.books = append(f.books, &Result{Title: squeezeSpaces(n.Title), Author: squeezeSpaces(n.Author), french: !strings.HasPrefix(n.Lang, "en"),
					addresses: []string{absolute(l.Href)}})
				break
			}
		}
	}
	return f, nil
}

func (o *opds) search(ctx context.Context, w *WebClient, q string) ([]*Result, error) {
	if o.template == "" {
		f, err := w.opds(ctx, o.root)
		if err != nil {
			return nil, err
		}
		m := f.query
		if m != "" && !strings.Contains(m, "{searchTerms}") { // separate OpenSearch description
			b, err := w.all(ctx, m)
			if err != nil {
				return nil, err
			}
			var d struct {
				URL []link `xml:"Url"`
			}
			xml.Unmarshal(b, &d)
			base, _ := url.Parse(m)
			m = ""
			for _, l := range d.URL {
				if u, err := base.Parse(l.Template); err == nil && strings.Contains(l.Type, "atom") {
					m = strings.NewReplacer("%7B", "{", "%7D", "}").Replace(u.String())
					break
				}
			}
		}
		if !strings.Contains(m, "{searchTerms}") {
			return nil, errors.New(o.name + ": catalog without search")
		}
		o.template = m
	}
	f, err := w.opds(ctx, strings.ReplaceAll(o.template, "{searchTerms}", url.PathEscape(q)))
	if err != nil {
		return nil, err
	}
	for _, t := range f.books {
		t.Source, t.Author = o.name, readableAuthor(t.Author)
	}
	return f.books, nil
}
