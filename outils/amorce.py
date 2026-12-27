"""Fabrique le KoboRoot.tgz qui ouvre la liseuse au démarrage : amorce.py <dossier kobo> <sortie> [KoboRoot.tgz de NickelMenu]"""
import io
import sys
import tarfile
from pathlib import Path

FICHIERS = {'on-animator.sh': ('etc/init.d/on-animator.sh', 0o755), '99-liseuse.rules': ('etc/udev/rules.d/99-liseuse.rules', 0o644),
            'amorce.sh': ('usr/local/liseuse/amorce.sh', 0o755)}


def ajouter(t: tarfile.TarFile, nom: str, mode: int, b: bytes | None) -> None:
    i = tarfile.TarInfo(f'./{nom}')
    i.mode, i.uname, i.gname = mode, 'root', 'root'
    if b is None:
        i.type = tarfile.DIRTYPE
    else:
        i.size = len(b)
    t.addfile(i, None if b is None else io.BytesIO(b))


dossier, sortie, *menu = sys.argv[1:]
with tarfile.open(sortie, 'w:gz', format=tarfile.GNU_FORMAT) as t:
    for m in menu:
        with tarfile.open(m) as x:
            for i in x:
                t.addfile(i, x.extractfile(i) if i.isfile() else None)
    ajouter(t, 'usr/local/liseuse', 0o755, None)
    for f, (nom, mode) in FICHIERS.items():
        ajouter(t, nom, mode, (Path(dossier) / f).read_bytes())
