package main

import (
	"fmt"
	"image"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// --- Obsidian Markdown to the blocks of the layout engine

var (
	reTitleMd   = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*$`)
	reBulletMd  = regexp.MustCompile(`^([ \t]*)([-*+]|\d{1,3}[.)])\s+(?:\[(.)\]\s+)?(.*)$`)
	reRuleMd    = regexp.MustCompile(`^\s*(?:-{3,}|\*{3,}|_{3,})\s*$`)
	reTableMd   = regexp.MustCompile(`^\s*\|?[\s:|-]*-{2,}[\s:|-]*$`)
	reNoteRefMd = regexp.MustCompile(`^\[\^([^\]]+)\]`)
	reNoteMd    = regexp.MustCompile(`^\[\^([^\]]+)\]:\s*(.*)$`)
	reQuoteLine = regexp.MustCompile(`^\s*>\s?`)
	reCallout   = regexp.MustCompile(`^\[!\w+\][+-]?\s*`)
	reTagMd     = regexp.MustCompile(`^</?[a-zA-Z][^<>\n]*>`)
	reLinkMd    = regexp.MustCompile(`^\[([^\[\]]*)\]\(([^()\s]*(?:\([^()]*\)[^()\s]*)*)(?:\s+"[^"]*")?\)`)
	reFooterMd  = regexp.MustCompile(`^(?:#[^\s#]+|\d{1,2}[-/.]\d{1,2}[-/.]\d{2,4}|\[\[[^\]]*\]\]|[\s·,|•-]+)+$`)
	reVideoMd   = regexp.MustCompile(`(?i)\.(?:mp[34]|mov|webm|m4a|wav|pdf)$`)
)

// inline reads bold, italic, highlights and links. target gives the note meant by a [[link]], or nothing.
func inline(s string, target func(string) string) (r []textRun) {
	var st style
	var t strings.Builder
	flush := func() {
		if t.Len() > 0 {
			r = append(r, textRun{text: t.String(), style: st})
			t.Reset()
		}
	}
	openReading := map[string]style{}
	flip := func(d string, b style) {
		flush()
		if openReading[d] != 0 {
			delete(openReading, d)
			st &^= b
		} else {
			openReading[d] = b
			st |= b
		}
	}
	var before rune = ' '
	for len(s) > 0 {
		switch {
		case s[0] == '\\' && len(s) > 1 && strings.IndexByte("\\`*_{}[]()#+-.!|~=<>\"'$", s[1]) >= 0:
			t.WriteByte(s[1])
			before, s = rune(s[1]), s[2:]
			continue
		case strings.HasPrefix(s, "![["):
			if i := strings.Index(s, "]]"); i > 0 {
				c, _, _ := strings.Cut(s[3:i], "|")
				s = s[i+2:]
				if v := target(c); v != "" {
					flush()
					r = append(r, textRun{noteName(v), st, v})
				} else {
					t.WriteString("(" + map[bool]string{true: "image", false: "fichier"}[!reVideoMd.MatchString(c)] + ")")
				}
				continue
			}
		case strings.HasPrefix(s, "[["):
			if i := strings.Index(s, "]]"); i > 0 {
				c, alias, ok := strings.Cut(s[2:i], "|")
				if !ok {
					alias, _, _ = strings.Cut(c, "#")
					if alias == "" {
						alias = strings.TrimPrefix(c, "#")
					}
				}
				flush()
				r = append(r, textRun{norm.NFC.String(alias), st, target(c)})
				s = s[i+2:]
				continue
			}
		case strings.HasPrefix(s, "[^"):
			if m := reNoteRefMd.FindStringSubmatch(s); m != nil {
				flush()
				r = append(r, textRun{text: m[1], style: st | superscript})
				s = s[len(m[0]):]
				continue
			}
		case s[0] == '[' || strings.HasPrefix(s, "!["):
			if m := reLinkMd.FindStringSubmatch(strings.TrimPrefix(s, "!")); m != nil {
				if s[0] == '!' {
					t.WriteString("(image)")
					s = s[1+len(m[0]):]
				} else {
					s = m[1] + s[len(m[0]):] // the text of the link can itself be bold
				}
				continue
			}
		case s[0] == '<':
			if m := reTagMd.FindString(s); m != "" {
				if strings.HasPrefix(m, "<br") {
					t.WriteByte(' ')
				}
				s = s[len(m):]
				continue
			}
		case s[0] == '`':
			n := len(s) - len(strings.TrimLeft(s, "`"))
			if i := strings.Index(s[n:], s[:n]); i > 0 {
				t.WriteString(s[n : n+i])
				s = s[2*n+i:]
				before = 'x'
				continue
			}
		case strings.HasPrefix(s, "%%"):
			if i := strings.Index(s[2:], "%%"); i >= 0 {
				s = s[i+4:]
				continue
			}
		case strings.HasPrefix(s, "~~"):
			s = s[2:]
			continue
		}
		pris := false
		for _, d := range []struct {
			d string
			b style
		}{{"**", bold}, {"__", bold}, {"==", bold}, {"*", italic}, {"_", italic}} {
			q, ok := strings.CutPrefix(s, d.d)
			if !ok {
				continue
			}
			following := ' '
			for _, x := range q {
				following = x
				break
			}
			word := func(x rune) bool { return unicode.IsLetter(x) || unicode.IsDigit(x) }
			if openReading[d.d] != 0 {
				if unicode.IsSpace(before) && !unicode.IsSpace(following) || d.d[0] == '_' && word(following) {
					continue
				}
			} else if unicode.IsSpace(following) || !strings.Contains(q, d.d) || d.d[0] == '_' && word(before) {
				continue
			}
			flip(d.d, d.b)
			s, pris = q, true
			break
		}
		if pris {
			continue
		}
		x, n := utf8.DecodeRuneInString(s)
		t.WriteRune(x)
		before, s = x, s[n:]
	}
	flush()
	return r
}

