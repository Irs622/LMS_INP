package lesson

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"unicode"
)

// This file refuses PDFs that carry scripts, automatic actions, or embedded
// files. It is a scanner, not a full PDF parser: it reads every name in the
// file, including names inside compressed object streams, and refuses object
// streams it cannot read instead of letting them through.

var (
	errActivePDF     = fmt.Errorf("%w: PDF berisi skrip, aksi otomatis, atau lampiran tertanam. Simpan ulang sebagai PDF biasa lalu unggah kembali", ErrValidation)
	errProtectedPDF  = fmt.Errorf("%w: PDF diproteksi sehingga isinya tidak dapat diperiksa. Simpan ulang tanpa proteksi kata sandi atau pembatasan izin lalu unggah kembali", ErrValidation)
	errUnreadablePDF = fmt.Errorf("%w: struktur PDF tidak dapat diperiksa. Buka PDF lalu simpan atau cetak ulang sebagai PDF, kemudian unggah kembali", ErrValidation)
)

const (
	pdfChunk = 64 << 10
	// pdfOverlap must exceed the longest name: 127 characters, each possibly
	// written as a three-byte #xx escape.
	pdfOverlap = 512
	// Decompression bounds per object stream and per file.
	maxObjStmBytes      = 32 << 20
	maxObjStmTotalBytes = 256 << 20
)

