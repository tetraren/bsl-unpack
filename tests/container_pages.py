"""Regression for a two-member CF whose 32-bit directory occupies multiple blocks."""
from pathlib import Path
from tempfile import TemporaryDirectory
import sys


def test(kernel, work):
    sys.path.insert(0, str(kernel))
    from v8unpack.container import Container, Container64
    from v8unpack.container_reader import extract
    with TemporaryDirectory(dir=work) as scratch:
        root = Path(scratch)
        first, second = root / "first", root / "second"
        first.mkdir()
        second.mkdir()
        for n in range(100):
            (first / f"item-{n}").write_bytes(str(n).encode())
        (second / "last").write_bytes(b"second member")
        binary = root / "compound.cf"
        with binary.open("w+b") as dst:
            Container().build(dst, first, nested=True)
            start = dst.seek(0, 2)
            Container64().build(dst, second, nested=True, offset=start)
        dest = root / "decoded"
        size = extract(str(binary), str(dest), deflate=False, recursive=False)
        assert size == start, (size, start)
        for n in range(100):
            assert (dest / "0" / f"item-{n}").read_bytes() == str(n).encode()
        assert (dest / "1" / "last").read_bytes() == b"second member"


if __name__ == "__main__":
    test(Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve())