func raw(ms []textRun) string {
	b := Block{runs: ms}
	return b.text()
}

// A line that is only an image or a video cannot be corrected here.
var reOnlyFile = regexp.MustCompile(`^\s*!\[(\[[^\]]*\]\]|[^\]]*\]\([^)]*\))\s*$`)

// markdown turns a note into blocks. Its footer (tags, date, links) is not repeated: links are at the bottom, under "Notes liées".
func markdown(s string, target func(string) string) (bs []Block) {
	s = norm.NFC.String(strings.ReplaceAll(s, "\r\n", "\n"))
	skipped := 0
	if r, ok := strings.CutPrefix(s, "---\n"); ok { // properties
		if i := strings.Index(r, "\n---"); i >= 0 {
			skipped = 1 + strings.Count(r[:i+4], "\n")
			s = r[i+4:]
		}
	}
	ls := strings.Split(s, "\n")
	nums := make([]int, len(ls))
	for i := range nums {
		nums[i] = skipped + i + 1
	}
	footer := len(ls)
	for i := len(ls) - 1; i >= 0; i-- {
		if reRuleMd.MatchString(ls[i]) {
			footer = i
			break
		}
	}
	var next []string
	var numberRun []int
	if footer < len(ls) {
		for i, l := range ls[footer+1:] {
			if l = strings.TrimSpace(l); l != "" && !reFooterMd.MatchString(l) {
				next, numberRun = append(next, l), append(numberRun, nums[footer+1+i])
			}
		}
		ls, nums = ls[:footer], nums[:footer]
		if len(next) > 0 {
			ls, nums = append(append(ls, "---"), next...), append(append(nums, 0), numberRun...)
		}
	}
	last := func() *Block {
		if len(bs) == 0 {
			return nil
		}
		return &bs[len(bs)-1]
	}
	src := 0 // original line; 0 for what cannot be corrected here: tables, code, images
	put := func(b Block, t string) {
		b.note, b.align, b.src = true, left, src
		if reOnlyFile.MatchString(t) {
			b.src = 0
		}
		b.runs = append(b.runs, inline(strings.TrimSpace(t), target)...)
		if strings.TrimSpace(raw(b.runs)) != "" {
			bs = append(bs, b)
		}
	}
	for i := 0; i < len(ls); i++ {
		src = nums[i]
		l := strings.TrimRight(ls[i], " \t")
		t := strings.TrimSpace(l)
		quoted := 0
		for reQuoteLine.MatchString(l) {
			l = reQuoteLine.ReplaceAllString(l, "")
			quoted++
		}
		if quoted > 0 {
			t = strings.TrimSpace(l)
			if m := reCallout.FindString(t); m != "" {
				if t = t[len(m):]; t != "" {
					t = "**" + t + "**"
				}
				l = t
			}
		}
		switch {
		case t == "":
			if b := last(); b != nil && b.kind == paragraph {
				b.breath = true
			}
		case strings.HasPrefix(t, "```") || strings.HasPrefix(t, "$$") && len(t) == 2:
			for i++; i < len(ls) && !strings.HasPrefix(strings.TrimSpace(ls[i]), t[:2]); i++ {
				if c := strings.TrimRight(ls[i], " \t"); c != "" {
					c = strings.ReplaceAll(strings.ReplaceAll(c, "\t", "    "), " ", "\u00a0")
					bs = append(bs, Block{note: true, align: left, runs: []textRun{{text: c}}})
				}
			}
			if b := last(); b != nil {
				b.breath = true
			}
		case reTitleMd.MatchString(l):
			m := reTitleMd.FindStringSubmatch(l)
			put(Block{kind: title, level: 4}, strings.NewReplacer("**", "", "==", "").Replace(m[2]))
		case reRuleMd.MatchString(l):
			bs = append(bs, Block{kind: separator, note: true})
		case reNoteMd.MatchString(l):
			m := reNoteMd.FindStringSubmatch(l)
			put(Block{chipOn: m[1]}, m[2])
		case strings.Contains(l, "|") && i+1 < len(ls) && strings.Contains(ls[i+1], "|") && reTableMd.MatchString(ls[i+1]):
			heads := cells(l)
			src = 0
			for i += 2; i < len(ls) && strings.Contains(ls[i], "|"); i++ {
				for k, c := range cells(ls[i]) {
					if c == "" {
						continue
					}
					switch {
					case k == 0:
						c = "**" + strings.Trim(c, "*") + "**"
					case k < len(heads) && heads[k] != "":
						c = "*" + strings.Trim(heads[k], "*") + " :* " + c
					}
					put(Block{}, c)
				}
				if b := last(); b != nil {
					b.breath = true
				}
			}
			i--
		case reBulletMd.MatchString(l):
			m := reBulletMd.FindStringSubmatch(l)
			p := "•"
			if m[3] != "" {
				p = "☑"
				if m[3] == " " {
					p = "☐"
				}
			} else if m[2][0] >= '0' && m[2][0] <= '9' {
				p = m[2]
			}
			n := len(strings.ReplaceAll(m[1], "\t", "  ")) / 2
			put(Block{chipOn: p, listLevel: min(n, 4), quoted: quoted}, m[4])
		default:
			put(Block{quoted: quoted, listLevel: indentWidth(l)}, t)
		}
	}
	pos := 0
	for i := range bs { // positions, needed for page layout
		bs[i].start = pos
		pos += len([]rune(bs[i].text())) + 1
	}
	for len(bs) > 0 && bs[len(bs)-1].kind == separator {
		bs = bs[:len(bs)-1]
	}
	return bs
}