// checkPDF returns nil when the PDF has no active content.
func checkPDF(ra io.ReaderAt, size int64) error {
	doc := &pdfScan{ra: ra, size: size}
	encrypted := false
	active := doc.scanNames(ra, size, func(name []byte, end int64) {
		switch string(name) {
		case "ObjStm":
			doc.objStms = append(doc.objStms, end)
		case "Encrypt":
			encrypted = true
		}
	})
	if active {
		return errActivePDF
	}
	if len(doc.objStms) > 0 {
		if encrypted {
			return errProtectedPDF
		}
		if err := doc.eachObjStm(func(s objStm) error {
			if doc.scanNames(bytes.NewReader(s.data), int64(len(s.data)), nil) {
				return errActivePDF
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, value := range doc.openActions {
		ok, err := doc.isNavigation(value)
		if err != nil {
			return err
		}
		if !ok {
			return errActivePDF
		}
	}
	return nil
}

type pdfScan struct {
	ra          io.ReaderAt
	size        int64
	objStms     []int64  // offsets just past each /ObjStm name
	openActions [][]byte // the start of every /OpenAction value
}

// scanNames visits every name in r and reports whether one of them marks
// active content. /OpenAction values are collected for a later check because
// most exporters use it harmlessly to select the first page.
func (d *pdfScan) scanNames(r io.ReaderAt, size int64, visit func(name []byte, end int64)) (active bool) {
	eachChunk(r, size, func(chunk []byte, offset int64, last bool) bool {
		limit := len(chunk)
		if !last {
			limit -= pdfOverlap // names starting later are seen by the next chunk
		}
		for i := 0; i < limit; {
			j := bytes.IndexByte(chunk[i:limit], '/')
			if j < 0 {
				break
			}
			name, n := readPDFName(chunk[i+j+1:])
			start := offset + int64(i+j)
			i += j + 1 + n
			end := offset + int64(i)
			switch string(name) {
			case "JavaScript", "Launch", "EmbeddedFile", "EmbeddedFiles", "RichMedia", "Rendition":
				if !isProseName(r, size, start, end) {
					active = true
					return false
				}
			case "EF":
				if v := readPDFOperand(r, size, end); bytes.HasPrefix(v, []byte("<<")) || pdfRefRe.Match(v) {
					active = true
					return false
				}
			case "S", "Subtype":
				// No ordinary writer stores these names indirectly; doing so
				// would hide the action type from the check above.
				if pdfRefRe.Match(readPDFOperand(r, size, end)) {
					active = true
					return false
				}
			case "XFA":
				// Three letters turn up by chance in compressed image
				// data, so require a value that can follow the key.
				if v := readPDFValue(r, size, end); bytes.HasPrefix(v, []byte("[")) || pdfRefRe.Match(v) {
					active = true
					return false
				}
			case "OpenAction":
				d.openActions = append(d.openActions, readPDFValue(r, size, end))
			}
			if visit != nil {
				visit(name, end)
			}
		}
		return true
	})
	return active
}

// isProseName reports whether the name at [start, end) is just text with a
// slash, such as the title "HTML/CSS/JavaScript". It does not track string
// parentheses, because a crafted object offset may point inside a string.
// Instead the bytes around the name must be unable to give it a meaning: it is
// neither a key with a dictionary or reference value, nor the value of a key
// that selects a type. Anything unclear is not prose.
func isProseName(r io.ReaderAt, size, start, end int64) bool {
	if v := readPDFOperand(r, size, end); bytes.HasPrefix(v, []byte("<<")) || pdfRefRe.Match(v) {
		return false
	}
	from := max(0, start-128)
	before := make([]byte, start-from)
	if n, _ := r.ReadAt(before, from); n < len(before) {
		return false
	}
	i := len(before)
	for i > 0 && !isPDFSpace(before[i-1]) && bytes.IndexByte([]byte("()<>[]{}/%"), before[i-1]) < 0 {
		i--
	}
	if i == 0 || i == len(before) {
		return false
	}
	word := before[i:]
	if before[i-1] == '/' {
		name, _ := readPDFName(word)
		switch string(name) {
		case "S", "Type", "Subtype":
			return false
		}
		return true
	}
	switch string(word) {
	case "R", "obj", "endobj", "stream", "endstream", "true", "false", "null":
		return false
	}
	return bytes.ContainsFunc(word, unicode.IsLetter)
}

// readPDFOperand is readPDFValue with comments treated as white space.
func readPDFOperand(r io.ReaderAt, size, offset int64) []byte {
	v := readPDFValue(r, size, offset)
	if bytes.IndexByte(v[:min(len(v), 64)], '%') < 0 {
		return v
	}
	return bytes.TrimLeft(pdfCommentRe.ReplaceAll(v, []byte(" ")), " \t\r\n\f\x00")
}

// eachChunk calls visit with chunks overlapping by pdfOverlap bytes until it
// returns false.
func eachChunk(r io.ReaderAt, size int64, visit func(chunk []byte, offset int64, last bool) bool) {
	buf := make([]byte, min(size, pdfChunk))
	for offset := int64(0); offset < size; offset += pdfChunk - pdfOverlap {
		n, err := r.ReadAt(buf[:min(size-offset, pdfChunk)], offset)
		last := err != nil || offset+int64(n) >= size
		if n > 0 && !visit(buf[:n], offset, last) || last {
			return
		}
	}
}

// readPDFName reads the name after a slash, resolving #xx escapes, and returns
// it with the number of bytes consumed.
func readPDFName(b []byte) (name []byte, n int) {
	escaped := false
	for n < len(b) && n < pdfOverlap && !isPDFSpace(b[n]) && bytes.IndexByte([]byte("()<>[]{}/%"), b[n]) < 0 {
		escaped = escaped || b[n] == '#'
		n++
	}
	if !escaped {
		return b[:n], n
	}
	for i := 0; i < n; i++ {
		if b[i] == '#' && i+2 < n {
			if v, err := strconv.ParseUint(string(b[i+1:i+3]), 16, 8); err == nil {
				name = append(name, byte(v))
				i += 2
				continue
			}
		}
		name = append(name, b[i])
	}
	return name, n
}

func isPDFSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == 0
}

func readPDFValue(r io.ReaderAt, size, offset int64) []byte {
	if offset < 0 || offset >= size {
		return nil
	}
	buf := make([]byte, min(size-offset, 1024))
	n, _ := r.ReadAt(buf, offset)
	return bytes.TrimLeft(buf[:n], " \t\r\n\f\x00")
}

var (
	pdfCommentRe = regexp.MustCompile(`%[^\r\n]*[\r\n]`)
	pdfRefRe     = regexp.MustCompile(`^0*(\d{1,10})[\s\x00]+0*(\d{1,5})[\s\x00]+R(?:[^A-Za-z0-9]|$)`)
	objStmFirst  = regexp.MustCompile(`/First[\s\x00]+(\d{1,9})`)
	objStmCount  = regexp.MustCompile(`/N[\s\x00]+(\d{1,9})`)
	pdfObjHeadRe = regexp.MustCompile(`\d[\s\x00]+\d+[\s\x00]+obj[\s\x00]*<<`)
)

// objStm is one decoded object stream.
type objStm struct {
	data    []byte
	first   int
	objects map[int64][]int // object number -> offsets relative to first
}

func (d *pdfScan) eachObjStm(visit func(objStm) error) error {
	budget := int64(maxObjStmTotalBytes)
	for _, at := range d.objStms {
		s, err := d.readObjStm(at)
		if err != nil {
			return err
		}
		if budget -= int64(len(s.data)); budget < 0 {
			return errUnreadablePDF
		}
		if err := visit(s); err != nil {
			return err
		}
	}
	return nil
}

// readObjStm decodes the object stream whose dictionary contains offset at.
func (d *pdfScan) readObjStm(at int64) (objStm, error) {
	const window = 2048
	from := max(0, at-window)
	buf := make([]byte, min(d.size-from, 2*window))
	n, _ := d.ra.ReadAt(buf, from)
	buf = buf[:n]
	pos := int(at - from)

	heads := pdfObjHeadRe.FindAllIndex(buf[:min(pos, n)], -1)
	streamAt := bytes.Index(buf[min(pos, n):], []byte("stream"))
	if len(heads) == 0 || streamAt < 0 {
		return objStm{}, errUnreadablePDF
	}
	dict := buf[heads[len(heads)-1][0] : pos+streamAt]
	start := pos + streamAt + len("stream")
	if start < n && buf[start] == '\r' {
		start++
	}
	if start < n && buf[start] == '\n' {
		start++
	}

	// Only a single plain Flate filter is understood; every common writer
	// uses exactly that.
	flate, other := 0, false
	(&pdfScan{}).scanNames(bytes.NewReader(dict), int64(len(dict)), func(name []byte, _ int64) {
		switch string(name) {
		case "FlateDecode", "Fl":
			flate++
		case "DecodeParms", "DP", "Crypt", "F", "FFilter":
			other = true
		}
	})
	if flate > 1 || other {
		return objStm{}, errUnreadablePDF
	}
	var src io.Reader = io.NewSectionReader(d.ra, from+int64(start), d.size-from-int64(start))
	if flate == 1 {
		zr, err := zlib.NewReader(src)
		if err != nil {
			return objStm{}, errUnreadablePDF
		}
		defer zr.Close()
		src = zr
	} else {
		// Unfiltered: the plain scan already saw the names, this only needs
		// the header and the objects behind it.
		src = io.LimitReader(src, 1<<20)
	}
	// A damaged tail is tolerated like viewers do; what was decoded is checked.
	data, _ := io.ReadAll(io.LimitReader(src, maxObjStmBytes+1))
	if len(data) > maxObjStmBytes {
		return objStm{}, errUnreadablePDF
	}

	first, ok1 := matchInt(objStmFirst, dict)
	count, ok2 := matchInt(objStmCount, dict)
	if !ok1 || !ok2 || first > len(data) {
		return objStm{}, errUnreadablePDF
	}
	// The header is "number offset" pairs. Requiring it to parse also proves
	// that the data was fully decoded.
	fields := bytes.FieldsFunc(data[:first], func(r rune) bool { return r < 128 && isPDFSpace(byte(r)) })
	if len(fields) < 2*count {
		return objStm{}, errUnreadablePDF
	}
	s := objStm{data: data, first: first, objects: make(map[int64][]int, count)}
	for i := 0; i < count; i++ {
		num, err1 := strconv.ParseInt(string(fields[2*i]), 10, 64)
		off, err2 := strconv.Atoi(string(fields[2*i+1]))
		if err1 != nil || err2 != nil || off < 0 {
			return objStm{}, errUnreadablePDF
		}
		s.objects[num] = append(s.objects[num], off)
	}
	return s, nil
}

func matchInt(re *regexp.Regexp, b []byte) (int, bool) {
	m := re.FindSubmatch(b)
	if m == nil {
		return 0, false
	}
	v, err := strconv.Atoi(string(m[1]))
	return v, err == nil
}

// isNavigation reports whether an /OpenAction value only selects the initial
// page or zoom, directly or through an indirect reference. Every definition of
// a referenced object must be harmless, because an incremental update may
// redefine it later in the file.
func (d *pdfScan) isNavigation(value []byte) (bool, error) {
	ref := pdfRefRe.FindSubmatch(value)
	if ref == nil {
		return isNavigationValue(value), nil
	}
	num, err := strconv.ParseInt(string(ref[1]), 10, 64)
	if err != nil {
		return false, nil
	}
	found, safe := false, true
	check := func(v []byte) {
		found = true
		safe = safe && isNavigationValue(v)
	}
	head := regexp.MustCompile(`(?:^|[^0-9])0*` + strconv.FormatInt(num, 10) + `[\s\x00]+\d+[\s\x00]+obj`)
	eachChunk(d.ra, d.size, func(chunk []byte, offset int64, _ bool) bool {
		for _, m := range head.FindAllIndex(chunk, -1) {
			if m[0] == 0 && offset > 0 {
				continue // may be cut mid-number; the previous chunk saw it whole
			}
			check(readPDFValue(d.ra, d.size, offset+int64(m[1])))
		}
		return safe
	})
	if safe {
		if err := d.eachObjStm(func(s objStm) error {
			for _, off := range s.objects[num] {
				check(readPDFValue(bytes.NewReader(s.data), int64(len(s.data)), int64(s.first+off)))
			}
			return nil
		}); err != nil {
			return false, err
		}
	}
	return found && safe, nil
}

// isNavigationValue accepts a destination array or a GoTo action dictionary.
// Names are allow-listed so another action type cannot hide next to a decoy.
func isNavigationValue(value []byte) bool {
	if bytes.HasPrefix(value, []byte("[")) {
		return true
	}
	end := pdfDictEnd(value)
	if end < 0 {
		return false
	}
	dict := value[:end]
	hasGoTo, afterD := false, false
	for i := 0; i < len(dict); {
		j := bytes.IndexByte(dict[i:], '/')
		if j < 0 {
			break
		}
		name, n := readPDFName(dict[i+j+1:])
		i += j + 1 + n
		if afterD { // a named destination may have any name
			afterD = false
			continue
		}
		switch string(name) {
		case "GoTo":
			hasGoTo = true
		case "D":
			afterD = bytes.HasPrefix(bytes.TrimLeft(dict[i:], " \t\r\n\f\x00"), []byte("/"))
		case "Type", "Action", "S", "SD", "XYZ", "Fit", "FitH", "FitV", "FitR", "FitB", "FitBH", "FitBV":
		default:
			return false
		}
	}
	return hasGoTo
}

// pdfDictEnd returns the length of the dictionary at the start of value, or -1.
func pdfDictEnd(value []byte) int {
	if !bytes.HasPrefix(value, []byte("<<")) {
		return -1
	}
	depth := 0
	for i := 0; i+1 < len(value); i++ {
		switch string(value[i : i+2]) {
		case "<<":
			depth++
			i++
		case ">>":
			depth--
			i++
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}
