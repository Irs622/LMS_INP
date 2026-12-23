package lesson

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/jpeg"
	"strings"
	"testing"
)

const relBase = "http://schemas.openxmlformats.org/officeDocument/2006/relationships/"

func officeFile(t *testing.T, mainPart, mainType string, extra map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	add("[Content_Types].xml", `<Types><Override PartName="/`+mainPart+`" ContentType="application/vnd.openxmlformats-officedocument.`+mainType+`+xml"/></Types>`)
	add(mainPart, "<x/>")
	for name, body := range extra {
		add(name, body)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func rels(attrs string) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships><Relationship Id="rId1" ` + attrs + `/></Relationships>`
}

func TestOfficeUploadExternalRelationships(t *testing.T) {
	link := `Type="` + relBase + `hyperlink" `
	for _, tc := range []struct {
		name, attrs string
		want        error
	}{
		{"web link", link + `Target="https://inpartner.co.id/a?b=1&amp;c=2" TargetMode="External"`, nil},
		{"mail link", link + `Target="mailto:info@example.test" TargetMode="External"`, nil},
		{"relative link", link + `Target="lampiran.docx" TargetMode="External"`, nil},
		{"internal part", `Type="` + relBase + `image" Target="media/image1.png"`, nil},
		{"script link", link + `Target="javascript:alert(1)" TargetMode="External"`, errOfficeUnsafeLink},
		{"file link", link + `Target="file:///\\evil\share" TargetMode="External"`, errOfficeUnsafeLink},
		{"UNC link", link + `Target="\\evil\share" TargetMode="External"`, errOfficeUnsafeLink},
		{"encoded UNC link", link + `Target="%5C%5Cevil%5Cshare" TargetMode="External"`, errOfficeUnsafeLink},
		{"remote template", `Type="` + relBase + `attachedTemplate" Target="https://evil.test/t.dotm" TargetMode="External"`, errOfficeExternal},
		{"default template", `Type="` + relBase + `attachedTemplate" Target="Normal" TargetMode="External"`, nil},
		{"template on own disk", `Type="` + relBase + `attachedTemplate" Target="file:///C:\Users\a%20b\Templates\Laporan.dotx" TargetMode="External"`, nil},
		{"template on a share", `Type="` + relBase + `attachedTemplate" Target="file:///\\evil\s\t.dotm" TargetMode="External"`, errOfficeExternal},
		{"template on a share, short", `Type="` + relBase + `attachedTemplate" Target="//evil/t.dotm" TargetMode="External"`, errOfficeExternal},
		{"linked workbook", `Type="` + relBase + `externalLinkPath" Target="Data/Anggaran%20Kas.xlsx" TargetMode="External"`, nil},
		{"linked workbook on disk", `Type="` + relBase + `externalLinkPath" Target="file:///C:\Data\Anggaran.xlsx" TargetMode="External"`, nil},
		{"linked workbook on the web", `Type="` + relBase + `externalLinkPath" Target="https://evil.test/a.xlsx" TargetMode="External"`, errOfficeExternal},
		{"linked workbook on a share", `Type="` + relBase + `externalLinkPath" Target="file:///\\evil\s\a.xlsx" TargetMode="External"`, errOfficeExternal},
		{"linked workbook on an encoded share", `Type="` + relBase + `externalLinkPath" Target="%5C%5Cevil%5Cs%5Ca.xlsx" TargetMode="External"`, errOfficeExternal},
		{"linked image", `Type="` + relBase + `image" Target="https://evil.test/i.png" TargetMode="External"`, errOfficeExternal},
		{"odd quoting", `Type='` + relBase + `oleObject' Target='https://evil.test/o' TargetMode = 'external'`, errOfficeExternal},
	} {
		data := officeFile(t, "word/document.xml", "wordprocessingml.document.main",
			map[string]string{"word/_rels/document.xml.rels": rels(tc.attrs)})
		if _, _, err := ValidateAndDetectUpload("a.docx", data); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	broken := officeFile(t, "word/document.xml", "wordprocessingml.document.main",
		map[string]string{"word/_rels/document.xml.rels": "<Relationships><Rel"})
	if _, _, err := ValidateAndDetectUpload("a.docx", broken); err == nil {
		t.Error("unparseable relationships must be rejected")
	}
}

func TestOfficeUploadEmbeddedObjects(t *testing.T) {
	sheet := func(extra map[string]string) string {
		return string(officeFile(t, "xl/workbook.xml", "spreadsheetml.sheet.main", extra))
	}
	for _, tc := range []struct {
		name, entry, body string
		ok                bool
	}{
		{"chart workbook", "ppt/embeddings/Microsoft_Excel_Sheet1.xlsx", sheet(nil), true},
		{"fake workbook", "ppt/embeddings/a.xlsx", "MZ not a workbook", false},
		{"workbook with macro", "ppt/embeddings/a.xlsx", sheet(map[string]string{"xl/vbaProject.bin": "x"}), false},
		{"nested embedding", "ppt/embeddings/a.xlsx", sheet(map[string]string{"xl/embeddings/b.xlsx": sheet(nil)}), false},
		{"OLE object", "ppt/embeddings/oleObject1.bin", "x", false},
		{"macro", "ppt/vbaProject.bin", "x", false},
	} {
		data := officeFile(t, "ppt/presentation.xml", "presentationml.presentation.main", map[string]string{tc.entry: tc.body})
		if _, _, err := ValidateAndDetectUpload("a.pptx", data); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

func TestPDFOpenAction(t *testing.T) {
	pad := strings.Repeat("x", 70<<10) // push the object into another scan chunk
	for _, tc := range []struct {
		name, body string
		active     bool
	}{
		{"destination", "<</OpenAction[3 0 R/Fit]>>", false},
		{"destination with space", "<</OpenAction [3 0 R /XYZ null null 0]>>", false},
		{"inline GoTo", "<</OpenAction<</S/GoTo/D[3 0 R/Fit]>>>>", false},
		{"referenced GoTo", "<</OpenAction 9 0 R>>" + pad + "\n9 0 obj\n<< /Type /Action /S /GoTo /D [3 0 R /Fit] >>", false},
		{"referenced destination", "<</OpenAction 9 0 R>>\n9 0 obj [3 0 R /Fit]", false},
		{"inline URI", "<</OpenAction<</S/URI/URI(https://evil.test)>>>>", true},
		{"remote GoTo", "<</OpenAction<</S/GoToR/F(x.pdf)>>>>", true},
		{"chained action", "<</OpenAction<</S/GoTo/D[3 0 R/Fit]/Next 8 0 R>>>>", true},
		{"referenced submit", "<</OpenAction 9 0 R>>" + pad + "\n9 0 obj <</S/SubmitForm/F(x)>>", true},
		{"redefined object", "<</OpenAction 9 0 R>>\n9 0 obj [3 0 R /Fit]\n9 0 obj <</S/URI/URI(x)>>", true},
		{"decoy GoTo", "<</OpenAction<</S/URI/URI(x)/X<</S/GoTo>>>>>>", true},
		{"redefined with odd spacing", "<</OpenAction 9 0 R>>\n9 0 obj [3 0 R /Fit]\n9  0\nobj <</S/URI/URI(x)>>", true},
		{"named destination", "<</OpenAction<</S/GoTo/D/Bab1>>>>", false},
		{"other object number", "<</OpenAction 9 0 R>>\n19 0 obj [3 0 R /Fit]", true},
		{"unresolvable reference", "<</OpenAction 9 0 R>>", true},
		{"truncated", "<</OpenAction", true},
	} {
		data := "%PDF-1.7\n1 0 obj " + tc.body
		if err := checkPDF(strings.NewReader(data), int64(len(data))); (err != nil) != tc.active {
			t.Errorf("%s: err = %v, want active = %v", tc.name, err, tc.active)
		}
	}
}

func TestSanitizeMaterialImageAppliesOrientation(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 40, 20)), nil); err != nil {
		t.Fatalf("encode: %v", err)
	}
	raw := buf.Bytes()
	exif := []byte("Exif\x00\x00MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	seg := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(len(exif)+2))
	photo := bytes.Join([][]byte{raw[:2], seg, exif, raw[2:]}, nil)

	out, err := sanitizeMaterialImage(".jpg", bytes.NewReader(photo))
	if err != nil {
		t.Fatalf("sanitize: %v", err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil || cfg.Width != 20 || cfg.Height != 40 {
		t.Fatalf("got %dx%d err=%v, want 20x40", cfg.Width, cfg.Height, err)
	}
	if bytes.Contains(out, []byte("Exif")) {
		t.Fatal("EXIF metadata must be stripped")
	}
}
