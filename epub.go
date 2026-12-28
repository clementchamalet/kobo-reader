package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	_ "golang.org/x/image/webp"
	"golang.org/x/net/html"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/unicode/norm"
)

const maxFile = 64 << 20 // no larger internal file is read

type style uint8

const (
	italic style = 1 << iota
	bold
	superscript
)

type textRun struct {
	text  string
	style style
	link  string // "file#anchor" of a footnote mark, or path of an Obsidian note
}

type kind uint8

const (
	paragraph kind = iota
	title
	figure
	separator
)

type alignment uint8

const (
	justified alignment = iota
	left
	center
	right
)

// Block: a paragraph, a title, an image or a rule.
type Block struct {
	kind      kind
	level     int
	runs      []textRun
	align     alignment
	indent    bool
	quoted    int  // indentation levels
	pageBreak bool // starts a page
	image     string
	start     int // position of the first character in the chapter
	anchors   []string
	breath    bool // a blank separates it from the next one
	// Obsidian notes: tight spacing, lists.
	note      bool
	chipOn    string
	listLevel int // list levels
	src       int // original line in the note, starting at 1
}

func (b *Block) text() string {
	var s strings.Builder
	for _, m := range b.runs {
		s.WriteString(m.text)
	}
	return s.String()
}

type entry struct {
	title   string
	level   int
	chapter int
	anchor  string
	start   int
}

// An open book. A chapter is a file of the EPUB spine.
type Book struct {
	z      *zip.ReadCloser
	files  map[string]*zip.File
	base   string
	title  string
	author string
	lang   string
	cover  string
	spine  []string
	weight []int64
	total  int64
	rawToc []entry
	css    sync.Map // sheet -> []cssRule
	dims   sync.Map // image -> image.Point
}

type opf struct {
	Meta struct {
		Title   []string `xml:"title"`
		Authors []string `xml:"creator"`
		Lang    string   `xml:"language"`
		Metas   []struct {
			Name    string `xml:"name,attr"`
			Content string `xml:"content,attr"`
		} `xml:"meta"`
	} `xml:"metadata"`
	Items []struct {
		ID    string `xml:"id,attr"`
		Href  string `xml:"href,attr"`
		Type  string `xml:"media-type,attr"`
		Props string `xml:"properties,attr"`
	} `xml:"manifest>item"`
	Spine struct {
		Toc  string `xml:"toc,attr"`
		Refs []struct {
			ID     string `xml:"idref,attr"`
			Linear string `xml:"linear,attr"`
		} `xml:"itemref"`
	} `xml:"spine"`
}

func decodeXML(b []byte, v any) error {
	d := xml.NewDecoder(bytes.NewReader(safeUTF8(b)))
	d.Strict = false
	d.Entity = xml.HTMLEntity
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	return d.Decode(v)
}

// safeUTF8: everything is in UTF-8, except old files in UTF-16 or windows-1252.
func safeUTF8(b []byte) []byte {
	if len(b) > 1 && (b[0] == 0xff && b[1] == 0xfe || b[0] == 0xfe && b[1] == 0xff) {
		small := b[0] == 0xff
		var u []uint16
		for i := 2; i+1 < len(b); i += 2 {
			if small {
				u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
			} else {
				u = append(u, uint16(b[i+1])|uint16(b[i])<<8)
			}
		}
		return []byte(string(utf16.Decode(u)))
	}
	if !utf8.Valid(b) {
		if d, err := charmap.Windows1252.NewDecoder().Bytes(b); err == nil {
			return d
		}
	}
	return b
}

func openBook(path string) (*Book, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	l := &Book{z: z, files: map[string]*zip.File{}}
	for _, f := range z.File {
		l.files[f.Name] = f
	}
	if err := l.load(); err != nil {
		z.Close()
		return nil, err
	}
	return l, nil
}

func (l *Book) close() { l.z.Close() }