// indentWidth: a line that starts with a tab, like the page under a quote.
func indentWidth(l string) int {
	if strings.HasPrefix(l, "\t") || strings.HasPrefix(l, "    ") {
		return 1
	}
	return 0
}

func cells(l string) []string {
	const bar = "\x00"
	l = strings.ReplaceAll(strings.TrimSpace(l), `\|`, bar)
	c := strings.Split(strings.TrimSuffix(strings.TrimPrefix(l, "|"), "|"), "|")
	for i := range c {
		c[i] = strings.TrimSpace(strings.ReplaceAll(c[i], bar, "|"))
	}
	return c
}

// --- Drawing

// noteFonts: the reading fonts, with the margins of the menus.
func (a *App) noteFonts() *fontSet {
	if a.noteSet == nil || a.noteSet.Text != a.b.state.Text {
		j := newFontSet(a.b.state.Text)
		j.margin, j.top = u(margin), u(top)+u(2)
		j.lines = (u(530) - j.top) / j.height
		a.noteSet = j
	}
	return a.noteSet
}

// drawLines puts lines shifted by dy; links are underlined and open their note.
func (a *App) drawLines(j *fontSet, ls []line, dy int) {
	for i := range ls {
		li := &ls[i]
		y := li.base + dy
		g := a.t.ink
		if li.gray {
			g = a.t.average
		}
		for n := range li.frags {
			f := &li.frags[n]
			if f.t == "☐" || f.t == "☑" {
				c := j.height * 9 / 20
				r := image.Rect(int(f.x), y-c+u(1), int(f.x)+c, y+u(1))
				a.t.frame(r, max(2, u(1)), a.t.ink)
				if f.t == "☑" {
					a.t.fill(r.Inset(u(2.6)), a.t.ink)
				}
				continue
			}
			a.t.write(f.p, f.x, y+f.top, f.t, g)
			if f.link == "" || n > 0 && li.frags[n-1].link == f.link {
				continue
			}
			k := n
			for k+1 < len(li.frags) && li.frags[k+1].link == f.link {
				k++
			}
			x1 := li.frags[k].x + li.frags[k].l
			a.t.fill(image.Rect(int(f.x), y+u(3.4), int(x1), y+u(3.4)+max(1, u(0.7))), a.t.ink)
			a.zones = append(a.zones, zone{r: image.Rect(int(f.x)-u(8), y-j.height*3/4, int(x1)+u(8), y+j.height*2/5), tap: func() { a.openNote(f.link) }})
		}
	}
}

