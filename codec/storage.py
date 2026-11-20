"""Bounded reader of the 32/64-bit documents used by Saby Container and Container64."""
from dataclasses import dataclass
import re
import struct
import zlib

CHUNK = 256 * 1024
MAX_TOC = 96 << 20
MAX_FORM = 64 << 20


@dataclass
class Blob:
    size: int
    spans: list

    def chunks(self, source):
        for pos, length in self.spans:
            source.seek(pos)
            while length:
                data = source.read(min(CHUNK, length))
                if not data:
                    raise ValueError("Оборван блок контейнера")
                yield data
                length -= len(data)

    def bytes(self, source, limit):
        if self.size > limit:
            raise ValueError("Превышен размер служебной записи контейнера")
        return b"".join(self.chunks(source))

    def plain(self, source, limit, *, prefix=None):
        inflater = zlib.decompressobj(-15)
        result = bytearray()
        for chunk in self.chunks(source):
            while chunk:
                data = inflater.decompress(chunk, CHUNK)
                result.extend(data)
                if prefix is not None and len(result) >= len(prefix) and not result.startswith(prefix):
                    return None
                if len(result) > limit or inflater.unused_data:
                    raise ValueError("Недопустимый размер или окончание потока метаданных")
                chunk = inflater.unconsumed_tail
        if not inflater.eof:
            raise ValueError("Оборван DEFLATE-поток")
        return bytes(result)


class Member:
    def __init__(self, source, start, end):
        self.start = start
        source.seek(start)
        head = source.read(20)
        if head[:8] == b"\xff"*8:
            self.width, header_size, self.marker = 8, 20, (1<<64)-1
        elif head[:4] == b"\xff\xff\xff\x7f":
            self.width, header_size, self.marker = 4, 16, (1<<31)-1
        else:
            raise ValueError("Неизвестная сигнатура CF/CFE")
        self.end = start + header_size
        self.entries = {}
        self.header_len = 3 * self.width * 2 + 7
        self.pattern = re.compile(rb"\r\n([a-fA-F0-9]{%d}) ([a-fA-F0-9]{%d}) ([a-fA-F0-9]{%d}) \r\n" % ((self.width*2,)*3))

        def document(offset, limit):
            seen, spans = set(), []
            left = None
            while True:
                pos = start + offset
                if pos < start+header_size or pos+self.header_len > end or pos in seen or len(seen) >= 1_000_000:
                    raise ValueError("Недопустимая цепочка страниц CF/CFE")
                seen.add(pos)
                source.seek(pos)
                match = self.pattern.fullmatch(source.read(self.header_len))
                if not match:
                    raise ValueError("Повреждён заголовок страницы")
                declared, capacity, nxt = [int(x,16) for x in match.groups()]
                if left is None:
                    size = left = declared
                    if size > min(limit, end-start):
                        raise ValueError("Недопустимая длина записи")
                data_pos = pos+self.header_len
                if data_pos+capacity > end:
                    raise ValueError("Страница выходит за границы контейнера")
                self.end = max(self.end, data_pos+capacity)
                n = min(left,capacity)
                spans.append((data_pos,n))
                left -= n
                if not left:
                    return Blob(size, spans)
                if not n or nxt == self.marker:
                    raise ValueError("Неполная цепочка страниц")
                offset = nxt

        toc = document(header_size,MAX_TOC).bytes(source,MAX_TOC)
        word = "I" if self.width==4 else "Q"
        for attr, data, marker in struct.iter_unpack("<"+word*3, toc):
            if marker != self.marker:
                raise ValueError("Повреждено оглавление CF/CFE")
            header = document(attr,8192).bytes(source,8192)
            name = header[20:].decode("utf-16-le").split("\0")[0]
            key = name.casefold()
            if not re.fullmatch(r"[\w.\-]+", name) or name in {".",".."} or key in self.entries:
                raise ValueError("Недопустимое или повторяющееся имя записи")
            self.entries[key] = (header, document(data,end-start))
        if not self.entries:
            raise ValueError("Пустой контейнер")

    def rewrite(self, source, output, edits):
        """Keep the preamble byte-exact and stream unchanged compressed documents."""
        source.seek(0)
        left = self.start
        while left:
            data=source.read(min(CHUNK,left))
            if not data:
                raise EOFError()
            output.write(data)
            left-=len(data)
        source.seek(self.start)
        fixed = 16 if self.width==4 else 20
        output.write(source.read(fixed))
        fmt = "<III" if self.width==4 else "<QQQ"
        toc_len = len(self.entries)*struct.calcsize(fmt)
        toc_offset = output.tell()
        def header(n):
            width=self.width*2
            return f"\r\n{n:0{width}x} {n:0{width}x} {self.marker:0{width}x} \r\n".encode("ascii")
        output.write(header(toc_len))
        output.seek(toc_len,1)
        toc=bytearray()
        for name,(attrs,blob) in self.entries.items():
            a=output.tell()-self.start
            output.write(header(len(attrs)))
            output.write(attrs)
            d=output.tell()-self.start
            if name in edits:
                patch = edits[name]
                output.write(header(len(patch)))
                output.write(patch)
            else:
                output.write(header(blob.size))
                for block in blob.chunks(source):
                    output.write(block)
            if max(a,d)>=self.marker:
                raise ValueError("Исчерпана адресация контейнера")
            toc.extend(struct.pack(fmt,a,d,self.marker))
        output.seek(toc_offset+self.header_len)
        output.write(toc)


def last_member(source):
    end=source.seek(0,2)
    first=Member(source,0,end)
    if first.end==end:
        return first
    second=Member(source,first.end,end)
    if first.width!=4 or second.width!=8 or second.end!=end:
        raise ValueError("Неподдерживаемая составная конфигурация")
    return second