func (l *Book) read(name string) ([]byte, error) {
	f := l.files[name]
	if f == nil {
		for n, g := range l.files { // some EPUBs get the case wrong
			if strings.EqualFold(n, name) {
				f = g
				break
			}
		}
	}
	if f == nil {
		return nil, errors.New("missing from the book: " + name)
	}
	return extract(f)
}

func resolve(base, href string) (string, string) {
	href, anchor, _ := strings.Cut(href, "#")
	if d, err := url.PathUnescape(href); err == nil {
		href = d
	}
	if href == "" {
		return base, anchor
	}
	return path.Clean(path.Join(path.Dir(base), href)), anchor
}

func (l *Book) load() error {
	b, err := l.read("META-INF/container.xml")
	if err != nil {
		return err
	}
	var c struct {
		Roots []struct {
			Path string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	if err := decodeXML(b, &c); err != nil || len(c.Roots) == 0 {
		return errors.New("EPUB without a package document")
	}
	l.base = c.Roots[0].Path
	if b, err = l.read(l.base); err != nil {
		return err
	}
	var o opf
	if err := decodeXML(b, &o); err != nil {
		return err
	}
	if len(o.Meta.Title) > 0 {
		l.title = squeezeSpaces(o.Meta.Title[0])
	}
	if len(o.Meta.Authors) > 0 {
		l.author = squeezeSpaces(o.Meta.Authors[0])
	}
	l.lang = strings.ToLower(o.Meta.Lang)
	href, types, nav := map[string]string{}, map[string]string{}, ""
	coverID := ""
	for _, m := range o.Meta.Metas {
		if m.Name == "cover" {
			coverID = m.Content
		}
	}
	for _, i := range o.Items {
		href[i.ID], _ = resolve(l.base, i.Href)
		types[i.ID] = i.Type
		if strings.Contains(i.Props, "nav") {
			nav = href[i.ID]
		}
		isImage := strings.HasPrefix(i.Type, "image/")
		if isImage && (strings.Contains(i.Props, "cover-image") || i.ID == coverID) {
			l.cover = href[i.ID]
		}
	}
	if l.cover == "" {
		for _, i := range o.Items {
			s := strings.ToLower(i.ID + i.Href)
			if strings.HasPrefix(i.Type, "image/") && (strings.Contains(s, "cover") || strings.Contains(s, "couv")) {
				l.cover = href[i.ID]
				break
			}
		}
	}
	for _, r := range o.Spine.Refs {
		n := href[r.ID]
		if f := l.files[n]; f != nil {
			l.spine = append(l.spine, n)
			p := int64(f.UncompressedSize64) + 1
			l.weight = append(l.weight, p)
			l.total += p
		}
	}
	if len(l.spine) == 0 {
		return errors.New("EPUB without text")
	}
	l.readToc(nav, href[o.Spine.Toc])
	return nil
}

func squeezeSpaces(s string) string { return strings.Join(strings.Fields(s), " ") }

func (l *Book) indexOf(name string) int {
	for i, e := range l.spine {
		if e == name {
			return i
		}
	}
	return -1
}

type navPoint struct {
	Title string `xml:"navLabel>text"`
	Link  struct {
		Src string `xml:"src,attr"`
	} `xml:"content"`
	Children []navPoint `xml:"navPoint"`
}

func (l *Book) readToc(nav, ncx string) {
	add := func(base, t, href string, level int) {
		n, a := resolve(base, href)
		if i := l.indexOf(n); i >= 0 && squeezeSpaces(t) != "" {
			l.rawToc = append(l.rawToc, entry{title: squeezeSpaces(t), level: level, chapter: i, anchor: a})
		}
	}
	if b, err := l.read(ncx); err == nil {
		var x struct {
			Points []navPoint `xml:"navMap>navPoint"`
		}
		if decodeXML(b, &x) == nil {
			var walk func([]navPoint, int)
			walk = func(ps []navPoint, n int) {
				for _, p := range ps {
					add(ncx, p.Title, p.Link.Src, n)
					walk(p.Children, n+1)
				}
			}
			walk(x.Points, 0)
		}
	}
	if len(l.rawToc) > 0 {
		return
	}
	if b, err := l.read(nav); err == nil {
		root, err := html.Parse(bytes.NewReader(b))
		if err != nil {
			return
		}
		var walk func(*html.Node, int, bool)
		walk = func(n *html.Node, level int, within bool) {
			if n.Type == html.ElementNode {
				switch n.Data {
				case "nav":
					within = !strings.Contains(attr(n, "epub:type"), "page-list") && !strings.Contains(attr(n, "epub:type"), "landmarks")
				case "ol":
					level++
				case "a":
					if within {
						add(nav, textOf(n), attr(n, "href"), max(level-1, 0))
					}
				}
			}
			for e := n.FirstChild; e != nil; e = e.NextSibling {
				walk(e, level, within)
			}
		}
		walk(root, 0, false)
	}
}

func attr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name || a.Namespace+":"+a.Key == name {
			return a.Val
		}
	}
	return ""
}

