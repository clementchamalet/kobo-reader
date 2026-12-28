# Kobo Reader

Minimalist reading software for the **Kobo Clara BW**, written in Go. It starts
with the e-reader in place of the Kobo home screen, and the original software
stays one tap away.

![Books in progress, a page of Le Horla, the details of a book and the sleep screen](docs/screenshot.png)

*The interface is in French. Covers and illustrations in the screenshot: public
domain, via Wikimedia Commons.*

## Features

- EPUB reading with French hyphenation, justified text, footnotes shown at the
  bottom of the page, table of contents and time left in the chapter
- Highlighting with a finger, across pages, and a list of highlights per book
- Definitions from the French dictionary installed on the Kobo
- Library sorted by *In progress*, *To read*, *Read* and *Authors*, with search
- Offline catalog of 56,000 public-domain books from Project Gutenberg and
  Ebooks libres et gratuits, downloaded from the e-reader itself, with Wikisource
  and the Internet Archive searched online
- Sleep screen showing one of your highlights, the book cover, the current page
  or a photo
- Front light brightness and warmth, automatic white-on-black at night
- Wi-Fi menu, and USB file transfer without leaving the software
- Optional: manga (CBZ) and Obsidian notes, both off by default

Everything runs in a single program. No account, no telemetry, no server.

## Requirements

- Kobo Clara BW (model 391) with Kobo software 4.x. The installer refuses any
  other model.
- macOS, or Linux (not tested)
- [Go](https://go.dev/dl/) 1.27+, Python 3.10+ and `rsync`
- `KoboRoot.tgz` from
  [NickelMenu](https://github.com/pgaskin/NickelMenu/releases)

## Install

Connect the Kobo over USB, then run:

```sh
git clone https://github.com/clementchamalet/kobo-reader.git
cd kobo-reader
./install.sh /path/to/KoboRoot.tgz
```

Eject and unplug the Kobo. It restarts to finish the installation, then opens
the reader. Books are not modified, and the Kobo database is copied to
`backups/` first. Reading progress, finished books and highlights are
imported from the Kobo software.

To update, run `./install.sh` without an argument. If the Kobo is not mounted
on `/Volumes/KOBOeReader`, set its path with `KOBO=/path/to/disk`.

### Going back

- **Kobo software**: last line of the settings. *Au démarrage* selects which
  software opens when the e-reader starts.
- **If it freezes**: hold the power button for about ten seconds. After a failed
  start, the next one opens the Kobo software. Starting with the USB cable
  plugged in does the same.
- **Uninstall**: delete `.adds/liseuse` and `.adds/nm/liseuse` from the Kobo. The
  small startup script left on the system partition then does nothing.

## Usage

| Gesture | Action |
|---|---|
| Tap right or left | Next or previous page |
| Tap the centre | Menu |
| Hold, then drag | Highlight |
| Hold a word | Definition, or remove the highlight |
| Tap a footnote mark | Show the note |
| Tap the percentage | Time left in the chapter |
| Hold a book in a list | Book details |
| Power button | Sleep; hold two seconds to shut down |

To download a book, tap the magnifying glass, type a title or an author, then tap
*En ligne*. Results from the catalog appear at once, without a connection, then
those from Wikisource and the Internet Archive are added. Wi-Fi turns on only for
the search and the download, and turns off 40 seconds later.

## Settings

Optional files go in `.adds/liseuse/` on the Kobo:

| File | Content |
|---|---|
| `veilles/` | Portrait photos for the sleep screen, one picked at random |
| `sources.txt` | OPDS servers to search as well, one `name address` per line |
| `notes.txt` | GitHub repository of an Obsidian vault: `owner/repo [branch]` |
| `jeton` | GitHub token for that repository |

### Manga

Turn on *Mangas* in the settings to add a tab for CBZ files, grouped by series.
Double pages are shown whole, then right half, then left half.

### Obsidian notes

Turn on *Notes* to read, edit and create the notes of a vault stored on GitHub,
and to tick its tasks.

1. Write the repository in `notes.txt`. The branch defaults to `main`.
2. Create a fine-grained token limited to that repository, with *Contents: Read
   and write*, and save it as `jeton`. On the next start it moves to internal
   storage, out of reach of the USB drive.
3. Set *Notes* to *Oui*.

Changes are pushed in one commit when you leave the tab or when the e-reader goes
to sleep. A paragraph edited on both sides is kept in both versions.

If the vault has a folder named `Fiches de lecture` with at least one note in it,
each book gets its own note there, and your highlights are added to it.

## Layout

```
*.go            the application: layout engine, screens, library, network
kobo/           startup, launch and USB scripts for the Clara BW
tools/          import of the Kobo history, startup package
data/           fonts, hyphenation patterns, book catalog
```

Device access goes through the `Device` interface in `app.go`, implemented for
the Clara BW in `device_linux.go`. File names on the Kobo stay in
French, so that existing installations keep working.

## Limitations

- Clara BW only, French interface only
- No PDF, and no books protected by DRM
- Wi-Fi: no enterprise networks, WEP, WPA3-only networks or captive portals
- Downloads depend on the availability of the source websites

The software changes how the e-reader starts. Use it at your own risk.

## Credits

- Return to the Kobo software and USB transfer follow
  [KOReader](https://github.com/koreader/koreader) and
  [KoboUSBMS](https://github.com/koreader/KoboUSBMS)
- Launch menu: [NickelMenu](https://github.com/pgaskin/NickelMenu)
- Fonts: Literata and Atkinson Hyperlegible (SIL Open Font License)
- Hyphenation patterns: [hyph-utf8](http://www.hyphenation.org/tex) (MIT)
- `kobo/on-animator.sh` is adapted from the Kobo startup animation script

Not affiliated with Rakuten Kobo or Obsidian.

## License

Released under the [GNU AGPL v3](LICENSE). Fonts and hyphenation patterns keep
their own licenses, in `data/`.