// --- Notes tab: the folders of the vault

func (a *App) notes() Screen {
	c := a.vault
	c.load()
	return &List{tab: tabNotes, notes: true, h: 55.5, plus: func() { a.writeNote("") }, source: func() []row { return a.folderRows("") },
		empty: func() string {
			if c.done != nil {
				return "Réception de tes notes"
			}
			return c.summary()
		}}
}

func (a *App) folderRows(d string) (r []row) {
	ds, ns := a.vault.contents(d)
	for _, x := range ds {
		r = append(r, row{noCover: true, title: folderName(x), value: elsewhere, tap: func() {
			a.open(&List{tab: tabNotes, notes: true, back: true, h: 55.5, plus: func() { a.writeNote(x) }, source: func() []row { return a.folderRows(x) }})
		}})
	}
	for _, x := range ns {
		r = append(r, row{noCover: true, title: noteName(x), tap: func() { a.openNote(x) }})
	}
	return r
}

// openNotes shows what is already there, and checks for changes if the last time was a while ago.
func (a *App) openNotes() {
	a.stack = []Screen{a.notes()}
	c := a.vault
	if time.Since(time.Unix(c.d.Seen, 0)) > 10*time.Minute && c.due() {
		a.sync()
	}
	a.show(menus)
}

// --- A note

type NotePage struct {
	path   string
	j      *fontSet
	source *Note
	raw    []string // original lines
	blocks []Block
	end    bool // show the last page of text
	pages  []Page
	linked []string
	bottom []linkedBand // one per page, empty if it only has text
	n      int
}

// linkedBand: which linked notes a page shows, and from which height.
type linkedBand struct {
	de, a int
	y     float64
}

const linkedRow = 46.0

func (a *App) openNote(p string) {
	if a.vault.views[p] != nil {
		a.open(&NotePage{path: p})
	}
}

