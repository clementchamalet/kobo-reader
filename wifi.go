package main

import (
	"cmp"
	"context"
	"crypto/pbkdf2"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Wi-Fi goes through wpa_supplicant, the one of the Kobo. Its configuration is never modified: networks added here are kept
// next to the token, off the disk visible over USB, and handed to it each time Wi-Fi turns on.

var (
	errUnknown  = fmt.Errorf("%w: no known network in range", errWifi)
	errPassword = errors.New("password refused")
	errAddress  = errors.New("connected, but without an address")
)

// Access: a network added on the e-reader. The key is derived from the password, which is written nowhere; empty for an open network.
type Access struct {
	Ssid string `json:"ssid"` // in hexadecimal: a network name is not always text
	Key  string `json:"cle,omitempty"`
}

// AccessPoint: a network in range.
type AccessPoint struct {
	ssid   string
	signal int
	kind   int
}

const (
	netKey = iota
	netOpen
	netOther // enterprise, WEP, WPA3 only
)

// wifiKey returns the WPA key of a password, or "" if it cannot be valid.
func wifiKey(ssid, secret string) string {
	if len(secret) == 64 {
		if _, err := hex.DecodeString(secret); err == nil {
			return strings.ToLower(secret)
		}
	}
	if len(secret) < 8 || len(secret) > 63 {
		return ""
	}
	b, err := pbkdf2.Key(sha1.New, secret, []byte(ssid), 4096, 32)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// decodeSSID undoes the escaping of wpa_supplicant: \xc3\xa9, \", \\...
func decodeSSID(s string) string {
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			b = append(b, s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b = append(b, '\n')
		case 'r':
			b = append(b, '\r')
		case 't':
			b = append(b, '\t')
		case 'e':
			b = append(b, 27)
		case 'x':
			if i+2 < len(s) {
				if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
					b = append(b, byte(v))
					i += 2
					continue
				}
			}
			b = append(b, 'x')
		default:
			b = append(b, s[i])
		}
	}
	return string(b)
}

// parseAccessPoints reads "scan_results": one line per access point, merged by name, strongest first.
func parseAccessPoints(s string) (l []AccessPoint) {
	for x := range strings.Lines(s) {
		c := strings.SplitN(strings.TrimRight(x, "\r\n"), "\t", 5)
		if len(c) < 5 {
			continue
		}
		a := AccessPoint{ssid: decodeSSID(c[4]), kind: netOpen}
		a.signal, _ = strconv.Atoi(c[2])
		switch f := c[3]; {
		case strings.Contains(f, "PSK"):
			a.kind = netKey
		case strings.Contains(f, "WPA"), strings.Contains(f, "RSN"), strings.Contains(f, "WEP"), strings.Contains(f, "OWE"):
			a.kind = netOther
		}
		if strings.Trim(a.ssid, "\x00") == "" {
			continue
		}
		if i := slices.IndexFunc(l, func(b AccessPoint) bool { return b.ssid == a.ssid }); i >= 0 {
			l[i].signal, l[i].kind = max(l[i].signal, a.signal), min(l[i].kind, a.kind)
			continue
		}
		l = append(l, a)
	}
	slices.SortStableFunc(l, func(a, b AccessPoint) int { return cmp.Compare(b.signal, a.signal) })
	return l
}

// --- wpa_supplicant

func (r *Network) wpa(args ...string) (string, error) {
	s, err := r.a.ap.wpa(args...)
	s = strings.TrimSpace(s)
	if err == nil && strings.HasPrefix(s, "FAIL") {
		err = errors.New(s)
	}
	if err != nil {
		err = fmt.Errorf("wpa_cli %s: %w", args[0], err) // never the arguments: the key is one of them
	}
	return s, err
}

func (r *Network) status() map[string]string {
	m := map[string]string{}
	s, _ := r.wpa("status")
	for x := range strings.Lines(s) {
		if k, v, ok := strings.Cut(strings.TrimSpace(x), "="); ok {
			m[k] = v
		}
	}
	return m
}

type knownNet struct{ id, ssid, state string }

