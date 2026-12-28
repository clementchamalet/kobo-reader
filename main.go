// Liseuse: EPUB and manga reader for the Kobo Clara BW.
//
//	liseuse                         on the e-reader
//	liseuse catalog <folder>        creates or completes the catalog of books to download
//	liseuse prepare <disk> <folder> from a computer: covers and records made in advance
//	liseuse places <disk> <folder>  from a computer: position and chapter of the passages taken from the Kobo software

//go:debug x509usefallbackroots=1
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
)

func main() {
	if len(os.Args) == 4 && os.Args[1] == "prepare" {
		prepare(openLibrary(os.Args[2], os.Args[3]))
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "places" {
		places(openLibrary(os.Args[2], os.Args[3]))
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "catalog" {
		n, err := openCatalog(os.Args[2]).refresh(context.Background(), newWebClient())
		fmt.Println(n, "books added to the catalog")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	const root = "/mnt/onboard"
	b := openLibrary(root, filepath.Join(root, ".adds/liseuse"))
	b.private = "/usr/local/liseuse"
	debug.SetGCPercent(200)
	debug.SetMemoryLimit(160 << 20)
	ap, err := openDevice()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	a := newApp(ap, b)
	a.show(clean)
	a.examineNew()
	if exists(a.vault.tokenDrop) && a.vault.token() != "" { // it was just dropped: it leaves the visible disk in any case
		a.sync()
	}
	a.loop()
	a.network.cut()
	os.Exit(a.exitCode)
}

// places completes the passages taken from the Kobo software: exact position in the book and chapter name.
func places(b *Library) {
	by := map[string][]*Passage{}
	for _, p := range b.passages {
		if f := b.records[p.Book]; p.Where == "" && f != nil && !f.manga() {
			by[p.Book] = append(by[p.Book], p)
		}
	}
	n, total := 0, 0
	for c, ps := range by {
		f := b.records[c]
		l, err := openBook(b.openPath(f))
		if err != nil {
			logln(c, err)
			continue
		}
		e := &Reading{f: f, l: l, chaps: map[int]*chap{}, toc: l.rawToc, j: newFontSet(b.state.Text)}
		if len(e.toc) < 3 && len(l.spine) > 3 {
			if t := l.inferToc(); len(t) > len(e.toc) {
				e.toc = t
			}
		}
		for _, p := range ps {
			total++
			if p.Start < 0 && !e.locate(p) {
				continue
			}
			if p.Where = place(f.Title, e.chapterTitle(p.Chap, p.Start)); p.Where != "" {
				n++
			}
		}
		l.close()
	}
	a := &App{b: b, dirtyPassages: total > 0}
	a.save()
	fmt.Println(n, "chapters found for", total, "passages")
}

func prepare(b *Library) {
	l, _ := b.walk()
	for _, f := range l {
		b.examine(f)
		b.records[f.Path] = f
	}
	a := &App{b: b, dirtyLibrary: true}
	a.save()
	fmt.Println(len(l), "files examined,", len(b.records), "in total")
}
