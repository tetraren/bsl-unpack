// Package codec provides native Go CF/CFE container inspection, 8.5.1 form
// normalization, streaming ibcmd-rs execution, and XML post-processing.
package codec

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	chunkSize = 256 * 1024
	maxTOC    = 96 << 20
	maxForm   = 64 << 20
)

// Span is a contiguous byte range inside the container file.
type Span struct {
	Pos int64
	Len int64
}

// Blob is a logical document made of one or more page spans.
type Blob struct {
	Size  int64
	Spans []Span
}

// Reader returns a sequential reader over the blob's raw (compressed) bytes.
func (b *Blob) Reader(r io.ReaderAt) io.Reader {
	readers := make([]io.Reader, len(b.Spans))
	for i, sp := range b.Spans {
		readers[i] = io.NewSectionReader(r, sp.Pos, sp.Len)
	}
	return io.MultiReader(readers...)
}

// RawBytes reads the blob's raw bytes up to limit.
func (b *Blob) RawBytes(r io.ReaderAt, limit int64) ([]byte, error) {
	if b.Size > limit {
		return nil, errors.New("превышен размер служебной записи контейнера")
	}
	out := make([]byte, b.Size)
	off := int64(0)
	for _, sp := range b.Spans {
		n, err := r.ReadAt(out[off:off+sp.Len], sp.Pos)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if int64(n) != sp.Len {
			return nil, errors.New("оборван блок контейнера")
		}
		off += sp.Len
	}
	return out, nil
}