func (r *Network) known() (l []knownNet) {
	s, _ := r.wpa("list_networks")
	for x := range strings.Lines(s) {
		c := strings.Split(strings.TrimRight(x, "\r\n"), "\t")
		if len(c) < 2 {
			continue
		}
		if _, err := strconv.Atoi(c[0]); err == nil {
			l = append(l, knownNet{c[0], decodeSSID(c[1]), c[len(c)-1]})
		}
	}
	return l
}

// add gives a network to wpa_supplicant and returns its number.
func (r *Network) add(x Access) (id string, err error) {
	if id, err = r.wpa("add_network"); err != nil {
		return "", err
	}
	ls := strings.Fields(id)
	if len(ls) == 0 {
		return "", errors.New("wpa_cli add_network: no number")
	}
	id = ls[len(ls)-1]
	_, err = r.wpa("set_network", id, "ssid", x.Ssid)
	if err == nil {
		if x.Key == "" {
			_, err = r.wpa("set_network", id, "key_mgmt", "NONE")
		} else {
			_, err = r.wpa("set_network", id, "psk", x.Key)
		}
	}
	if err != nil {
		r.wpa("remove_network", id)
		return "", err
	}
	return id, nil
}

// keepOnly removes the other entries with the same name: an old password must not compete with the new one.
func (r *Network) keepOnly(id, ssid string) {
	for _, c := range r.known() {
		if c.ssid == ssid && c.id != id {
			r.wpa("remove_network", c.id)
		}
	}
}

// prepare turns the chip on without connecting. mu is held.
func (r *Network) prepare() error {
	if r.chipOn {
		return nil
	}
	if err := r.a.ap.wifi(true); err != nil {
		r.a.ap.wifi(false)
		return fmt.Errorf("%w: %w", errWifi, err)
	}
	r.chipOn = true
	for _, x := range r.loadAccess() {
		id, err := r.add(x)
		if err != nil {
			logln("wifi", err)
			continue
		}
		b, _ := hex.DecodeString(x.Ssid)
		r.keepOnly(id, string(b))
	}
	r.wpa("enable_network", "all")
	return nil
}

