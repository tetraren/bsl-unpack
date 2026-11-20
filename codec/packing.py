"""Publish a Saby build only after a complete reread of its compressed members."""
import os
from pathlib import Path
from tempfile import TemporaryDirectory
import zlib


def verify_container(filename):
    from v8unpack.container_reader import detect_format
    size = filename.stat().st_size
    if not size:
        raise ValueError("Пустой контейнер")
    offset = 0
    members = []
    with filename.open("rb") as stream:
        while offset < size:
            if len(members) == 2:
                raise ValueError("Ожидался одно- или двухсекционный контейнер")
            member = detect_format(stream, offset)
            member.read(stream, offset)
            for entry in member.files.values():
                inflater = zlib.decompressobj(-15)
                for block in entry.data:
                    # Keep the expanded result of an individual inflate call bounded.
                    while block:
                        inflater.decompress(block, 256 * 1024)
                        if inflater.unused_data:
                            raise ValueError(f"Лишние байты в потоке {entry.name}")
                        block = inflater.unconsumed_tail
                if not inflater.eof or inflater.unused_data:
                    raise ValueError(f"Повреждён поток сжатых данных {entry.name}")
            if member.size <= 0 or offset + member.size > size:
                raise ValueError("Размер секции выходит за границы контейнера")
            offset += member.size
            members.append(set(member.files))
    required = {"configinfo"} if filename.suffix.lower() == ".cfe" else {"root", "version", "versions"}
    if not required.issubset(members[-1]):
        raise ValueError("Состав секции не соответствует расширению файла")


def pack(tree, destination, stages, *, replace=False, processes=1):
    from v8unpack import build
    destination = Path(destination)
    if destination.suffix.lower() not in {".cf", ".cfe"}:
        raise ValueError("Укажите выходной файл CF или CFE")
    if destination.exists() and not replace:
        raise FileExistsError(destination)
    with TemporaryDirectory(prefix=".bslunpack-tmp-", dir=destination.parent) as directory:
        candidate = Path(directory) / destination.name
        build(str(tree), str(candidate), temp_dir=str(stages), processes=processes)
        verify_container(candidate)
        with candidate.open("r+b") as output:
            os.fsync(output.fileno())
        if replace:
            os.replace(candidate, destination)
        elif os.name == "nt":
            os.rename(candidate, destination)
        else:
            os.link(candidate, destination)
