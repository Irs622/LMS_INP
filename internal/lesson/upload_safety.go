package lesson

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strings"
)

// Rejections that are about content, not file type. They carry their own text
// so instructors learn what to change instead of being told the extension is
// wrong.
var (
	errOfficeActive     = fmt.Errorf("%w: dokumen Office berisi makro, ActiveX, atau objek tertanam yang tidak diizinkan (hanya data grafik Excel .xlsx yang boleh tertanam)", ErrValidation)
	errOfficeExternal   = fmt.Errorf("%w: dokumen Office memuat konten dari luar berkas (misalnya template, gambar, atau video tertaut). Sematkan kontennya langsung; tautan biasa tetap diizinkan", ErrValidation)
	errOfficeUnsafeLink = fmt.Errorf("%w: dokumen Office berisi tautan dengan alamat yang tidak diizinkan. Gunakan tautan http, https, atau mailto", ErrValidation)
)

const (
	maxRelsBytes         = 1 << 20
	maxEmbeddedXLSXBytes = 10 << 20
)

// validateOOXMLZip checks more than entry presence: bounded entry count and
// total uncompressed size (zip-bomb), no absolute/escaping entry names, no
// macro/ActiveX payloads, no externally loaded parts, and
// [Content_Types].xml must actually declare the expected main part content
// type (a renamed zip with two planted entries is not a document).
//
// Embedded .xlsx workbooks (the data behind PowerPoint/Word charts) are
// accepted when allowEmbedded is set and pass this same validation themselves,
// without further nesting.
func validateOOXMLZip(ra io.ReaderAt, size int64, requiredEntry, mainContentType string, allowEmbedded bool) error {
	zr, err := zip.NewReader(ra, size)
	if err != nil || len(zr.File) == 0 || len(zr.File) > 2000 {
		return ErrInvalidFile
	}
	var totalUncompressed uint64
	// Cap expansion: at most ~20x the archive and 512 MiB absolute.
	expansionCap := uint64(size)*20 + (10 << 20)
	if expansionCap > 512<<20 {
		expansionCap = 512 << 20
	}
	var hasRequired bool
	var contentTypes *zip.File
	for _, f := range zr.File {
		name := f.Name
		if name == "" || strings.HasPrefix(name, "/") || strings.Contains(name, "\\") {
			return ErrInvalidFile
		}
		for _, seg := range strings.Split(name, "/") {
			if seg == ".." {
				return ErrInvalidFile
			}
		}
		totalUncompressed += f.UncompressedSize64
		if totalUncompressed > expansionCap {
			return ErrInvalidFile
		}
		lower := strings.ToLower(name)
		if strings.Contains(lower, "vbaproject") || strings.HasPrefix(lower, "word/macros/") ||
			strings.HasPrefix(lower, "xl/macrosheets/") || strings.Contains(lower, "/activex/") ||
			strings.HasSuffix(lower, ".bin") && strings.Contains(lower, "macro") {
			return errOfficeActive
		}
		if strings.Contains(lower, "/embeddings/") && !strings.HasSuffix(lower, "/") {
			if !allowEmbedded || !strings.HasSuffix(lower, ".xlsx") {
				return errOfficeActive
			}
			data, err := readZipEntry(f, maxEmbeddedXLSXBytes)
			if err != nil {
				return errOfficeActive
			}
			if err := validateOOXMLZip(bytes.NewReader(data), int64(len(data)), "xl/workbook.xml", "spreadsheetml.sheet.main", false); err != nil {
				if errors.Is(err, ErrInvalidFile) {
					return errOfficeActive
				}
				return err
			}
		}
		if strings.HasSuffix(lower, ".rels") {
			raw, err := readZipEntry(f, maxRelsBytes)
			if err != nil {
				return ErrInvalidFile
			}
			if err := checkRelationships(raw); err != nil {
				return err
			}
		}
		switch name {
		case "[Content_Types].xml":
			contentTypes = f
		case requiredEntry:
			hasRequired = true
		}
	}
	if !hasRequired || contentTypes == nil {
		return ErrInvalidFile
	}
	raw, err := readZipEntry(contentTypes, 1<<20)
	if err != nil {
		return ErrInvalidFile
	}
	ct := string(raw)
	if !strings.Contains(ct, mainContentType) || !strings.Contains(ct, "/"+requiredEntry) {
		return ErrInvalidFile
	}
	return nil
}

func readZipEntry(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrInvalidFile
	}
	return data, nil
}

// localFileRe matches a file on the author's own disk: a bare name ("Normal",
// "Anggaran.xlsx"), a relative or absolute path, or a drive path. Web addresses
// and network shares do not match.
var localFileRe = regexp.MustCompile(`^(?:(?:file:///)?[A-Za-z]:[\\/][^:]*|(?:file:///Users/|/)?[^:\\/%]+(?:/[^:\\/%]+)*)$`)

// isLocalFileLink reports whether an external relationship is a Word template
// or a linked Excel workbook on the author's own disk. Office records these in
// ordinary documents; on another computer they simply are not found.
func isLocalFileLink(relType, target string) bool {
	if !strings.HasSuffix(relType, "/relationships/attachedTemplate") &&
		!strings.HasSuffix(relType, "/relationships/externalLinkPath") &&
		!strings.Contains(relType, "/relationships/xlExternalLinkPath/") {
		return false
	}
	if decoded, err := url.PathUnescape(target); err == nil {
		target = decoded
	}
	return localFileRe.MatchString(target)
}

// checkRelationships allows an external relationship only when it is a plain
// hyperlink the reader has to click, or a template or workbook on the author's
// own disk. Everything else (remote template, linked image, OLE object, video)
// is fetched by Office on its own and is refused. The XML is parsed rather than searched so quoting or spacing
// variations cannot hide TargetMode.
func checkRelationships(raw []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return ErrInvalidFile
		}
		el, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		var relType, target string
		external := false
		for _, a := range el.Attr {
			switch strings.ToLower(a.Name.Local) {
			case "type":
				relType = strings.TrimSpace(a.Value)
			case "target":
				target = strings.TrimSpace(a.Value)
			case "targetmode":
				external = external || strings.EqualFold(strings.TrimSpace(a.Value), "external")
			}
		}
		if !external {
			continue
		}
		if isLocalFileLink(relType, target) {
			continue
		}
		if !strings.HasSuffix(relType, "/relationships/hyperlink") {
			return errOfficeExternal
		}
		if !safeDocumentLink(target) {
			return errOfficeUnsafeLink
		}
	}
}

// safeDocumentLink accepts web, mail, and phone links plus links relative to
// the document. UNC paths and file: links are refused: following them can leak
// Windows credentials.
func safeDocumentLink(target string) bool {
	if strings.HasPrefix(target, "//") || strings.Contains(target, `\`) {
		return false
	}
	scheme, _, hasScheme := strings.Cut(target, ":")
	if hasScheme && !strings.ContainsAny(scheme, "/?#") {
		switch strings.ToLower(scheme) {
		case "http", "https", "mailto", "tel":
			return true
		}
		return false
	}
	// Percent-encoding must not smuggle a UNC path past the check above.
	decoded, err := url.PathUnescape(target)
	return err != nil || !strings.HasPrefix(decoded, "//") && !strings.Contains(decoded, `\`)
}