func waitFor(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// connect waits for one of the known networks, then asks for an address. mu is held.
func (r *Network) connect(ctx context.Context) error {
	start := time.Now()
	for i := 0; ; i++ {
		s := r.status()
		if s["wpa_state"] == "COMPLETED" {
			if err := r.a.ap.address(); err != nil {
				return fmt.Errorf("%w: %w", errWifi, err)
			}
			r.setName(decodeSSID(s["ssid"]))
			return nil
		}
		pass := time.Since(start)
		if pass > 20*wifiTick || pass > 6*wifiTick && i%4 == 0 {
			seen, known := r.accessPoints(), r.known()
			none := len(seen) > 0 && !slices.ContainsFunc(seen, func(a AccessPoint) bool {
				return slices.ContainsFunc(known, func(c knownNet) bool { return c.ssid == a.ssid })
			})
			if none || len(known) == 0 || pass > 20*wifiTick {
				logln("wifi: state", s["wpa_state"], len(seen), "in range", len(known), "known")
				if none || len(known) == 0 {
					return errUnknown
				}
				return fmt.Errorf("%w: no connection", errWifi)
			}
		}
		if err := waitFor(ctx, wifiTick/4); err != nil {
			return err
		}
	}
}

// wifiTick: the time unit of the waits, shortened by tests.
var wifiTick = time.Second

func (r *Network) accessPoints() []AccessPoint {
	s, _ := r.wpa("scan_results")
	return parseAccessPoints(s)
}

// join connects to a given network. added: with this key, kept if it works.
func (r *Network) join(ctx context.Context, ssid string, added *Access) (err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := r.prepare(); err != nil {
		return err
	}
	id := ""
	if added != nil {
		if id, err = r.add(*added); err != nil {
			return err
		}
	} else {
		for _, c := range r.known() {
			if c.ssid == ssid {
				id = c.id
			}
		}
		if id == "" {
			return errUnknown
		}
	}
	r.lit = false
	r.setName("")
	r.w.c.CloseIdleConnections()
	defer func() {
		if err != nil && !errors.Is(err, errAddress) && added != nil {
			r.wpa("remove_network", id)
		}
		r.wpa("enable_network", "all") // choosing a network had set the others aside
		if err != nil {
			r.wpa("reassociate")
		}
	}()
	if _, err = r.wpa("select_network", id); err != nil {
		return err
	}
	exchange := false // the access point answered and we are at the password stage
	for start := time.Now(); ; {
		s := r.status()
		if s["wpa_state"] == "COMPLETED" && s["id"] == id {
			break
		}
		exchange = exchange || s["wpa_state"] == "4WAY_HANDSHAKE"
		for _, c := range r.known() {
			if c.id == id && strings.Contains(c.state, "TEMP-DISABLED") {
				return errPassword
			}
		}
		if time.Since(start) > 20*wifiTick {
			if exchange {
				return errPassword
			}
			return errors.New("this network does not answer")
		}
		if err := waitFor(ctx, wifiTick/4); err != nil {
			return err
		}
	}
	if added != nil {
		r.keepOnly(id, ssid)
		if err := r.keep(*added); err != nil {
			logln("wifi not saved", err)
		}
	}
	if err := r.a.ap.address(); err != nil {
		logln("wifi", err)
		return errAddress
	}
	r.lit = true
	r.setName(ssid)
	return nil
}

// --- Saved networks

func (r *Network) accessFile() string { return filepath.Join(r.a.b.private, "reseaux.json") }

func (r *Network) loadAccess() (l []Access) {
	b, err := os.ReadFile(r.accessFile())
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	if err != nil && !os.IsNotExist(err) {
		logln("networks", err)
	}
	return l
}

func (r *Network) saveAccess(l []Access) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	f := r.accessFile()
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		return err
	}
	os.Remove(f + ".nouveau")
	h, err := os.OpenFile(f+".nouveau", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = h.Write(b)
	if err = cmp.Or(err, h.Sync(), h.Close()); err != nil {
		return err
	}
	return os.Rename(f+".nouveau", f)
}

func (r *Network) keep(x Access) error {
	l := slices.DeleteFunc(r.loadAccess(), func(y Access) bool { return y.Ssid == x.Ssid })
	return r.saveAccess(append(l, x))
}

// forget removes a network added here. Those of the Kobo software are not ours.
func (r *Network) forget(ssid string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := hex.EncodeToString([]byte(ssid))
	if err := r.saveAccess(slices.DeleteFunc(r.loadAccess(), func(y Access) bool { return y.Ssid == h })); err != nil {
		return err
	}
	if r.chipOn {
		r.keepOnly("", ssid)
		if r.connected() == ssid {
			r.lit = false
			r.setName("")
		}
	}
	return nil
}

func (r *Network) setName(s string) {
	r.muCtx.Lock()
	r.name = s
	r.muCtx.Unlock()
}

// connected returns the name of the network in use, or "".
func (r *Network) connected() string {
	r.muCtx.Lock()
	defer r.muCtx.Unlock()
	return r.name
}

// --- Screen: the networks in range

type Wifi struct {
	l          []AccessPoint
	known      map[string]bool
	theirs     map[string]bool // added here, so they can be forgotten
	states     map[string]string
	typed      map[string]string // last password typed, to correct if it is refused
	searching  bool
	state      string
	forgetting string
	n          int
}

const wifiPerPage = 10

func (a *App) openWifi() {
	e := &Wifi{states: map[string]string{}, typed: map[string]string{}}
	a.open(e)
	e.search(a)
}

func (e *Wifi) show(a *App) {
	if a.top() == Screen(e) && !a.asleep {
		a.show(menus)
	}
}

