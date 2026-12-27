#!/usr/bin/env python3
"""Reprend l'historique du logiciel Kobo : avancement, temps de lecture, livres lus, surlignages.

    python3 reprise.py KoboReader.sqlite <disque de la liseuse> <dossier de la liseuse>

Lit la base sans la modifier. À lancer une fois, après « liseuse preparer ».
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


def epine(f):
    """Fichiers du livre, dans l'ordre de lecture."""
    with zipfile.ZipFile(f) as z:
        noms = set(z.namelist())
        opf = re.search(r'full-path="([^"]+)"', z.read('META-INF/container.xml').decode('utf8', 'ignore'))[1]
        t = z.read(opf).decode('utf8', 'ignore')
    href = {}
    for i in re.findall(r'<(?:opf:)?item\s[^>]*>', t):
        a = dict(re.findall(r'([\w-]+)="([^"]*)"', i))
        if 'id' in a and 'href' in a:
            href[a['id']] = posixpath.normpath(posixpath.join(posixpath.dirname(opf), unquote(unescape(a['href']))))
    return [href[r] for r in re.findall(r'<(?:opf:)?itemref[^>]*?idref="([^"]+)"', t) if href.get(r) in noms]


def main(base, disque, dossier):
    disque, dossier = pathlib.Path(disque), pathlib.Path(dossier)
    c = sqlite3.connect(f'file:{base}?mode=ro', uri=True)
    biblio = json.loads((dossier / 'biblio.json').read_text('utf8'))
    reels = {f: v['reel'] for f, v in biblio.items() if v.get('reel')}
    prefixe = 'file:///mnt/onboard/'
    suivis = {}
    for cid, marque, statut, pct, temps, vu in c.execute(
            'SELECT ContentID, ChapterIDBookmarked, ReadStatus, ___PercentRead, TimeSpentReading, DateLastRead FROM content WHERE ContentType=6'):
        f = nfc(cid.removeprefix(prefixe))
        if not cid.startswith(prefixe) or not statut:
            continue
        s = {'etat': statut, 'pct': pct or 0, 'temps': temps or 0, 'vu': date(vu)}
        if statut == 2:
            s['fini'], s['pct'] = date(vu), 100
        elif marque or pct:
            s['fichier'] = marque or '?'
        suivis[f] = s
    passages, epines, sans = [], {}, 0
    for vol, cid, texte, cree in c.execute('SELECT VolumeID, ContentID, Text, DateCreated FROM Bookmark WHERE Text IS NOT NULL ORDER BY DateCreated'):
        f, texte = nfc(vol.removeprefix(prefixe)), nfc(' '.join(texte.split()))
        if not texte:
            continue
        if f not in epines:
            try:
                epines[f] = epine(disque / reels.get(f, f))
            except (OSError, KeyError, TypeError, zipfile.BadZipFile):
                epines[f] = []
        interne = unquote(re.sub(r'#.*$', '', re.sub(r'^.*?(?:#\(\d+\)|!!?)', '', cid[len(vol):])))
        rang = next((i for i, n in enumerate(epines[f]) if n == interne or n.endswith('/' + interne) or interne.endswith('/' + n)), -1)
        sans += rang < 0
        passages.append({'livre': f, 'chap': rang, 'debut': -1, 'fin': -1, 'texte': texte, 'date': date(cree)})
    etat = json.loads((dossier / 'etat.json').read_text('utf8')) if (dossier / 'etat.json').exists() else {}
    etat = {'texte': {'police': 0, 'taille': 19 * 0.5 / 72 * 300 * 402 / 1072, 'interligne': 1.5, 'marges': 7},
            'lumiere': {'intensite': 20, 'chaleur': 40, 'mode': 0}, 'veille': 15, **etat, 'suivis': {**suivis, **etat.get('suivis', {})}}
    for nom, v in (('biblio', biblio), ('etat', etat), ('passages', passages)):
        (dossier / f'{nom}.json').write_text(json.dumps(v, ensure_ascii=False), 'utf8')
    print(len(suivis), 'livres commencés ou lus,', len(passages), 'passages dont', sans, 'sans chapitre')


if __name__ == '__main__':
    main(*sys.argv[1:4])