func textOf(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var s strings.Builder
	for e := n.FirstChild; e != nil; e = e.NextSibling {
		s.WriteString(textOf(e))
	}
	return s.String()
}

// --- CSS: only what changes reading.

type props struct {
	italic, bold     int8 // -1 no, 0 inherited, 1 yes
	align            string
	indent           int8
	cache, pageBreak bool
	superscript      bool
}

type cssRule struct {
	tag, class string
	p          props
}

var (
	reComment  = regexp.MustCompile(`(?s)/\*.*?\*/`)
	reRule     = regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`)
	reSelector = regexp.MustCompile(`^([a-zA-Z][\w-]*)?(?:\.([\w-]+))?$`)
	reRoman    = regexp.MustCompile(`^(?:M{0,3}(?:CM|CD|D?C{0,3})(?:XC|XL|L?X{0,3})(?:IX|IV|V?I{0,3}))\.?$`)
)

func parseProps(s string) (p props) {
	for _, d := range strings.Split(s, ";") {
		n, v, _ := strings.Cut(d, ":")
		n, v = strings.ToLower(strings.TrimSpace(n)), strings.ToLower(strings.TrimSpace(strings.Replace(v, "!important", "", 1)))
		switch n {
		case "font-style":
			p.italic = map[bool]int8{true: 1, false: -1}[v == "italic" || v == "oblique"]
		case "font-weight":
			w, _ := strconv.Atoi(v)
			p.bold = map[bool]int8{true: 1, false: -1}[v == "bold" || v == "bolder" || w >= 600]
		case "text-align":
			p.align = v
		case "text-indent":
			f, _ := strconv.ParseFloat(strings.TrimRight(v, "abcdefghijklmnopqrstuvwxyz%"), 64)
			p.indent = map[bool]int8{true: 1, false: -1}[f > 0]
		case "display":
			p.cache = v == "none"
		case "vertical-align":
			p.superscript = v == "super"
		case "page-break-before", "break-before":
			p.pageBreak = v == "always" || v == "page" || v == "left" || v == "right"
		}
	}
	return p
}

func parseCSS(s string) (rs []cssRule) {
	for _, m := range reRule.FindAllStringSubmatch(reComment.ReplaceAllString(s, ""), -1) {
		p := parseProps(m[2])
		if p == (props{}) {
			continue
		}
		for _, sel := range strings.Split(m[1], ",") {
			if x := reSelector.FindStringSubmatch(strings.TrimSpace(sel)); x != nil && x[0] != "" {
				rs = append(rs, cssRule{strings.ToLower(x[1]), x[2], p})
			}
		}
	}
	return rs
}

func (p *props) merge(q props) {
	if q.italic != 0 {
		p.italic = q.italic
	}
	if q.bold != 0 {
		p.bold = q.bold
	}
	if q.align != "" {
		p.align = q.align
	}
	if q.indent != 0 {
		p.indent = q.indent
	}
	p.cache, p.pageBreak, p.superscript = p.cache || q.cache, p.pageBreak || q.pageBreak, p.superscript || q.superscript
}

// --- Reading a chapter

type chapterReader struct {
	l         *Book
	name      string
	rules     []cssRule
	blocks    []Block
	current   *Block
	anchors   []string
	pos       int
	space     bool // a blank is waiting to be written
	pageBreak bool
	all       bool // even hidden text: some footnotes are
}

type inherited struct {
	style  style
	align  string
	indent int8
	quoted int
	level  int
	pre    bool
	link   string
}

var blockTags = map[string]bool{"p": true, "div": true, "section": true, "article": true, "blockquote": true, "li": true, "ul": true, "ol": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "table": true, "tr": true, "td": true, "th": true, "dl": true, "dt": true, "dd": true,
	"figure": true, "figcaption": true, "header": true, "footer": true, "aside": true, "main": true, "pre": true, "center": true, "body": true, "nav": true, "address": true}

// chapter reads a file of the spine. bookmark is a node path from the Kobo software ("/1/4/174/2") to mark with an anchor.
func (l *Book) chapter(i int, bookmark string) ([]Block, error) {
	return l.readText(l.spine[i], bookmark, false)
}

func (l *Book) readText(name, bookmark string, all bool) ([]Block, error) {
	b, err := l.read(name)
	if err != nil {
		return nil, err
	}
	b = norm.NFC.Bytes(safeUTF8(b))
	// self-closed <title/> or <script/> would swallow the whole chapter in an HTML parser.
	b = reSelfClosed.ReplaceAll(b, []byte("<$1$2></$1>"))
	root, err := html.Parse(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if bookmark != "" {
		markPath(root, bookmark)
	}
	x := &chapterReader{l: l, name: name, all: all}
	x.visit(root, inherited{})
	x.finish()
	return x.blocks, nil
}

const bookmarkAnchor = "\x00repere"

// markPath follows the even indexes (elements) of the path; odd ones designate text inside the element reached.
func markPath(root *html.Node, path string) {
	n := root.FirstChild
	for n != nil && n.Type != html.ElementNode {
		n = n.NextSibling
	}
	for i, m := range strings.Split(strings.Trim(path, "/"), "/") {
		k, _ := strconv.Atoi(m)
		if i == 0 {
			continue
		}
		if k%2 == 1 || n == nil {
			break
		}
		e := n.FirstChild
		for ; e != nil; e = e.NextSibling {
			if e.Type == html.ElementNode {
				if k -= 2; k <= 0 {
					break
				}
			}
		}
		if e == nil {
			break
		}
		n = e
	}
	if n != nil {
		n.Attr = append([]html.Attribute{{Key: "id", Val: bookmarkAnchor}}, n.Attr...)
	}
}

var reSelfClosed = regexp.MustCompile(`<(title|script|style|a|i|b|em|strong|span|p|div|sup|sub|td|h[1-6])\b([^<>]*)/>`)

func (x *chapterReader) sheet(name string) []cssRule {
	if r, ok := x.l.css.Load(name); ok {
		return r.([]cssRule)
	}
	b, err := x.l.read(name)
	if err != nil {
		return nil
	}
	r := parseCSS(string(b))
	x.l.css.Store(name, r)
	return r
}

func (x *chapterReader) finish() {
	b := x.current
	x.current, x.space = nil, false
	if b == nil {
		return
	}
	if n := len(b.runs); n > 0 { // trailing blank
		t := strings.TrimRight(b.runs[n-1].text, " ")
		x.pos -= utf8.RuneCountInString(b.runs[n-1].text) - utf8.RuneCountInString(t)
		b.runs[n-1].text = t
	}
	noBreakSpaces(b)
	s := strings.TrimFunc(b.text(), func(r rune) bool { return unicode.IsSpace(r) || r == '\u00a0' })
	if s == "" {
		x.pos = b.start
		x.anchors = append(b.anchors, x.anchors...)
		if len(x.blocks) > 0 && b.kind == paragraph && len(b.runs) > 0 {
			x.breathe()
		}
		return
	}
	if b.kind == paragraph && (reRoman.MatchString(s)) && len(b.runs) == 1 && len(s) < 9 {
		b.kind, b.level, b.align = title, 3, center
	}
	x.pos++ // one position separates two blocks
	x.blocks = append(x.blocks, *b)
}

// noBreakSpaces applies French typography: no guillemet or double punctuation is left alone at the end of a line.
func noBreakSpaces(b *Block) {
	var before rune
	for i := range b.runs {
		m := &b.runs[i]
		if !strings.ContainsAny(m.text, "»«;:!?%–—") && before != '«' {
			before, _ = utf8.DecodeLastRuneInString(m.text)
			continue
		}
		r := []rune(m.text)
		for k, x := range r {
			if x == ' ' {
				var following rune
				if k+1 < len(r) {
					following = r[k+1]
				}
				p := before
				if k > 0 {
					p = r[k-1]
				}
				if p == '«' || following == '»' || following == ':' || following == '%' {
					r[k] = '\u00a0'
				} else if following == ';' || following == '!' || following == '?' {
					r[k] = '\u202f'
				} else if (p == '–' || p == '—') && k <= 1 && i == 0 { // dialogue dash
					r[k] = '\u00a0'
				}
			}
		}
		m.text, before = string(r), r[len(r)-1]
	}
}

// breathe: an empty paragraph marks a pause before the next one.
func (x *chapterReader) breathe() { x.blocks[len(x.blocks)-1].breath = true }

func (x *chapterReader) open(c inherited) *Block {
	if x.current == nil {
		b := &Block{start: x.pos, quoted: c.quoted, indent: true, anchors: x.anchors, pageBreak: x.pageBreak}
		x.anchors, x.pageBreak = nil, false
		switch c.align {
		case "center":
			b.align, b.indent = center, false
		case "right", "end":
			b.align, b.indent = right, false
		case "left":
			if c.indent < 0 {
				b.align = left
			}
		}
		if c.indent < 0 {
			b.indent = false
		}
		if c.level > 0 {
			b.kind, b.level, b.indent = title, c.level, false
			if b.align == justified {
				b.align = center
			}
		}
		if c.pre {
			b.align, b.indent = left, false
		}
		x.current = b
	}
	return x.current
}

func (x *chapterReader) write(s string, c inherited) {
	var t strings.Builder
	b := x.current
	empty := b == nil || len(b.runs) == 0
	for _, r := range s {
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' || r == '\f' {
			x.space = true
			continue
		}
		if invisible(r) {
			continue
		}
		if x.space && !(empty && t.Len() == 0) {
			t.WriteByte(' ')
		}
		x.space = false
		t.WriteRune(r)
	}
	if t.Len() == 0 {
		return
	}
	b = x.open(c)
	m := t.String()
	x.pos += utf8.RuneCountInString(m)
	if n := len(b.runs); n > 0 && b.runs[n-1].style == c.style && b.runs[n-1].link == c.link {
		b.runs[n-1].text += m
	} else {
		b.runs = append(b.runs, textRun{m, c.style, c.link})
	}
}

func (x *chapterReader) visit(n *html.Node, c inherited) {
	switch n.Type {
	case html.TextNode:
		if c.pre {
			for i, li := range strings.Split(n.Data, "\n") {
				if i > 0 {
					x.finish()
				}
				x.write(li, c)
			}
			return
		}
		x.write(n.Data, c)
		return
	case html.ElementNode:
	default:
		for e := n.FirstChild; e != nil; e = e.NextSibling {
			x.visit(e, c)
		}
		return
	}
	switch n.Data {
	case "script", "title", "noscript", "template", "iframe", "audio", "video", "math":
		return
	case "style":
		x.rules = append(x.rules, parseCSS(textOf(n))...)
		return
	case "link":
		if strings.Contains(attr(n, "rel"), "stylesheet") {
			f, _ := resolve(x.name, attr(n, "href"))
			x.rules = append(x.rules, x.sheet(f)...)
		}
		return
	}
	var p props
	classes := strings.Fields(attr(n, "class"))
	for pass := 0; pass < 2; pass++ { // tags first, then classes
		for _, r := range x.rules {
			if (r.class != "") != (pass == 1) || (r.tag != "" && r.tag != n.Data) {
				continue
			}
			ok := r.class == ""
			for _, k := range classes {
				ok = ok || k == r.class
			}
			if ok {
				p.merge(r.p)
			}
		}
	}
	p.merge(parseProps(attr(n, "style")))
	if p.align == "" {
		p.align = strings.ToLower(attr(n, "align"))
	}
	if p.cache && !x.all {
		return
	}
	block := blockTags[n.Data]
	if block {
		x.finish()
	}
	x.pageBreak = x.pageBreak || p.pageBreak
	if id := attr(n, "id"); id != "" {
		x.anchor(id)
	}
	if n.Data == "a" {
		if name := attr(n, "name"); name != "" {
			x.anchor(name)
		}
		// A footnote mark is short and follows text; at the start of a paragraph, it is the note itself linking back to its mark.
		if h := attr(n, "href"); strings.Contains(h, "#") && !strings.Contains(h, "://") && x.current != nil && len(x.current.runs) > 0 {
			if attr(n, "epub:type") == "noteref" || reNoteRef.MatchString(strings.TrimSpace(textOf(n))) {
				f, anchor := resolve(x.name, h)
				c.link = f + "#" + anchor
			}
		}
	}
	switch n.Data {
	case "br":
		if x.current != nil {
			next := *x.current
			x.finish()
			c.indent = -1
			if k := n.NextSibling; k != nil {
				b := x.open(c)
				b.indent, b.kind, b.level, b.align = false, next.kind, next.level, next.align
				if b.align == justified {
					b.align = left
				}
			}
		}
		return
	case "hr":
		x.blocks = append(x.blocks, Block{kind: separator, start: x.pos})
		x.pos++
		return
	case "img", "image":
		src := attr(n, "src")
		if src == "" {
			src = attr(n, "href")
		}
		if src == "" {
			src = attr(n, "xlink:href")
		}
		if src != "" && !strings.HasPrefix(src, "data:") {
			x.finish()
			f, _ := resolve(x.name, src)
			x.blocks = append(x.blocks, Block{kind: figure, image: f, start: x.pos, anchors: x.anchors, pageBreak: x.pageBreak})
			x.anchors, x.pageBreak = nil, false
			x.pos++
		}
		return
	case "i", "em", "cite", "dfn", "var":
		c.style |= italic
	case "b", "strong":
		c.style |= bold
	case "sup":
		c.style |= superscript
	case "td", "th":
		c.indent, c.align = -1, "left"
	case "blockquote", "dd":
		c.quoted++
	case "pre":
		c.pre = true
	case "center":
		c.align = "center"
	case "h1", "h2", "h3", "h4", "h5", "h6":
		c.level = int(n.Data[1] - '0')
	}
	if p.italic > 0 {
		c.style |= italic
	} else if p.italic < 0 {
		c.style &^= italic
	}
	if p.bold > 0 {
		c.style |= bold
	} else if p.bold < 0 {
		c.style &^= bold
	}
	if p.superscript {
		c.style |= superscript
	}
	if p.align != "" {
		c.align = p.align
	}
	if p.indent != 0 {
		c.indent = p.indent
	}
	if n.Data == "li" {
		c.indent = -1
		x.write("• ", c)
		x.space = true
	}
	for e := n.FirstChild; e != nil; e = e.NextSibling {
		x.visit(e, c)
	}
	if block {
		x.finish()
	}
	if n.Data == "tr" && len(x.blocks) > 0 {
		x.breathe()
	}
}

var reDigits = regexp.MustCompile(`^\d+$`)
var reNoteRef = regexp.MustCompile(`^[\[(]?(?:\d{1,4}|[*†‡]{1,4}|[ivxlc]{1,6}|[a-zA-Z])[\])]?$`)
var reNoteNumber = regexp.MustCompile(`^[\s\[(↑↩^]*(?:\d{1,4}|[*†‡]{1,4}|[ivxlc]{1,6}|[a-zA-Z])\s*[\])]?\s*[.:–—-]?[\s\x{a0}\x{202f}]+`)

// footnote finds the text a mark designates, without its number.
func (l *Book) footnote(link, ref string) []Block {
	ref = strings.Trim(ref, "[]()")
	name, anchor, _ := strings.Cut(link, "#")
	for _, all := range []bool{false, true} {
		bs, err := l.readText(name, "", all)
		if err != nil {
			return nil
		}
		for i := range bs {
			if !slices.Contains(bs[i].anchors, anchor) {
				continue
			}
			var r []Block
			n := 0
			for k := i; k < len(bs) && n < 4000; k++ { // the note goes on until the next one
				b := &bs[k]
				if k > i && (len(b.anchors) > 0 && n > 5 || b.kind != paragraph) || b.kind == figure {
					break
				}
				if len(b.runs) == 0 {
					continue
				}
				n += utf8.RuneCountInString(b.text())
				r = append(r, Block{runs: slices.Clone(b.runs), align: left, note: true})
				for i := range r[len(r)-1].runs {
					r[len(r)-1].runs[i].link = ""
				}
			}
			// The number is already the one that was tapped.
			for len(r) > 0 {
				m := r[0].runs
				for len(m) > 0 && (reNoteRef.MatchString(strings.Trim(m[0].text, " .\u00a0↑↩")) || strings.Trim(m[0].text, " .\u00a0↑↩[]()") == "") {
					m = m[1:]
				}
				if len(m) > 0 && len(m) == len(r[0].runs) {
					before := m[0].text
					if m[0].text = reNoteNumber.ReplaceAllString(before, ""); m[0].text == before && reDigits.MatchString(ref) {
						m[0].text = strings.TrimPrefix(before, ref) // "15Michael Young"
					}
				}
				if len(m) > 0 {
					m[0].text = strings.TrimLeft(m[0].text, " .:\u00a0")
					r[0].runs = m
					break
				}
				r = r[1:]
			}
			if len(r) > 0 {
				return r
			}
		}
	}
	return nil
}

func (x *chapterReader) anchor(id string) {
	if x.current != nil {
		x.current.anchors = append(x.current.anchors, id)
	} else {
		x.anchors = append(x.anchors, id)
	}
}

func (l *Book) readImage(name string) (image.Image, error) {
	b, err := l.read(name)
	if err != nil {
		return nil, err
	}
	return decodeImage(b)
}

func decodeImage(b []byte) (image.Image, error) {
	c, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if c.Width*c.Height > 40_000_000 {
		return nil, errors.New("image too large")
	}
	im, _, err := image.Decode(bytes.NewReader(b))
	return im, err
}

// imageSize only reads the image header.
func (l *Book) imageSize(name string) image.Point {
	if p, ok := l.dims.Load(name); ok {
		return p.(image.Point)
	}
	var p image.Point
	if f := l.files[name]; f != nil {
		if r, err := f.Open(); err == nil {
			if c, _, err := image.DecodeConfig(r); err == nil {
				p = image.Pt(c.Width, c.Height)
			}
			r.Close()
		}
	}
	l.dims.Store(name, p)
	return p
}