// search: networks are added at the bottom as answers come in, without moving those already read.
func (e *Wifi) search(a *App) {
	if e.searching {
		return
	}
	e.searching, e.state = true, ""
	a.show(menus)
	r, first := a.network, true
	r.runWith(90*time.Second, r.hold, func(ctx context.Context) error {
		if _, err := r.wpa("scan"); err != nil && !strings.Contains(err.Error(), "BUSY") {
			return err
		}
		for i := range 4 {
			if err := waitFor(ctx, []time.Duration{3, 1, 2, 3}[i]*wifiTick); err != nil {
				return err
			}
			l, known, theirs := r.accessPoints(), map[string]bool{}, map[string]bool{}
			for _, c := range r.known() {
				known[c.ssid] = true
			}
			for _, x := range r.loadAccess() {
				b, _ := hex.DecodeString(x.Ssid)
				theirs[string(b)] = true
			}
			if len(l) > 0 {
				a.tasks <- func() {
					e.receive(l, known, theirs, first)
					first = false
					e.show(a)
				}
			}
		}
		return nil
	}, func(err error) {
		e.searching = false
		if len(e.l) == 0 {
			e.state = "Aucun réseau à portée"
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			logln("wifi", err)
			e.state = "Le Wi-Fi ne répond pas"
		}
		e.show(a)
	})
}

func (e *Wifi) receive(l []AccessPoint, known, theirs map[string]bool, all bool) {
	e.known, e.theirs = known, theirs
	if all {
		slices.SortStableFunc(l, func(a, b AccessPoint) int {
			switch {
			case known[a.ssid] == known[b.ssid]:
				return 0
			case known[a.ssid]:
				return -1
			}
			return 1
		})
		e.l = l
		return
	}
	for _, x := range l {
		if !slices.ContainsFunc(e.l, func(y AccessPoint) bool { return y.ssid == x.ssid }) {
			e.l = append(e.l, x)
		}
	}
}

func (e *Wifi) draw(a *App) {
	a.page()
	a.backArrow()
	total := max(1, (len(e.l)+wifiPerPage-1)/wifiPerPage)
	e.n = clamp(e.n, 0, total-1)
	if e.searching {
		a.txt(a.atk(14), margin+width, headerY+1, "Recherche", a.t.average, 2)
	} else {
		a.txt(a.atk(14), margin+width, headerY+1, "Actualiser", a.t.ink, 2)
		a.zone(290, 0, 112, top, func() { e.search(a) })
	}
	a.folioOf(margin+width-88, e.n, total, func() { e.swipe(a, 1) })
	if len(e.l) == 0 {
		a.txt(a.atk(15), 201, 250, e.state, a.t.average, 1)
		return
	}
	here := a.network.connected()
	var ls []choice
	seen := e.l[e.n*wifiPerPage : min(len(e.l), (e.n+1)*wifiPerPage)]
	for _, x := range seen {
		v := e.states[x.ssid]
		switch {
		case x.ssid == here:
			v = "Connecté"
		case v != "":
		case x.kind == netOther:
			v = "Non géré"
		case e.known[x.ssid]:
			v = "Enregistré"
		case x.kind == netOpen:
			v = "Ouvert"
		}
		room := float32(u(width-14)) - a.atk(15).width(v)
		ls = append(ls, choice{a.lit(16).truncate(readable(x.ssid), room), v, nil})
	}
	a.lines(top, 49, ls)
	for i, x := range seen {
		a.zones = append(a.zones, zone{r: rect(0, top+49*float64(i), 402, 49), tap: func() { e.choose(a, x) }, hold: func() { e.forget(a, x.ssid) }})
	}
}

var reUnreadable = regexp.MustCompile(`[\x00-\x1f\x7f]+`)

func readable(s string) string {
	return strings.TrimSpace(reUnreadable.ReplaceAllString(strings.ToValidUTF8(s, "?"), " "))
}

func (e *Wifi) swipe(a *App, dir int) {
	n := clamp(e.n+dir, 0, max(0, (len(e.l)-1)/wifiPerPage))
	if n != e.n {
		e.n = n
		a.show(menus)
	}
}

func (e *Wifi) busy() bool {
	for _, v := range e.states {
		if v == connecting {
			return true
		}
	}
	return false
}

const (
	connecting = "Connexion"
	rejected   = "Mot de passe refusé"
)

