package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Network searches and downloads books. The catalog answers offline; Wi-Fi is only on for the duration of an exchange.
type Network struct {
	a       *App
	catalog *Catalog
	sources []Source
	w       *WebClient
	shift   bool       // the catalog is being updated
	muCtx   sync.Mutex // never held for long, unlike mu
	ctx     context.Context
	cancel  context.CancelFunc
	name    string // network in use

	mu       sync.Mutex // Wi-Fi
	chipOn   bool       // on, maybe without a network
	lit      bool       // connected
	n        int        // exchanges in progress
	offTimer *time.Timer
}

func openNetwork(a *App) *Network {
	r := &Network{a: a, catalog: openCatalog(a.b.dir), sources: openSources(a.b.dir), w: newWebClient()}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	return r
}

var errWifi = errors.New("Wi-Fi")

// launch runs f in the background with Wi-Fi on, then finished on the interface goroutine. The returned channel closes in between.
func (r *Network) launch(delay time.Duration, f func(context.Context) error, finished func(error)) chan struct{} {
	return r.runWith(delay, r.turnOn, f, finished)
}

// runWith does the same after preparing Wi-Fi in its own way.
func (r *Network) runWith(delay time.Duration, prepare, f func(context.Context) error, finished func(error)) chan struct{} {
	r.muCtx.Lock()
	ctx, cancel := context.WithTimeout(r.ctx, delay)
	r.muCtx.Unlock()
	done := make(chan struct{})
	go func() {
		defer cancel()
		err := prepare(ctx)
		if err == nil {
			err = f(ctx)
			r.release()
		}
		close(done)
		r.a.tasks <- func() { finished(err) }
	}()
	return done
}

func (r *Network) turnOn(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := r.prepare(); err != nil {
		return err
	}
	if !r.lit {
		if err := r.connect(ctx); err != nil {
			if r.n == 0 {
				r.turnOff()
			}
			return err
		}
		r.lit = true
	}
	r.n++
	return nil
}

// hold turns the chip on without asking for a connection, for the Wi-Fi menu.
func (r *Network) hold(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := r.prepare(); err != nil {
		return err
	}
	r.n++
	return nil
}

// release: forty seconds with nothing else, and Wi-Fi turns off.
func (r *Network) release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n--
	if r.offTimer != nil {
		r.offTimer.Stop()
	}
	r.offTimer = time.AfterFunc(40*time.Second, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.n == 0 {
			r.turnOff()
		}
	})
}

func (r *Network) turnOff() {
	if r.chipOn {
		r.chipOn, r.lit = false, false
		r.setName("")
		r.w.c.CloseIdleConnections()
		if err := r.a.ap.wifi(false); err != nil {
			logln("wifi", err)
		}
	}
}

// cut stops everything before sleep.
func (r *Network) cut() {
	r.muCtx.Lock()
	cancel := r.cancel
	r.ctx, r.cancel = context.WithCancel(context.Background())
	r.muCtx.Unlock()
	cancel() // a power-up in progress still holds the lock: it stops first
	r.mu.Lock()
	r.turnOff()
	r.mu.Unlock()
}

func (r *Network) redraw(e *Search) {
	if r.a.top() == Screen(e) && !r.a.asleep {
		r.a.show(menus)
	}
}

func reason(err error) string {
	if errors.Is(err, errUnknown) {
		return "Aucun Wi-Fi connu à portée"
	}
	if errors.Is(err, errWifi) {
		return "Wi-Fi indisponible"
	}
	return "Pas de réponse, réessaie plus tard"
}

// search shows the catalog right away, then adds each source as soon as it has answered.
func (r *Network) search(e *Search) {
	a, q := r.a, strings.TrimSpace(e.q)
	if len(q) < 2 || e.searching {
		return
	}
	e.change(e.q)
	gen := e.gen
	var room int
	e.online, room = r.catalog.search(q)
	e.searching, e.state = true, "Recherche en cours"
	a.show(menus)
	errs := make([]error, len(r.sources))
	r.launch(45*time.Second, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		var w sync.WaitGroup
		for i, s := range r.sources {
			w.Go(func() {
				t, err := s.search(ctx, r.w, q)
				if err != nil {
					logln("search", err)
				}
				errs[i] = err
				a.tasks <- func() { // as soon as it answers, without waiting for the others
					if e.gen != gen {
						return
					}
					e.online = merge(e.online, room, t)
					r.redraw(e)
				}
			})
		}
		w.Wait()
		return errors.Join(errs...)
	}, func(err error) {
		if e.gen != gen {
			return
		}
		e.searching, e.state = false, ""
		if len(e.online) == 0 {
			e.state = "Aucun livre trouvé"
			if err != nil {
				e.state = reason(err)
			}
		}
		r.redraw(e)
	})
}

// merge inserts live answers after the sure books of the catalog: rows already read do not move.
func merge(l []*Result, room int, live []*Result) []*Result {
	by := map[string]*Result{}
	for _, t := range l[:room] {
		if k := titleKey(words(t.Title)); by[k] == nil {
			by[k] = t
		}
	}
	var added []*Result
	for _, t := range live {
		k := titleKey(words(t.Title))
		if d := by[k]; d != nil && (t.Author == "" || t.Author == d.Author) {
			// Same work: fallback address, or first one if the other is slow.
			if t.on && d.Source == publishers['e'].name {
				d.addresses, d.Source = append(t.addresses, d.addresses...), t.Source
			} else {
				d.addresses = append(d.addresses, t.addresses...)
			}
			continue
		}
		by[k] = t
		added = append(added, t)
	}
	l = slices.Insert(l, room, added...)
	// Among themselves, the books of the sources put French first.
	slices.SortStableFunc(l[room:], func(a, b *Result) int {
		return cmp.Compare(triState(b.french), triState(a.french))
	})
	return l
}

func triState(b bool) int {
	if b {
		return 1
	}
	return 0
}

const ready = "Lire"

// request downloads a book, or opens it if it is already there.
func (r *Network) request(e *Search, t *Result) {
	a := r.a
	name := t.file()
	if f := a.b.records[name]; f != nil {
		a.read(f)
		return
	}
	if t.state != "" && t.state != "Échec" {
		return
	}
	t.state = "En cours"
	a.show(menus)
	r.launch(9*time.Minute, func(ctx context.Context) error {
		tmp, err := os.CreateTemp(a.b.dir, "reception-*.tmp")
		if err != nil {
			return err
		}
		tmp.Close()
		return r.w.download(ctx, t, tmp.Name(), filepath.Join(a.b.root, name))
	}, func(err error) {
		t.state = ready
		if err != nil {
			logln("download", t.Title, err)
			t.state = "Échec"
			a.say("Échec : " + t.Title)
		} else {
			a.examineNew()
			a.say("Reçu : " + t.Title)
		}
		r.redraw(e)
	})
}

func (r *Network) refresh() {
	if r.shift {
		return
	}
	a := r.a
	r.shift = true
	a.show(menus)
	n := 0
	// A copy: the search keeps the old file in the meantime.
	c := &Catalog{file: r.catalog.file}
	r.launch(10*time.Minute, func(ctx context.Context) (err error) { n, err = c.refresh(ctx, r.w); return err }, func(err error) {
		r.shift = false
		r.catalog = &Catalog{file: c.file}
		if err != nil {
			logln("catalog", err)
		}
		if _, lit := a.top().(*Reading); a.asleep || lit {
			return
		}
		switch {
		case err != nil:
			a.say(reason(err))
		case n == 0:
			a.say("Rien de nouveau")
		default:
			a.say(fmt.Sprintf("%d nouveautés", n))
		}
	})
}
