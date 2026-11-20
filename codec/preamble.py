"""Retain the first physical member of a compound CF, including its original directory records."""
import os
import shutil


FILE_NAME = "ContainerPreamble.bin"


def save_prefix(container, length, tree):
    if length == 0:
        return
    with open(container, "rb") as source, open(os.path.join(tree, FILE_NAME), "xb") as dest:
        while length:
            block = source.read(min(length, 256 * 1024))
            if not block:
                raise EOFError("Неполная преамбула CF")
            dest.write(block)
            length -= len(block)


def write_prefix(tree, dest):
    with open(os.path.join(tree, FILE_NAME), "rb") as source:
        shutil.copyfileobj(source, dest, 256 * 1024)