// InflatePrefix decompresses at most n bytes from the raw-deflate blob.
func (b *Blob) InflatePrefix(r io.ReaderAt, n int) ([]byte, error) {
	fr := flate.NewReader(b.Reader(r))
	defer fr.Close()
	buf := make([]byte, n)
	read := 0
	for read < n {
		k, err := fr.Read(buf[read:])
		read += k
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return buf[:read], nil
}

// Inflate decompresses the entire raw-deflate blob up to limit bytes.
func (b *Blob) Inflate(r io.ReaderAt, limit int64) ([]byte, error) {
	fr := flate.NewReader(b.Reader(r))
	defer fr.Close()
	lr := io.LimitReader(fr, limit+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, fmt.Errorf("оборван DEFLATE-поток: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, errors.New("недопустимый размер или окончание потока метаданных")
	}
	return data, nil
}

// Entry is a named container entry with its raw attribute header and data blob.
type Entry struct {
	Name   string
	Header []byte
	Blob   Blob
}

// Member represents a 32-bit or 64-bit V8 container member.
type Member struct {
	Start     int64
	End       int64
	Width     int // 4 or 8 bytes per address word
	HeaderLen int
	Marker    uint64
	Order     []string // lowercase keys in TOC order
	Entries   map[string]Entry
}

var validEntryName = regexp.MustCompile(`^[\p{L}\p{N}_.\-]+$`)

func parsePageHeader(buf []byte, width int) (declared, capacity, next uint64, ok bool) {
	hexDigits := width * 2
	if len(buf) != 3*hexDigits+7 {
		return 0, 0, 0, false
	}
	if buf[0] != '\r' || buf[1] != '\n' ||
		buf[2+hexDigits] != ' ' ||
		buf[3+2*hexDigits] != ' ' ||
		buf[4+3*hexDigits] != ' ' ||
		buf[5+3*hexDigits] != '\r' ||
		buf[6+3*hexDigits] != '\n' {
		return 0, 0, 0, false
	}
	var err error
	declared, err = strconv.ParseUint(string(buf[2:2+hexDigits]), 16, 64)
	if err != nil {
		return 0, 0, 0, false
	}
	capacity, err = strconv.ParseUint(string(buf[3+hexDigits:3+2*hexDigits]), 16, 64)
	if err != nil {
		return 0, 0, 0, false
	}
	next, err = strconv.ParseUint(string(buf[4+2*hexDigits:4+3*hexDigits]), 16, 64)
	if err != nil {
		return 0, 0, 0, false
	}
	return declared, capacity, next, true
}

func decodeUTF16LEName(raw []byte) string {
	n := len(raw) / 2
	u16 := make([]uint16, 0, n)
	for i := 0; i+1 < len(raw); i += 2 {
		v := binary.LittleEndian.Uint16(raw[i : i+2])
		if v == 0 {
			break
		}
		u16 = append(u16, v)
	}
	return string(utf16.Decode(u16))
}

func parseMember(r io.ReaderAt, start, end int64) (*Member, error) {
	var head [20]byte
	n, err := r.ReadAt(head[:], start)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if n < 16 {
		return nil, errors.New("неизвестная сигнатура CF/CFE")
	}
	m := &Member{
		Start:   start,
		Entries: make(map[string]Entry),
	}
	var headerSize int64
	if bytes.Equal(head[:8], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}) {
		m.Width = 8
		headerSize = 20
		m.Marker = ^uint64(0)
	} else if bytes.Equal(head[:4], []byte{0xff, 0xff, 0xff, 0x7f}) {
		m.Width = 4
		headerSize = 16
		m.Marker = (1 << 31) - 1
	} else {
		return nil, errors.New("неизвестная сигнатура CF/CFE")
	}
	m.End = start + headerSize
	m.HeaderLen = 3*m.Width*2 + 7
	hdrBuf := make([]byte, m.HeaderLen)

	readDocument := func(offset uint64, limit int64) (Blob, error) {
		seen := make(map[int64]struct{}, 4)
		var spans []Span
		var size, left int64
		first := true
		for {
			if offset > uint64(end-start) {
				return Blob{}, errors.New("недопустимая цепочка страниц CF/CFE")
			}
			pos := start + int64(offset)
			if pos < start+headerSize || pos+int64(m.HeaderLen) > end || len(seen) >= 1_000_000 {
				return Blob{}, errors.New("недопустимая цепочка страниц CF/CFE")
			}
			if _, dup := seen[pos]; dup {
				return Blob{}, errors.New("недопустимая цепочка страниц CF/CFE")
			}
			seen[pos] = struct{}{}
			if _, err := r.ReadAt(hdrBuf, pos); err != nil {
				return Blob{}, errors.New("повреждён заголовок страницы")
			}
			declared, capacity, nxt, ok := parsePageHeader(hdrBuf, m.Width)
			if !ok {
				return Blob{}, errors.New("повреждён заголовок страницы")
			}
			if first {
				first = false
				maxLen := limit
				if end-start < maxLen {
					maxLen = end - start
				}
				if declared > uint64(maxLen) {
					return Blob{}, errors.New("недопустимая длина записи")
				}
				size = int64(declared)
				left = size
			}
			dataPos := pos + int64(m.HeaderLen)
			if capacity > uint64(end-dataPos) {
				return Blob{}, errors.New("страница выходит за границы контейнера")
			}
			if pageEnd := dataPos + int64(capacity); pageEnd > m.End {
				m.End = pageEnd
			}
			take := left
			if int64(capacity) < take {
				take = int64(capacity)
			}
			spans = append(spans, Span{Pos: dataPos, Len: take})
			left -= take
			if left == 0 {
				return Blob{Size: size, Spans: spans}, nil
			}
			if take == 0 || nxt == m.Marker {
				return Blob{}, errors.New("неполная цепочка страниц")
			}
			offset = nxt
		}
	}

	tocBlob, err := readDocument(uint64(headerSize), maxTOC)
	if err != nil {
		return nil, err
	}
	tocBytes, err := tocBlob.RawBytes(r, maxTOC)
	if err != nil {
		return nil, err
	}
	stride := m.Width * 3
	if len(tocBytes)%stride != 0 {
		return nil, errors.New("повреждено оглавление CF/CFE")
	}
	for off := 0; off < len(tocBytes); off += stride {
		var attr, dataOff, marker uint64
		if m.Width == 4 {
			attr = uint64(binary.LittleEndian.Uint32(tocBytes[off : off+4]))
			dataOff = uint64(binary.LittleEndian.Uint32(tocBytes[off+4 : off+8]))
			marker = uint64(binary.LittleEndian.Uint32(tocBytes[off+8 : off+12]))
		} else {
			attr = binary.LittleEndian.Uint64(tocBytes[off : off+8])
			dataOff = binary.LittleEndian.Uint64(tocBytes[off+8 : off+16])
			marker = binary.LittleEndian.Uint64(tocBytes[off+16 : off+24])
		}
		if marker != m.Marker {
			return nil, errors.New("повреждено оглавление CF/CFE")
		}
		headerBlob, err := readDocument(attr, 8192)
		if err != nil {
			return nil, err
		}
		header, err := headerBlob.RawBytes(r, 8192)
		if err != nil {
			return nil, err
		}
		if len(header) < 20 {
			return nil, errors.New("повреждён заголовок записи CF/CFE")
		}
		name := decodeUTF16LEName(header[20:])
		key := strings.ToLower(name)
		if !validEntryName.MatchString(name) || name == "." || name == ".." {
			return nil, errors.New("недопустимое или повторяющееся имя записи")
		}
		if _, dup := m.Entries[key]; dup {
			return nil, errors.New("недопустимое или повторяющееся имя записи")
		}
		dataBlob, err := readDocument(dataOff, end-start)
		if err != nil {
			return nil, err
		}
		m.Order = append(m.Order, key)
		m.Entries[key] = Entry{Name: name, Header: header, Blob: dataBlob}
	}
	if len(m.Entries) == 0 {
		return nil, errors.New("пустой контейнер")
	}
	return m, nil
}

// LastMember reads the active container member (handling 32-bit preamble + 64-bit payload).
func LastMember(r io.ReaderAt, fileSize int64) (*Member, error) {
	first, err := parseMember(r, 0, fileSize)
	if err != nil {
		return nil, err
	}
	if first.End == fileSize {
		return first, nil
	}
	second, err := parseMember(r, first.End, fileSize)
	if err != nil {
		return nil, err
	}
	if first.Width != 4 || second.Width != 8 || second.End != fileSize {
		return nil, errors.New("неподдерживаемая составная конфигурация")
	}
	return second, nil
}

func formatPageHeader(n uint64, width int, marker uint64) []byte {
	w := width * 2
	return []byte(fmt.Sprintf("\r\n%0*x %0*x %0*x \r\n", w, n, w, n, w, marker))
}

// Rewrite copies the container to w, preserving the preamble byte-exact and
// replacing only entries present in edits (with raw-deflated payloads).
func (m *Member) Rewrite(r io.ReaderAt, w io.WriteSeeker, edits map[string][]byte) error {
	buf := make([]byte, chunkSize)
	if m.Start > 0 {
		if _, err := io.CopyBuffer(w, io.NewSectionReader(r, 0, m.Start), buf); err != nil {
			return err
		}
	}
	fixed := int64(16)
	if m.Width == 8 {
		fixed = 20
	}
	if _, err := io.CopyBuffer(w, io.NewSectionReader(r, m.Start, fixed), buf); err != nil {
		return err
	}
	stride := m.Width * 3
	tocLen := uint64(len(m.Order) * stride)
	tocOffset, err := w.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err := w.Write(formatPageHeader(tocLen, m.Width, m.Marker)); err != nil {
		return err
	}
	if _, err := w.Seek(int64(tocLen), io.SeekCurrent); err != nil {
		return err
	}
	toc := make([]byte, 0, tocLen)
	var rec [24]byte
	for _, key := range m.Order {
		entry := m.Entries[key]
		cur, err := w.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		attrOff := uint64(cur - m.Start)
		if _, err := w.Write(formatPageHeader(uint64(len(entry.Header)), m.Width, m.Marker)); err != nil {
			return err
		}
		if _, err := w.Write(entry.Header); err != nil {
			return err
		}
		cur, err = w.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		dataOff := uint64(cur - m.Start)
		if patch, ok := edits[key]; ok {
			if _, err := w.Write(formatPageHeader(uint64(len(patch)), m.Width, m.Marker)); err != nil {
				return err
			}
			if _, err := w.Write(patch); err != nil {
				return err
			}
		} else {
			if _, err := w.Write(formatPageHeader(uint64(entry.Blob.Size), m.Width, m.Marker)); err != nil {
				return err
			}
			if _, err := io.CopyBuffer(w, entry.Blob.Reader(r), buf); err != nil {
				return err
			}
		}
		if attrOff >= m.Marker || dataOff >= m.Marker {
			return errors.New("исчерпана адресация контейнера")
		}
		if m.Width == 4 {
			binary.LittleEndian.PutUint32(rec[0:4], uint32(attrOff))
			binary.LittleEndian.PutUint32(rec[4:8], uint32(dataOff))
			binary.LittleEndian.PutUint32(rec[8:12], uint32(m.Marker))
			toc = append(toc, rec[:12]...)
		} else {
			binary.LittleEndian.PutUint64(rec[0:8], attrOff)
			binary.LittleEndian.PutUint64(rec[8:16], dataOff)
			binary.LittleEndian.PutUint64(rec[16:24], m.Marker)
			toc = append(toc, rec[:24]...)
		}
	}
	if _, err := w.Seek(tocOffset+int64(m.HeaderLen), io.SeekStart); err != nil {
		return err
	}
	_, err = w.Write(toc)
	return err
}

// RawDeflate compresses data with raw DEFLATE (wbits=-15).
func RawDeflate(data []byte) ([]byte, error) {
	var out bytes.Buffer
	zw, err := flate.NewWriter(&out, flate.DefaultCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(data); err != nil {
		zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