func (e *Wifi) choose(a *App, x AccessPoint) {
	switch {
	case e.busy() || a.network.connected() == x.ssid:
	case x.kind == netOther:
		a.say("La liseuse ne gère pas ce type de réseau")
	case e.known[x.ssid] && e.states[x.ssid] != rejected:
		e.join(a, x.ssid, nil)
	case x.kind == netOpen:
		e.join(a, x.ssid, &Access{Ssid: hex.EncodeToString([]byte(x.ssid))})
	default:
		a.open(&Password{e: e, ssid: x.ssid, t: e.typed[x.ssid], k: Keyboard{secret: true}})
	}
}

func (e *Wifi) join(a *App, ssid string, added *Access) {
	r := a.network
	e.states[ssid] = connecting
	a.show(menus)
	r.runWith(90*time.Second, r.hold, func(ctx context.Context) error { return r.join(ctx, ssid, added) }, func(err error) {
		switch {
		case err == nil:
			delete(e.states, ssid)
			delete(e.typed, ssid)
			if added != nil {
				e.known[ssid], e.theirs[ssid] = true, true
			}
			if !a.b.state.WifiProven {
				a.b.state.WifiProven, a.dirty = true, true
				a.save()
			}
			if a.vault.wary {
				a.vault.wary = false
			}
			if a.vault.token() != "" { // what was waiting for a network is sent, if the Notes tab is enabled
				a.sync()
			}
		case errors.Is(err, context.Canceled):
			delete(e.states, ssid)
		case errors.Is(err, errPassword):
			e.states[ssid] = rejected
		case errors.Is(err, errAddress):
			e.states[ssid] = "Pas d’adresse"
		default:
			e.states[ssid] = "Échec"
		}
		if err != nil {
			logln("wifi", err)
		}
		e.show(a)
	})
}

// forget asks to hold twice.
func (e *Wifi) forget(a *App, ssid string) {
	switch {
	case e.busy() || !e.theirs[ssid]:
	case e.forgetting != ssid:
		e.forgetting = ssid
		a.say("Tenir encore pour oublier ce réseau")
	default:
		e.forgetting = ""
		delete(e.theirs, ssid)
		delete(e.known, ssid)
		delete(e.states, ssid)
		a.show(menus)
		go func() { // the lock may be held by a connection in progress
			if err := a.network.forget(ssid); err != nil {
				logln("wifi", err)
			}
			a.tasks <- func() { e.show(a) }
		}()
	}
}

// --- Screen: password

type Password struct {
	e    *Wifi
	ssid string
	t    string
	k    Keyboard
}

func (e *Password) draw(a *App) {
	a.page()
	a.backArrow()
	a.txt(a.lit(20), margin, 82, a.lit(20).truncate(readable(e.ssid), float32(u(width))), a.t.ink, 0)
	p := a.atk(19)
	ls := []string{""} // a password breaks anywhere
	for _, c := range e.t {
		if k := len(ls) - 1; p.width(ls[k]+string(c)) <= float32(u(width-6)) {
			ls[k] += string(c)
		} else {
			ls = append(ls, string(c))
		}
	}
	y := 138.0
	if e.t == "" {
		a.txt(p, margin+6, y, "Mot de passe", a.t.faint, 0)
	}
	for i, l := range ls {
		w := a.txt(p, margin, y, l, a.t.ink, 0)
		if i == len(ls)-1 {
			a.rule(margin+w+2, y-11, 1.6, 22, a.t.ink)
		}
		y += 28
	}
	e.k.draw(a, func(s string) { e.t += s; a.show(menus) }, func() {
		if r := []rune(e.t); len(r) > 0 {
			e.t = string(r[:len(r)-1])
			a.show(menus)
		}
	}, func() { e.t = ""; a.show(menus) }, false, false, func() { e.confirm(a) })
	a.txt(a.atk(15), margin+width, 519, "Connecter", a.t.ink, 2)
}

func (e *Password) confirm(a *App) {
	key := wifiKey(e.ssid, e.t)
	if key == "" {
		a.say("Il faut de 8 à 63 caractères")
		return
	}
	e.e.typed[e.ssid] = e.t
	a.back()
	e.e.join(a, e.ssid, &Access{hex.EncodeToString([]byte(e.ssid)), key})
}
