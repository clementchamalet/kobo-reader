"""Builds the KoboRoot.tgz that opens the reader at startup: boot_package.py <kobo folder> <output> [NickelMenu KoboRoot.tgz]"""
import io
import sys
import tarfile
from pathlib import Path

FILES = {'on-animator.sh': ('etc/init.d/on-animator.sh', 0o755), '99-liseuse.rules': ('etc/udev/rules.d/99-liseuse.rules', 0o644),
         'amorce.sh': ('usr/local/liseuse/amorce.sh', 0o755)}


def add(t: tarfile.TarFile, name: str, mode: int, b: bytes | None) -> None:
    i = tarfile.TarInfo(f'./{name}')
    i.mode, i.uname, i.gname = mode, 'root', 'root'
    if b is None:
        i.type = tarfile.DIRTYPE
    else:
        i.size = len(b)
    t.addfile(i, None if b is None else io.BytesIO(b))


folder, output, *menu = sys.argv[1:]
with tarfile.open(output, 'w:gz', format=tarfile.GNU_FORMAT) as t:
    for m in menu:
        with tarfile.open(m) as x:
            for i in x:
                t.addfile(i, x.extractfile(i) if i.isfile() else None)
    add(t, 'usr/local/liseuse', 0o755, None)
    for f, (name, mode) in FILES.items():
        add(t, name, mode, (Path(folder) / f).read_bytes())
