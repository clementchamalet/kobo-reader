package main

import (
	"image"
	"math"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Text: the reading settings.
type Text struct {
	Font        int     `json:"police"`     // 0 Literata, 1 Atkinson Hyperlegible
	Size        float64 `json:"taille"`     // in design units; 15 = 9.5 pt
	LineSpacing float64 `json:"interligne"` // multiple of the size
	Margins     int     `json:"marges"`     // in millimeters
}

const halfPixel = 0.5 / 72 * 300 * 402 / L // in design units

var defaultText = Text{0, 19 * halfPixel, 1.5, 7}

// fontSet: the fonts needed for a given setting.
type fontSet struct {
	Text
	body   [4]*Font // regular, italic, bold, bold italic
	small  *Font
	titles *Font
	title2 *Font
	margin int
	top    int // first line
	height int // of a line
	lines  int
	space  float32
	hyphen float32
	words  map[wordKey]*measured
	mu     sync.Mutex
}

type wordKey struct {
	text  string
	style style
}

// measured word: cached, because a novel keeps reusing the same words.
type measured struct {
	l       float32
	hyphens []int // in bytes
	done    bool
}

const (
	textTop    = 26.0
	textBottom = 500.0
)

func newFontSet(t Text) *fontSet {
	j := &fontSet{Text: t, words: map[wordKey]*measured{}}
	px := t.Size * L / 402
	src := [4][]byte{ttfRegular, ttfItalic, ttfBold, ttfBoldItalic}
	if t.Font == 1 {
		src = [4][]byte{ttfInterface, ttfInterface, ttfInterface, ttfInterface}
	}
	for i, b := range src {
		if i > 0 && t.Font == 1 {
			j.body[i] = j.body[0]
		} else {
			j.body[i] = openFont(b, px)
		}
	}
	j.small = openFont(src[0], px*0.66)
	j.titles = openFont(ttfTitle, px*1.33)
	j.title2 = openFont(ttfTitle, px*1.12)
	j.margin = int(float64(t.Margins) * 300 / 25.4)
	j.height = int(px*t.LineSpacing + 0.5)
	j.top = u(textTop)
	j.lines = u(textBottom-textTop) / j.height
	j.space, j.hyphen = j.body[0].width(" "), j.body[0].width("-")
	return j
}

func (j *fontSet) font(s style) *Font {
	if s&superscript != 0 {
		return j.small
	}
	return j.body[s&3]
}

func (j *fontSet) measure(p *Font, t string, s style) *measured {
	k := wordKey{t, s}
	if m := j.words[k]; m != nil {
		return m
	}
	m := &measured{l: p.width(t)}
	j.words[k] = m
	return m
}

// fragment: a run of letters in the same style, placed on a line.
type fragment struct {
	x     float32
	l     float32
	t     string
	p     *Font
	top   int // vertical offset (superscripts)
	start int
	link  string
}

type line struct {
	base  int
	frags []fragment
	start int
	end   int
	src   int  // line of the note, to correct it
	gray  bool // task done
}

type thumbnail struct {
	r    image.Rectangle
	name string
}

// Page ready to draw. start and end are positions in the chapter.
type Page struct {
	lines  []line
	images []thumbnail
	rules  []int
	start  int
	end    int
}

// piece: the unit of line breaking. glued = no space before it (style change in the middle of a word).
type piece struct {
	t     string
	s     style
	p     *Font
	l     float32
	start int
	glued bool
	link  string
}

// compose lays a chapter out in pages.
func (j *fontSet) compose(blocks []Block, size func(string) image.Point) []Page {
	j.mu.Lock()
	defer j.mu.Unlock()
	top := j.top
	max := top + j.lines*j.height
	var pages []Page
	var cur Page
	y := top
	empty := func() bool { return len(cur.lines)+len(cur.images)+len(cur.rules) == 0 }
	turn := func(start int) {
		if !empty() {
			cur.end = start
			pages = append(pages, cur)
		}
		cur, y = Page{start: start}, top
	}
	for i := range blocks {
		b := &blocks[i]
		if b.pageBreak {
			turn(b.start)
		}
		switch b.kind {
		case separator:
			if y+j.height <= max && !empty() {
				cur.rules = append(cur.rules, y+j.height/2)
				y += j.height
			}
			continue
		case figure:
			t := size(b.image)
			if t.X < 24 || t.Y < 24 {
				continue
			}
			wide, maxTop := L-2*j.margin, j.lines*j.height
			e := math.Min(float64(wide)/float64(t.X), float64(maxTop)/float64(t.Y))
			e = math.Min(e, 2)
			w, h := int(float64(t.X)*e), int(float64(t.Y)*e)
			if y+h > max {
				turn(b.start)
			}
			cur.images = append(cur.images, thumbnail{image.Rect((L-w)/2, y, (L-w)/2+w, y+h), b.image})
			y += (h + j.height - 1) / j.height * j.height // the text falls back on the grid
			continue
		}
		lines := j.cut(b)
		h, before, after := j.height, 0, 0
		if b.kind == title {
			h, before, after = j.height, j.height, j.height
			if b.level <= 2 {
				h = j.height * 5 / 4
			}
			if i > 0 && blocks[i-1].kind == title {
				before = 0
			}
			if i+1 < len(blocks) && blocks[i+1].kind == title {
				after = j.height / 2
			}
			if b.note {
				before, after = j.height*3/4, j.height/4
			}
		}
		if empty() {
			before = 0
		}
		needed := before + len(lines)*h
		if b.kind == title { // a title never stays alone at the bottom of a page
			needed += after + 2*j.height
			if y+needed > max && !empty() {
				turn(b.start)
				before = 0
			}
		}
		y += before
		for k := range lines {
			remaining := len(lines) - k
			fits := (max - y) / h
			if fits < 1 || (b.kind == paragraph && len(lines) > 2 && !empty() &&
				(k == 0 && fits == 1 || remaining == 2 && fits == 1)) { // neither widow nor orphan
				turn(lines[k].start)
			}
			li := lines[k]
			li.base = y + int(float64(h)*0.5+float64(j.height)/j.LineSpacing*0.34)
			cur.lines = append(cur.lines, li)
			y += h
		}
		y += after
		if b.breath && y > top {
			if b.note {
				y += j.height / 2
			} else {
				y += j.height
			}
		}
		if b.kind == title && !b.note { // back on the line grid
			y = top + (y-top+j.height-1)/j.height*j.height
		}
	}
	end := 0
	if n := len(blocks); n > 0 {
		end = blocks[n-1].start + utf8.RuneCountInString(blocks[n-1].text()) + 1
	}
	if !empty() || len(pages) == 0 {
		cur.end = end
		pages = append(pages, cur)
	}
	pages[0].start = 0
	pages[len(pages)-1].end = end
	return pages
}

func (j *fontSet) pieces(b *Block) []piece {
	var res []piece
	pos := b.start
	glued := true
	for _, m := range b.runs {
		p := j.font(m.style)
		if b.kind == title && m.style&superscript == 0 {
			p = j.title2
			if b.level <= 3 {
				p = j.titles
			}
		}
		t := m.text
		for len(t) > 0 {
			if t[0] == ' ' {
				glued, t = false, t[1:]
				pos++
				continue
			}
			n := strings.IndexByte(t, ' ')
			if n < 0 {
				n = len(t)
			}
			word := t[:n]
			var l float32
			if b.kind == title {
				l = p.width(word)
			} else {
				l = j.measure(p, word, m.style).l
			}
			res = append(res, piece{word, m.style, p, l, pos, glued, m.link})
			pos += utf8.RuneCountInString(word)
			t, glued = t[n:], true
		}
	}
	return res
}

// splitWord looks for the longest left half that fits in room.
func (j *fontSet) splitWord(c piece, room float32) (int, float32) {
	m := j.measure(c.p, c.t, c.s)
	if !m.done {
		m.done = true
		from := 0
		for from < len(c.t) {
			r, n := utf8.DecodeRuneInString(c.t[from:])
			if !unicode.IsLetter(r) { // skip guillemets and apostrophes, and break after a hyphen
				from += n
				if (r == '-' || r == '—' || r == '–') && from > 2 && from < len(c.t)-2 {
					m.hyphens = append(m.hyphens, from)
				}
				continue
			}
			end := from
			for end < len(c.t) {
				r, n := utf8.DecodeRuneInString(c.t[end:])
				if !unicode.IsLetter(r) {
					break
				}
				end += n
			}
			for _, k := range hyphenFR.points(c.t[from:end]) {
				o := from
				for ; k > 0; k-- {
					_, n := utf8.DecodeRuneInString(c.t[o:])
					o += n
				}
				m.hyphens = append(m.hyphens, o)
			}
			from = end
		}
	}
	for i := len(m.hyphens) - 1; i >= 0; i-- {
		o := m.hyphens[i]
		l := c.p.width(c.t[:o])
		if !strings.HasSuffix(c.t[:o], "-") {
			l += j.hyphen
		}
		if l <= room {
			return o, l
		}
	}
	return 0, 0
}

func (j *fontSet) cut(b *Block) []line {
	ps := j.pieces(b)
	x0 := float32(j.margin) + float32(b.quoted)*float32(u(18))
	bulletX := x0 + float32(b.listLevel*u(18))
	x0 = bulletX
	if b.chipOn != "" {
		x0 += max(float32(u(18)), j.body[0].width(b.chipOn+" "))
	}
	rightX := float32(L-j.margin) - float32(b.quoted)*float32(u(18))
	esp := j.space
	if b.kind == title {
		esp *= 1.3
	}
	var res []line
	i := 0
	hyphenRun := 0
	for i < len(ps) {
		startX := x0
		if len(res) == 0 && b.indent {
			startX += float32(u(18))
		}
		room := rightX - startX
		var l float32
		k, blanks := i, 0
		var remaining *piece
		cutAt := false
		for k < len(ps) {
			// a word is a sequence of glued pieces
			end, lm := k+1, ps[k].l
			for end < len(ps) && ps[end].glued {
				lm += ps[end].l
				end++
			}
			e := esp
			if k == i {
				e = 0
			}
			// spaces can shrink by an eighth to keep one more word
			tight := float32(0)
			if b.align == justified && b.kind == paragraph {
				tight = float32(blanks+1) * esp / 8
			}
			if l+e+lm <= room+tight {
				l += e + lm
				if k != i {
					blanks++
				}
				k = end
				continue
			}
			// hyphenation: only if the line would be too loose, and never three in a row
			loose := blanks == 0 || b.align == justified && (room-l)/float32(max(blanks, 1)) > esp*0.6
			if b.kind == paragraph && end == k+1 && loose && hyphenRun < 2 {
				if o, lo := j.splitWord(ps[k], room-l-e); o > 0 {
					c := ps[k]
					g, d := c, c
					g.t = c.t[:o]
					if !strings.HasSuffix(g.t, "-") {
						g.t += "-"
					}
					g.l = lo
					d.t, d.glued = c.t[o:], false
					d.start += utf8.RuneCountInString(c.t[:o])
					d.l = c.p.width(d.t)
					ps[k] = g
					remaining = &d
					l += e + lo
					if k != i {
						blanks++
					}
					k, cutAt = k+1, true
					break
				}
			}
			if k == i { // word longer than the line: break wherever possible
				c := ps[k]
				o := 0
				for n := range c.t {
					if n > 0 && c.p.width(c.t[:n]) > room {
						break
					}
					o = n
				}
				if o > 0 {
					d := c
					d.t, d.glued, d.start = c.t[o:], false, c.start+utf8.RuneCountInString(c.t[:o])
					d.l = c.p.width(d.t)
					ps[k].t, ps[k].l = c.t[:o], c.p.width(c.t[:o])
					remaining = &d
				}
				l, k = ps[k].l, k+1
			}
			break
		}
		if cutAt {
			hyphenRun++
		} else {
			hyphenRun = 0
		}
		lastLine := k >= len(ps) && remaining == nil
		gap := esp
		x := startX
		switch {
		case b.align == center:
			x = x0 + (rightX-x0-l)/2
		case b.align == right:
			x = rightX - l
		case b.align == justified && b.kind == paragraph && blanks > 0 && (!lastLine || l > room):
			gap += (room - l) / float32(blanks)
		}
		li := line{start: ps[i].start, src: b.src, gray: b.chipOn == "☑"}
		for n := i; n < k; n++ {
			c := &ps[n]
			if n > i && !c.glued {
				x += gap
			}
			dy := 0
			if c.s&superscript != 0 {
				dy = -int(j.Size * L / 402 * 0.32)
			}
			li.frags = append(li.frags, fragment{x, c.l, c.t, c.p, dy, c.start, c.link})
			x += c.l
			li.end = c.start + utf8.RuneCountInString(strings.TrimSuffix(c.t, "-"))
		}
		if len(res) == 0 && b.chipOn != "" {
			li.frags = append(li.frags, fragment{x: bulletX, t: b.chipOn, p: j.body[0], start: li.start})
		}
		res = append(res, li)
		i = k
		if remaining != nil {
			i = k - 1
			ps[i] = *remaining
		}
	}
	return res
}

// pageOf returns the index of the page that contains the position.
func pageOf(ps []Page, pos int) int {
	bottom, top := 0, len(ps)-1
	for bottom < top {
		m := (bottom + top + 1) / 2
		if ps[m].start <= pos {
			bottom = m
		} else {
			top = m - 1
		}
	}
	return bottom
}
