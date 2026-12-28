package main

import (
	"image"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Edit: a change made on the e-reader. It designates what it changes by content, not by position, so that it can be
// replayed as is on the most recent version of the note.
type Edit struct {
	Kind    string `json:"genre"`
	Path    string `json:"chemin"`
	Before  string `json:"avant,omitempty"` // original line, exact
	Rank    int    `json:"rang,omitempty"`  // if several lines are identical
	After   string `json:"apres,omitempty"`
	Section string `json:"section,omitempty"` // title under which to put a task
}

const (
	editToggle = "case"  // tick or untick
	editLineAt = "ligne" // correct a paragraph
	editTask   = "tache" // new task
	editAppend = "fin"   // new paragraph at the end
	editCreate = "creer" // new note
)

var reCheckbox = regexp.MustCompile(`^(\s*(?:>\s?)*\s*[-*+]\s+\[)(.)(\])`)

// taskBody: the text of a task without its checkbox or the dates and reminders added after it.
func taskBody(l string) string {
	l = reCheckbox.ReplaceAllString(l, "")
	if i := strings.IndexAny(l, "📅⏰🔁⏳🛫✅"); i >= 0 {
		l = l[:i]
	}
	return letters(l)
}

func insertAt(ls []string, i int, fresh ...string) string {
	return strings.Join(slices.Insert(ls, i, fresh...), "\n")
}

// apply applies the edit to a text. Replaying it a second time changes nothing more.
func (e *Edit) apply(t string) string {
	ls := strings.Split(t, "\n")
	fresh := strings.Split(e.After, "\n")
	already := e.After != "" && strings.Contains("\n"+t+"\n", "\n"+e.After+"\n")
	switch e.Kind {
	case editToggle, editLineAt:
		k, n := -1, 0
		for i, l := range ls {
			if l == e.Before {
				if k = i; n == e.Rank {
					break
				}
				n++
			}
		}
		if k >= 0 {
			if e.Kind == editLineAt && e.After == "" { // emptied: the line goes away
				return strings.Join(slices.Delete(ls, k, k+1), "\n")
			}
			ls[k] = e.After
			return strings.Join(ls, "\n")
		}
		if e.Kind == editToggle { // the task got a date in the meantime, or no longer exists
			m, v := reCheckbox.FindStringSubmatch(e.After), taskBody(e.Before)
			for i, l := range ls {
				if m != nil && v != "" && reCheckbox.MatchString(l) && taskBody(l) == v {
					ls[i] = reCheckbox.ReplaceAllString(l, "${1}"+m[2]+"${3}")
					break
				}
			}
			return strings.Join(ls, "\n")
		}
		if already || e.After == "" {
			return t
		}
		return finish(ls, e.After) // modified elsewhere too: both versions stay
	case editTask:
		if already {
			return t
		}
		start := 0
		if e.Section != "" {
			start = slices.Index(ls, e.Section) + 1
		}
		for i := start; i < len(ls); i++ {
			if reCheckbox.MatchString(ls[i]) {
				return insertAt(ls, i, fresh...)
			}
			if start > 0 && reTitleMd.MatchString(ls[i]) {
				break
			}
		}
		if start > 0 {
			return insertAt(ls, start, fresh...)
		}
		return finish(ls, e.After)
	case editAppend:
		if already {
			return t
		}
		return finish(ls, e.After)
	}
	return t
}

// finish adds a paragraph before the footer of the note: the last "---", if only tags, dates and links follow it.
func finish(ls []string, p string) string {
	footer := len(ls)
	for i := len(ls) - 1; i > 0; i-- {
		if reRuleMd.MatchString(ls[i]) {
			footer = i
			break
		}
	}
	body := strings.TrimRight(strings.Join(ls[:footer], "\n"), " \n")
	if body != "" {
		body += "\n\n"
	}
	body += p + "\n"
	if footer < len(ls) {
		body += "\n" + strings.Join(ls[footer:], "\n")
	}
	return body
}

// replay applies all the edits and returns the resulting notes, without touching the original map.
func replay(notes map[string]*Note, eds []Edit) map[string]*Note {
	if len(eds) == 0 {
		return notes
	}
	r := maps.Clone(notes)
	if r == nil {
		r = map[string]*Note{}
	}
	here := map[string]string{} // where notes that were moved, or created under another name, have gone
	for i := range eds {
		e := &eds[i]
		p := e.Path
		if q := here[p]; q != "" {
			p = q
		}
		if e.Kind == editCreate {
			if n := r[p]; n != nil && n.Text != e.After {
				base := strings.TrimSuffix(p, ".md")
				for k := 2; r[p] != nil && r[p].Text != e.After; k++ {
					p = base + " " + string(rune('0'+k)) + ".md"
				}
				here[e.Path] = p
			}
			r[p] = &Note{Text: e.After}
			continue
		}
		if r[p] == nil {
			for q := range r {
				if noteKey(q) == noteKey(p) {
					p = q
					here[e.Path] = q
					break
				}
			}
		}
		n := r[p]
		if n == nil { // deleted elsewhere: what was written here is not lost for all that
			if e.Kind != editToggle && e.After != "" {
				r[p] = &Note{Text: e.After + "\n"}
			}
			continue
		}
		if t := e.apply(n.Text); t != n.Text {
			r[p] = &Note{Text: t}
		}
	}
	return r
}

// notesMessage sums up the modified notes for the commit.
func notesMessage(l []string) string {
	var names []string
	for _, p := range l {
		names = append(names, noteName(p))
	}
	if len(names) > 3 {
		return "✏️ liseuse: " + plural(len(names), "note", "notes")
	}
	return "✏️ liseuse: " + strings.Join(names, ", ")
}

// modify saves an edit and shows it at once; it will leave with the next exchange.
func (a *App) modify(e Edit) {
	c := a.vault
	c.edits = append(c.edits, e)
	a.dirtyEdits = true
	c.index()
}

// --- Keyboard

var accents = map[string]string{"a": "àâäæ", "c": "ç", "e": "éèêë", "i": "îï", "n": "ñ", "o": "ôœö", "u": "ùûü", "y": "ÿ", "’": "'\"«»-",
	"-": "–_+=", ".": "…/@•", ",": "#*%&", "(": "[{<", ")": "]}>", "?": "€$£", "1": "½", "2": "²", "3": "³", "0": "°"}

type Keyboard struct {
	digits   bool
	upper    bool
	variants []string // held letter: what it can become
	secret   bool     // password: digits always visible, shift key, all the symbols
}

var (
	passwordLetters = []string{"1234567890", "azertyuiop", "qsdfghjklm", "wxcvbn"}
	passwordSigns   = []string{"@#&_-+=%*/", ".,:;!?'\"()", "[]{}<>\\|^~", "`$€éèàçù"}
)

// draw puts the keyboard at the bottom of the screen. eraseAll answers a held "Effacer"; variants: holding a letter offers its accents.
func (k *Keyboard) draw(a *App, typeKey func(string), erase, eraseAll func(), variants, line bool, end func()) {
	tocRows, other := letterKeys[:], "123"
	switch {
	case k.secret && k.digits:
		tocRows, other = passwordSigns, "abc"
	case k.secret:
		tocRows, other = passwordLetters, "@#&"
	case k.digits:
		tocRows, other = digitKeys[:], "abc"
	}
	lastLine := len(tocRows) - 1
	peak := 355 - 45*float64(lastLine-2)
	a.t.fill(rect(0, peak, 402, 543-peak), a.t.paper)
	a.rule(0, peak, 402, 2, a.t.ink)
	a.zone(0, peak, 402, 543-peak, func() {
		if k.variants != nil {
			k.variants = nil
			a.show(menus)
		}
	})
	for i, r := range tocRows {
		ls := strings.Split(r, "")
		if i == 0 && k.variants != nil {
			ls = k.variants
		}
		n := float64(len(ls))
		shift := i == lastLine && k.secret && !k.digits
		if shift {
			n += 2
		}
		if i == lastLine {
			n += 2
			if line && k.digits {
				n += 2
			}
		}
		x, y := 201-n*18.5, peak+7+45*float64(i)
		if i == 0 && k.variants != nil {
			a.t.fill(rect(x, y+1, n*37, 42), a.t.ink)
		}
		if shift {
			g := a.t.ink
			if k.upper {
				a.t.fill(rect(x+13, y+7, 48, 30), a.t.ink)
				g = a.t.paper
			}
			a.txt(a.atk(15), x+37, y+22, "Maj", g, 1)
			a.zone(x, y, 74, 45, func() { k.upper = !k.upper; a.show(menus) })
			x += 74
		}
		for _, c := range ls {
			g := a.t.ink
			if i == 0 && k.variants != nil {
				g = a.t.paper
			} else if k.upper && !(k.secret && k.digits) {
				c = strings.ToUpper(c)
			}
			a.txt(a.atk(19), x+18.5, y+22, c, g, 1)
			z := zone{r: rect(x, y, 37, 45), tap: func() { k.variants = nil; typeKey(c) }}
			if variants && k.variants == nil {
				z.hold = func() {
					k.variants = k.variantsOf(c)
					a.show(menus)
				}
			}
			a.zones = append(a.zones, z)
			x += 37
		}
		if i == lastLine {
			if line && k.digits {
				a.txt(a.atk(15), x+37, y+22, "Ligne", a.t.ink, 1)
				a.zone(x, y, 74, 45, func() { k.variants = nil; typeKey("\n") })
				x += 74
			}
			a.txt(a.atk(15), x+37, y+22, "Effacer", a.t.ink, 1)
			a.zones = append(a.zones, zone{r: rect(x, y, 90, 45), tap: func() { k.variants = nil; erase() }, hold: eraseAll})
		}
	}
	a.txt(a.atk(15), margin+4, 519, other, a.t.ink, 0)
	a.zone(0, 497, 74, 46, func() { k.digits, k.variants = !k.digits, nil; a.show(menus) })
	a.rule(94, 521, 190, 2, a.t.ink)
	a.zone(80, 497, 214, 46, func() { k.variants = nil; typeKey(" ") })
	a.zone(300, 497, 102, 46, end)
}

// variantsOf: the accents of a letter, then the same in the other case.
func (k *Keyboard) variantsOf(c string) []string {
	bottom := strings.ToLower(c)
	r := strings.Split(accents[bottom], "")
	if accents[bottom] == "" {
		r = nil
	}
	if bottom != c {
		for i := range r {
			r[i] = strings.ToUpper(r[i])
		}
	}
	switch {
	case bottom != c:
		r = append(r, bottom)
	case strings.ToUpper(c) != c:
		r = append(r, strings.ToUpper(c))
	}
	return r
}

// --- Editor: a task, a paragraph or a new note

type Editor struct {
	k       Keyboard
	ed      Edit
	prefix  string // dash, checkbox or hashes, put back when saving
	chipOn  string
	bar     bool // marks the corrected paragraph in its note
	before  []Block
	after   []Block
	button  string
	t       []rune
	pos     int
	initial string
	dir     string // new note: its name is asked for first
	name    string
	titleOf bool
	on      bool // discard asked for once
	kept    bool
	isFree  bool // the user scrolled: do not jump back to the cursor
	dy      int
	lines   []editLine
	fontSet *fontSet
	laidOut [2]*[]editLine // context already laid out in lines
}

type editLine struct {
	li    line
	y     int // top of the line, in pixels from the start
	input bool
}

const (
	editTop    = 52.0
	editBottom = 350.0
)

func (e *Editor) create() bool { return e.ed.Kind == editCreate }

// writeNote opens a new note in a folder of the vault.
func (a *App) writeNote(dir string) {
	a.open(&Editor{dir: dir, button: "Suite", ed: Edit{Kind: editCreate}})
}

var rePrefix = regexp.MustCompile(`^\s*(?:>\s?)*\s*(?:#{1,6}\s+|[-*+]\s+(?:\[.\]\s+)?|\d{1,3}[.)]\s+|\[\^[^\]]+\]:\s+)?`)

// correct opens a line of the note in the keyboard, cursor at the end.
func (e *NotePage) correct(a *App, src int) {
	raw := e.raw[src-1]
	x := &Editor{button: "Garder", bar: true, prefix: rePrefix.FindString(raw), ed: Edit{Kind: editLineAt, Path: e.path, Before: raw, Rank: e.rankOf(src)}}
	x.t = []rune(raw[len(x.prefix):])
	x.pos, x.initial = len(x.t), string(x.t)
	for i := range e.blocks {
		if e.blocks[i].src == src {
			x.chipOn = e.blocks[i].chipOn
			x.before = lastThree(e.blocks[max(0, i-4):i])
			break
		}
	}
	a.open(x)
}

func lastThree(l []Block) (r []Block) {
	for _, b := range l {
		if b.kind != separator {
			r = append(r, b)
		}
	}
	return r
}

// rankOf: how many identical lines come before this one.
func (e *NotePage) rankOf(src int) (n int) {
	for _, l := range e.raw[:src-1] {
		if l == e.raw[src-1] {
			n++
		}
	}
	return n
}

// toggle flips the checkbox of a line.
func (e *NotePage) toggle(a *App, src int) {
	l := e.raw[src-1]
	m := reCheckbox.FindStringSubmatch(l)
	if m == nil {
		return
	}
	v := "x"
	if m[2] != " " {
		v = " "
	}
	a.modify(Edit{Kind: editToggle, Path: e.path, Before: l, Rank: e.rankOf(src), After: reCheckbox.ReplaceAllString(l, "${1}"+v+"${3}")})
	a.show(menus)
}

// add: a task at the top of the displayed section if the note has any, otherwise a paragraph at the end.
func (e *NotePage) add(a *App) {
	x := &Editor{button: "Ajouter", ed: Edit{Kind: editAppend, Path: e.path}}
	task := func(b *Block) bool { return b.chipOn == "☐" || b.chipOn == "☑" }
	if !slices.ContainsFunc(e.blocks, func(b Block) bool { return task(&b) }) {
		x.before = lastThree(e.blocks[max(0, len(e.blocks)-4):])
		a.open(x)
		return
	}
	x.ed.Kind, x.prefix, x.chipOn = editTask, "- [ ] ", "☐"
	start := 0
	if e.n < len(e.pages) {
		start = e.pages[e.n].start
	}
	first := len(e.blocks) // first task of the page
	for i := range e.blocks {
		if b := &e.blocks[i]; task(b) && b.start >= start {
			first = i
			break
		}
	}
	if first == len(e.blocks) {
		for first--; first > 0 && !task(&e.blocks[first]); first-- {
		}
	}
	head := first
	for head >= 0 && (e.blocks[head].kind != title || e.blocks[head].src == 0) {
		head--
	}
	if head >= 0 {
		x.ed.Section = e.raw[e.blocks[head].src-1]
		x.before = lastThree(e.blocks[max(0, head-1) : head+1])
	} else {
		x.before = e.blocks[:1]
	}
	x.after = lastThree(e.blocks[head+1 : min(len(e.blocks), head+13)])
	a.open(x)
}

// --- Input

// upper: at the start of a sentence, the next letter is a capital.
func (e *Editor) sentenceStart() bool {
	for i := e.pos - 1; i >= 0; i-- {
		switch {
		case e.t[i] == '\n':
			return true
		case unicode.IsSpace(e.t[i]):
			continue
		}
		return strings.ContainsRune(".!?…", e.t[i]) && i < e.pos-1
	}
	return true
}

func (e *Editor) typeKey(a *App, s string) {
	if s == "\n" && !e.titleOf && e.create() {
		return
	}
	r := []rune(s)
	if s == " " && e.k.digits && e.pos > 0 && !unicode.IsDigit(e.t[e.pos-1]) { // punctuation typed: back to letters
		e.k.digits = false
	}
	e.t = slices.Insert(e.t, e.pos, r...)
	e.pos += len(r)
	e.change(a)
}

func (e *Editor) change(a *App) {
	e.on, e.isFree = false, false
	a.show(menus)
}

func (e *Editor) erase(a *App) {
	if e.pos > 0 {
		e.t = slices.Delete(e.t, e.pos-1, e.pos)
		e.pos--
		e.change(a)
	}
}

// eraseWord answers a held "Effacer".
func (e *Editor) eraseWord(a *App) {
	i := e.pos
	for i > 0 && unicode.IsSpace(e.t[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(e.t[i-1]) {
		i--
	}
	e.t = slices.Delete(e.t, i, e.pos)
	e.pos = i
	e.change(a)
}

func (e *Editor) text() string { return strings.TrimSpace(string(e.t)) }

// edit turns the input into an Edit. Nothing written, nothing changed: nothing to do.
func (e *Editor) edit() (Edit, bool) {
	r, s := e.ed, e.text()
	if e.create() {
		if !e.titleOf {
			return r, false
		}
		s += "\n"
		r.Path = path.Join(e.dir, e.name+".md")
		r.After = s
		return r, true
	}
	if s == strings.TrimSpace(e.initial) {
		return r, false
	}
	if s != "" {
		ls := strings.Split(s, "\n")
		for i, l := range ls {
			if l = strings.TrimSpace(l); i == 0 || e.chipOn != "" && l != "" {
				l = e.prefix + l
			}
			ls[i] = l
		}
		s = strings.Join(ls, "\n")
	}
	r.After = s
	return r, true
}

func (e *Editor) record(a *App) bool {
	r, ok := e.edit()
	if ok {
		e.ed = r
		a.modify(r)
	}
	return ok
}

func (e *Editor) confirm(a *App) {
	if e.create() && !e.titleOf {
		n := bookNoteName(e.text())
		if n == "" {
			return
		}
		if a.vault.names[strings.ToLower(n)] != "" {
			a.say("Une note porte déjà ce nom")
			return
		}
		e.name, e.titleOf, e.button = n, true, "Garder"
		e.before = []Block{{kind: title, level: 3, align: left, note: true, breath: true, runs: []textRun{{text: n}}}}
		e.t, e.pos, e.k, e.fontSet = nil, 0, Keyboard{}, nil
		a.show(menus)
		return
	}
	changed := e.record(a)
	e.kept = true
	a.save()
	a.stack = a.stack[:len(a.stack)-1]
	if e.create() {
		a.stack = append(a.stack, &NotePage{path: e.ed.Path})
	} else if n, ok := a.top().(*NotePage); ok && changed && e.ed.Kind == editAppend {
		n.end = true // show what was just added
	}
	a.show(menus)
}

func (e *Editor) quit(a *App) {
	if string(e.t) != e.initial && !e.on || e.titleOf && !e.on {
		e.on = true
		a.say("Toucher encore pour abandonner")
		return
	}
	e.kept = true
	a.back()
}

// close: the e-reader shuts down or moves on in the middle of typing; the text is kept.
func (e *Editor) close(a *App) {
	if !e.kept {
		e.kept = true
		e.record(a)
		a.save()
	}
}

// --- Layout

func (e *Editor) arrange(a *App) {
	j := a.noteFonts()
	if e.fontSet != j {
		e.fontSet, e.laidOut = j, [2]*[]editLine{}
	}
	compose := func(bs []Block) *[]editLine {
		var r []editLine
		y := 0
		for i := range bs {
			b := bs[i]
			if b.kind == title && i > 0 {
				y += j.height / 2
			}
			h := j.height
			if b.kind == title && b.level <= 3 {
				h = j.height * 5 / 4
			}
			for _, li := range j.cut(&b) {
				r = append(r, editLine{li: li, y: y})
				y += h
			}
			if b.breath || b.kind == title {
				y += j.height / 3
			}
		}
		return &r
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if e.laidOut[0] == nil {
		e.laidOut = [2]*[]editLine{compose(e.before), compose(e.after)}
	}
	e.lines = slices.Clone(*e.laidOut[0])
	y := 0
	if n := len(e.lines); n > 0 {
		y = e.lines[n-1].y + j.height
		if d := e.before[len(e.before)-1]; d.breath || d.kind == title {
			y += j.height / 2
		}
	}
	b := Block{note: true, align: left, chipOn: e.chipOn}
	if e.create() && !e.titleOf {
		b.kind, b.level = title, 3
	}
	start := 0
	for i, s := range strings.Split(string(e.t), "\n") {
		b.start, b.runs = start, []textRun{{text: s}}
		n := len([]rune(s))
		ls := j.cut(&b)
		if len(ls) == 0 {
			ls = []line{{start: start, end: start + n}}
			if i == 0 && b.chipOn != "" {
				ls[0].frags = []fragment{{x: float32(j.margin), t: b.chipOn, p: j.body[0], start: start}}
			}
		}
		ls[0].start = start
		for _, li := range ls {
			e.lines = append(e.lines, editLine{li: li, y: y, input: true})
			y += j.height
		}
		start += n + 1
	}
	for _, l := range *e.laidOut[1] {
		l.y += y
		e.lines = append(e.lines, l)
	}
	for i := range e.lines {
		l := &e.lines[i]
		l.li.base = l.y + j.height*72/100
	}
}

func isBullet(f *fragment) bool { return f.l == 0 && f.t != "" }

// xAt gives the position of a character on a typed line.
func (e *Editor) xAt(li *line, pos int) float32 {
	x := float32(e.fontSet.margin)
	if e.chipOn != "" {
		x += max(float32(u(18)), e.fontSet.body[0].width(e.chipOn+" "))
	}
	end := li.start
	for i := range li.frags {
		f := &li.frags[i]
		if isBullet(f) {
			continue
		}
		if pos < f.start {
			break
		}
		n := len([]rune(f.t))
		x, end = f.xOf(pos), f.start+n
		if pos <= end {
			return x
		}
	}
	return min(x+float32(pos-end)*e.fontSet.space, float32(L-e.fontSet.margin+u(6)))
}

// lineOf: the typed line where the cursor is.
func (e *Editor) lineOf(pos int) int {
	r := -1
	for i := range e.lines {
		if l := &e.lines[i]; l.input && (r < 0 || l.li.start <= pos) {
			r = i
		}
	}
	return r
}

func (e *Editor) draw(a *App) {
	e.arrange(a)
	j := e.fontSet
	h := u(editBottom) - u(editTop)
	c := e.lineOf(e.pos)
	if !e.isFree { // cursor visible, with as much as possible of what precedes it
		y := e.lines[c].y
		if y+j.height-e.dy > h {
			e.dy = y + j.height - h
		}
		if y-j.height < e.dy {
			e.dy = max(0, y-j.height)
		}
		next := e.lines[len(e.lines)-1].y + j.height
		if e.dy > 0 && next-e.dy < h {
			e.dy = max(0, next-h)
		}
	}
	a.page()
	a.chevron(margin-1, headerY, a.t.ink)
	a.zone(0, 48, 402, 307, func() {})
	firstTask := -1
	for i := range e.lines {
		l := &e.lines[i]
		if l.y < e.dy-2 || l.y+j.height > e.dy+h+2 {
			continue
		}
		if firstTask < 0 {
			firstTask = i
		}
		n := len(a.zones)
		a.drawLines(j, []line{l.li}, u(editTop)-e.dy)
		a.zones = a.zones[:n]
		y := u(editTop) - e.dy + l.y
		if !l.input {
			continue
		}
		if e.bar {
			a.t.fill(image.Rect(u(margin-12), y, u(margin-12)+u(3), y+j.height), a.t.ink)
		}
		a.zones = append(a.zones, zone{r: image.Rect(0, y, L, y+j.height), tap: func() { e.aim(a, l) }})
		if i == c {
			x := int(e.xAt(&l.li, e.pos))
			a.t.fill(image.Rect(x, y+j.height/8, x+max(3, u(1.6)), y+j.height*7/8), a.t.ink)
		}
	}
	if e.create() && !e.titleOf && len(e.t) == 0 {
		a.txt(a.lit(20), margin+6, editTop+11, "Titre", a.t.faint, 0)
	}
	e.k.upper = !e.k.digits && e.sentenceStart()
	e.k.draw(a, func(s string) { e.typeKey(a, s) }, func() { e.erase(a) }, func() { e.eraseWord(a) }, true, e.titleOf || !e.create(), func() { e.confirm(a) })
	a.txt(a.atk(15), margin+width, 519, e.button, a.t.ink, 2)
	a.zone(0, 0, 90, top, func() { e.quit(a) }) // last: takes precedence over the text
}

// aim puts the cursor under the finger.
func (e *Editor) aim(a *App, l *editLine) {
	end := len(e.t)
	for i := range e.lines {
		if m := &e.lines[i]; m.input && m.li.start > l.li.start {
			end = m.li.start - 1
			break
		}
	}
	better, d := l.li.start, float32(1e9)
	for p := l.li.start; p <= end; p++ {
		x := e.xAt(&l.li, p) - float32(a.lastTouch.X)
		if x < 0 {
			x = -x
		}
		if x < d {
			better, d = p, x
		}
	}
	e.pos, e.isFree, e.on = min(better, len(e.t)), true, false
	a.show(fast)
}

func (e *Editor) swipe(a *App, dir int) {
	stride := (u(editBottom) - u(editTop)) * 2 / 3
	next := e.lines[len(e.lines)-1].y + e.fontSet.height - (u(editBottom) - u(editTop))
	e.dy, e.isFree = clamp(e.dy+dir*stride, 0, max(0, next)), true
	a.show(menus)
}
