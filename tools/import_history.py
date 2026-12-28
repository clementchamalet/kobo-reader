#!/usr/bin/env python3
"""Imports the history of the Kobo software: progress, reading time, finished books, highlights.

    python3 import_history.py KoboReader.sqlite <e-reader disk> <reader folder>

Reads the database without modifying it. To run once, after "liseuse prepare".
"""
import json
import pathlib
import posixpath
import re
import sqlite3
import sys
import zipfile
from datetime import datetime, timezone
from html import unescape
from unicodedata import normalize
from urllib.parse import unquote


def nfc(s):
    return normalize('NFC', s)


def date(s):
    try:
        return int(datetime.fromisoformat(s[:19]).replace(tzinfo=timezone.utc).timestamp())
    except (TypeError, ValueError):
        return 0


def spine(f):
    """Files of the book, in reading order."""
    with zipfile.ZipFile(f) as z:
        names = set(z.namelist())
        opf = re.search(r'full-path="([^"]+)"', z.read('META-INF/container.xml').decode('utf8', 'ignore'))[1]
        t = z.read(opf).decode('utf8', 'ignore')
    href = {}
    for i in re.findall(r'<(?:opf:)?item\s[^>]*>', t):
        a = dict(re.findall(r'([\w-]+)="([^"]*)"', i))
        if 'id' in a and 'href' in a:
            href[a['id']] = posixpath.normpath(posixpath.join(posixpath.dirname(opf), unquote(unescape(a['href']))))
    return [href[r] for r in re.findall(r'<(?:opf:)?itemref[^>]*?idref="([^"]+)"', t) if href.get(r) in names]


def main(database, disk, folder):
    disk, folder = pathlib.Path(disk), pathlib.Path(folder)
    c = sqlite3.connect(f'file:{database}?mode=ro', uri=True)
    library = json.loads((folder / 'biblio.json').read_text('utf8'))
    disk_names = {f: v['reel'] for f, v in library.items() if v.get('reel')}
    prefix = 'file:///mnt/onboard/'
    progress = {}
    for cid, bookmark, status, pct, seconds, seen in c.execute(
            'SELECT ContentID, ChapterIDBookmarked, ReadStatus, ___PercentRead, TimeSpentReading, DateLastRead FROM content WHERE ContentType=6'):
        f = nfc(cid.removeprefix(prefix))
        if not cid.startswith(prefix) or not status:
            continue
        s = {'etat': status, 'pct': pct or 0, 'temps': seconds or 0, 'vu': date(seen)}
        if status == 2:
            s['fini'], s['pct'] = date(seen), 100
        elif bookmark or pct:
            s['fichier'] = bookmark or '?'
        progress[f] = s
    passages, spines, unplaced = [], {}, 0
    for vol, cid, text, created in c.execute('SELECT VolumeID, ContentID, Text, DateCreated FROM Bookmark WHERE Text IS NOT NULL ORDER BY DateCreated'):
        f, text = nfc(vol.removeprefix(prefix)), nfc(' '.join(text.split()))
        if not text:
            continue
        if f not in spines:
            try:
                spines[f] = spine(disk / disk_names.get(f, f))
            except (OSError, KeyError, TypeError, zipfile.BadZipFile):
                spines[f] = []
        internal = unquote(re.sub(r'#.*$', '', re.sub(r'^.*?(?:#\(\d+\)|!!?)', '', cid[len(vol):])))
        rank = next((i for i, n in enumerate(spines[f]) if n == internal or n.endswith('/' + internal) or internal.endswith('/' + n)), -1)
        unplaced += rank < 0
        passages.append({'livre': f, 'chap': rank, 'debut': -1, 'fin': -1, 'texte': text, 'date': date(created)})
    state = json.loads((folder / 'etat.json').read_text('utf8')) if (folder / 'etat.json').exists() else {}
    state = {'texte': {'police': 0, 'taille': 19 * 0.5 / 72 * 300 * 402 / 1072, 'interligne': 1.5, 'marges': 7},
            'lumiere': {'intensite': 20, 'chaleur': 40, 'mode': 0}, 'veille': 15, **state, 'suivis': {**progress, **state.get('suivis', {})}}
    for name, v in (('biblio', library), ('etat', state), ('passages', passages)):
        (folder / f'{name}.json').write_text(json.dumps(v, ensure_ascii=False), 'utf8')
    print(len(progress), 'books started or read,', len(passages), 'passages,', unplaced, 'without a chapter')


if __name__ == '__main__':
    main(*sys.argv[1:4])