func (e *NotePage) compose(a *App) {
	n := a.vault.views[e.path]
	if n == nil { // deleted since
		n = &Note{}
	}
	e.j, e.source = a.noteFonts(), n
	bs := append([]Block{{kind: title, level: 3, align: left, note: true, breath: true, runs: []textRun{{text: noteName(e.path)}}}}, markdown(n.Text, a.vault.target)...)
	e.blocks, e.raw = bs, strings.Split(n.Text, "\n")
	e.pages = e.j.compose(bs, func(string) image.Point { return image.Point{} })
	e.linked = a.vault.linked(e.path)
	e.bottom = make([]linkedBand, len(e.pages))
	if e.end {
		e.n, e.end = len(e.pages)-1, false
	}
	if len(e.linked) == 0 {
		return
	}
	end := top
	d := &e.pages[len(e.pages)-1]
	if k := len(d.lines); k > 0 {
		end = float64(d.lines[k-1].base)*402/L + 14
	}
	const footer, head = 533.0, 24.0
	i := 0
	if isFree := int((footer - end - head) / linkedRow); isFree >= min(len(e.linked), 3) { // at the bottom of the last page
		i = min(isFree, len(e.linked))
		e.bottom[len(e.bottom)-1] = linkedBand{0, i, footer - linkedRow*float64(i)}
	}
	for perPage := 10; i < len(e.linked); i += perPage {
		e.pages = append(e.pages, Page{})
		e.bottom = append(e.bottom, linkedBand{i, min(i+perPage, len(e.linked)), top + head})
	}
}

func (e *NotePage) draw(a *App) {
	if e.source == nil || e.source != a.vault.views[e.path] || e.j != a.noteFonts() {
		e.compose(a)
	}
	a.page()
	e.n = clamp(e.n, 0, len(e.pages)-1)
	a.zone(0, 0, 402, 543, func() { e.swipe(a, 1) })
	a.zone(0, 0, 134, 543, func() { e.swipe(a, -1) })
	a.backArrow()
	a.folioOf(margin+width-37, e.n, len(e.pages), func() { e.swipe(a, 1) })
	a.plus(headerY, func() { e.add(a) })
	pg := &e.pages[e.n]
	for _, y := range pg.rules {
		a.t.fill(image.Rect(u(margin), y, u(margin)+u(40), y+2), a.t.average)
	}
	a.drawLines(e.j, pg.lines, 0)
	for i := range pg.lines {
		li := &pg.lines[i]
		if k := len(li.frags); k > 0 && li.src > 0 && (li.frags[k-1].t == "☐" || li.frags[k-1].t == "☑") {
			x := int(li.frags[k-1].x)
			a.zones = append(a.zones, zone{r: image.Rect(x-u(27), li.base-e.j.height, x+u(30), li.base+e.j.height/3), tap: func() { e.toggle(a, li.src) }})
		}
	}
	b := e.bottom[e.n]
	if b.a == b.de {
		return
	}
	a.txt(a.atk(13), margin, b.y-11, "Notes liées", a.t.average, 0)
	p := a.lit(17)
	for i, x := range e.linked[b.de:b.a] {
		y := b.y + linkedRow*float64(i)
		if i > 0 {
			a.rule(margin, y, width, 0.5, a.t.faint)
		}
		a.txt(p, margin, y+linkedRow/2, p.truncate(noteName(x), float32(u(width-20))), a.t.ink, 0)
		a.next(margin+width-2, y+linkedRow/2, a.t.ink)
		a.zone(0, y, 402, linkedRow, func() { a.openNote(x) })
	}
}

// held: a long press on a paragraph opens it in the keyboard.
func (e *NotePage) held(a *App, _, y int, end bool) {
	if end || e.n >= len(e.pages) {
		return
	}
	for _, li := range e.pages[e.n].lines {
		if li.src > 0 && y > li.base-e.j.height*3/4 && y <= li.base+e.j.height/4 {
			e.correct(a, li.src)
			return
		}
	}
}

func (e *NotePage) swipe(a *App, dir int) {
	if n := e.n + dir; n >= 0 && n < len(e.pages) {
		e.n = n
		a.show(page)
	}
}

// --- A word in all the passages and notes

type mention struct {
	block    Block
	subtitle string
	tap      func()
}

type Mentions struct {
	word   string
	l      []mention
	j      *fontSet
	lines  [][]line
	starts []int
	n      int
}

// fold: lowercase without accent, enough to compare two French words without a real decomposition.
func fold(r rune) rune {
	if r < 128 {
		if r >= 'A' && r <= 'Z' {
			r += 32
		}
		return r
	}
	switch r = unicode.ToLower(r); r {
	case 'à', 'â', 'ä', 'á', 'ã':
		return 'a'
	case 'é', 'è', 'ê', 'ë':
		return 'e'
	case 'î', 'ï', 'í':
		return 'i'
	case 'ô', 'ö', 'ó', 'õ':
		return 'o'
	case 'ù', 'û', 'ü', 'ú':
		return 'u'
	case 'ç':
		return 'c'
	case 'ñ':
		return 'n'
	}
	return r
}

func stem(m []rune) string {
	r := make([]rune, len(m))
	for i, x := range m {
		r[i] = fold(x)
	}
	if n := len(r); n > 3 && (r[n-1] == 's' || r[n-1] == 'x') { // singular and plural
		r = r[:n-1]
	}
	return string(r)
}

// findWord gives the position of the word in t, in characters, or -1.
func findWord(t []rune, rad string) (int, int) {
	letter := func(r rune) bool { return unicode.IsLetter(r) || r == '-' }
	first := []rune(rad)[0]
	for i := 0; i < len(t); i++ {
		if !letter(t[i]) {
			continue
		}
		k := i
		for k < len(t) && letter(t[k]) {
			k++
		}
		if fold(t[i]) == first && k-i <= len(rad)+1 && stem(t[i:k]) == rad {
			return i, k
		}
		i = k
	}
	return -1, -1
}

// excerpt keeps the sentence around the word, and makes the word bold.
func excerpt(t []rune, a, z int) []textRun {
	const variantsOf = 130
	d, f := 0, len(t)
	start, end := "", ""
	if a > variantsOf {
		d, start = a-variantsOf, "… "
		for i := a - 1; i > a-variantsOf; i-- {
			if strings.ContainsRune(".!?…\n", t[i]) && i+1 < len(t) && unicode.IsSpace(t[i+1]) {
				d, start = i+2, ""
				break
			}
		}
		for start != "" && d < a && !unicode.IsSpace(t[d-1]) {
			d++
		}
	}
	if f-z > variantsOf {
		f, end = z+variantsOf, " …"
		for i := z; i < z+variantsOf; i++ {
			if strings.ContainsRune(".!?\n", t[i]) && i > z+variantsOf/2 {
				f, end = i+1, ""
				break
			}
		}
		for end != "" && f > z && !unicode.IsSpace(t[f]) {
			f--
		}
	}
	clean := func(r []rune) string { return strings.ReplaceAll(string(r), "\n", " ") }
	return []textRun{{text: start + strings.TrimLeft(clean(t[d:a]), " ")}, {text: string(t[a:z]), style: bold}, {text: strings.TrimRight(clean(t[z:f]), " ") + end}}
}

// mentions looks for the word in highlighted passages, newest first, then in the notes. except: where we come from.
func (a *App) mentions(word string, except func(*Passage) bool) (r []mention) {
	rad := stem([]rune(word))
	if rad == "" {
		return nil
	}
	seen := map[string]bool{}
	ps := slices.Clone(a.b.passages)
	slices.SortStableFunc(ps, func(p, q *Passage) int { return int(clamp(float64(q.Date-p.Date), -1, 1)) })
	for _, p := range ps {
		t := []rune(p.clean())
		i, k := findWord(t, rad)
		if i < 0 || except(p) {
			continue
		}
		seen[letters(string(t[:min(len(t), 80)]))] = true
		title, _ := a.b.titleOf(p.Book)
		m := mention{block: Block{note: true, align: left, runs: excerpt(t, i, k)}, subtitle: title}
		if f := a.b.records[p.Book]; f != nil {
			m.tap = func() { a.readAt(f, p) }
		}
		r = append(r, m)
	}
	if !a.b.state.Notes {
		return r
	}
	c := a.vault
	c.load()
	var ns []mention
	for p, n := range c.views {
		for l := range strings.SplitSeq(n.Text, "\n") {
			if i, _ := findWord([]rune(l), rad); i < 0 {
				continue
			}
			bs := markdown(l, c.target)
			if len(bs) == 0 {
				continue
			}
			t := []rune(bs[0].text())
			i, k := findWord(t, rad)
			if s := strings.TrimLeft(string(t), "\"« "); i < 0 || seen[letters(string([]rune(s)[:min(len([]rune(s)), 80)]))] {
				continue // the quote is already there, taken from the book
			}
			ns = append(ns, mention{block: Block{note: true, align: left, runs: excerpt(t, i, k)}, subtitle: noteName(p), tap: func() { a.openNote(p) }})
			break
		}
	}
	slices.SortFunc(ns, func(x, y mention) int {
		return strings.Compare(strings.ToLower(x.subtitle), strings.ToLower(y.subtitle))
	})
	return append(r, ns...)
}

func (e *Mentions) draw(a *App) {
	a.page()
	j := a.noteFonts()
	spacing := float64(j.height) * 402 / L
	if e.j != j {
		e.j, e.lines, e.starts = j, nil, nil
		y := 999.0
		for i := range e.l {
			j.mu.Lock()
			ls := j.cut(&e.l[i].block)
			j.mu.Unlock()
			ls = ls[:min(len(ls), 9)]
			e.lines = append(e.lines, ls)
			h := spacing*float64(len(ls)) + 40
			if y+h > 535 {
				e.starts, y = append(e.starts, i), top
			}
			y += h
		}
	}
	e.n = clamp(e.n, 0, max(0, len(e.starts)-1))
	a.zone(0, 0, 402, 543, func() { e.swipe(a, 1) })
	a.backArrow()
	p := a.lit(20)
	a.txt(p, margin+18, headerY, p.truncate(e.word, float32(u(230))), a.t.ink, 0)
	if len(e.starts) == 0 {
		return
	}
	end := len(e.l)
	if e.n+1 < len(e.starts) {
		end = e.starts[e.n+1]
	}
	y := top
	for i := e.starts[e.n]; i < end; i++ {
		m, ls := &e.l[i], e.lines[i]
		h := spacing*float64(len(ls)) + 40
		if y > top {
			a.rule(margin, y, width, 0.5, a.t.faint)
		}
		for k := range ls {
			ls[k].base = int(float64(j.height) * (float64(k) + 0.72))
		}
		a.drawLines(j, ls, u(y+8))
		q := a.atk(13)
		a.txt(q, margin, y+8+spacing*float64(len(ls))+11, q.truncate(m.subtitle, float32(u(width))), a.t.average, 0)
		if m.tap != nil {
			a.zone(0, y, 402, h, m.tap)
		}
		y += h
	}
	a.folio(e.n, len(e.starts), func() { e.swipe(a, 1) })
}

func (e *Mentions) swipe(a *App, dir int) {
	if n := len(e.starts); n > 1 {
		e.n = (e.n + dir + n) % n
		a.show(page)
	}
}

// --- Dates

var longMonths = [...]string{"janvier", "février", "mars", "avril", "mai", "juin", "juillet", "août", "septembre", "octobre", "novembre", "décembre"}

func longDate(t time.Time, year bool) string {
	j := fmt.Sprint(t.Day())
	if t.Day() == 1 {
		j = "1er"
	}
	s := j + " " + longMonths[t.Month()-1]
	if year {
		s += fmt.Sprint(" ", t.Year())
	}
	return s
}

// period: "Du 3 au 27 décembre".
func period(start, end time.Time) string {
	year := start.Year() != end.Year() || end.Year() != time.Now().Year()
	switch {
	case start.IsZero():
		return "Fini le " + longDate(end, year && end.Year() != time.Now().Year())
	case start.Year() == end.Year() && start.YearDay() == end.YearDay():
		return "Le " + longDate(end, year)
	case start.Year() == end.Year() && start.Month() == end.Month():
		return "Du " + strings.Fields(longDate(start, false))[0] + " au " + longDate(end, year)
	}
	return "Du " + longDate(start, start.Year() != end.Year()) + " au " + longDate(end, year)
}
