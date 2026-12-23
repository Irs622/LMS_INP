package lesson

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// objStmPDF hides objects (number -> body) in one compressed object stream.
func objStmPDF(t *testing.T, dictExtra string, layers int, objects ...string) string {
	t.Helper()
	var head, body strings.Builder
	for i, o := range objects {
		fmt.Fprintf(&head, "%d %d ", i+1, body.Len())
		body.WriteString(o + "\n")
	}
	data := []byte(head.String() + body.String())
	for range layers {
		var z bytes.Buffer
		w := zlib.NewWriter(&z)
		_, _ = w.Write(data)
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		data = z.Bytes()
	}
	filter := ""
	if layers > 0 {
		filter = "/Filter/FlateDecode"
	}
	return fmt.Sprintf("%%PDF-1.7\n50 0 obj\n<<%s/First %d/Length %d/N %d/Type/ObjStm%s>>stream\r\n%s\nendstream endobj\n",
		filter, head.Len(), len(data), len(objects), dictExtra, data)
}

func TestCheckPDFReadsObjectStreams(t *testing.T) {
	js := "<</S/JavaScript/JS(app.alert(1))>>"
	page := "<</Type/Page>>"
	for _, tc := range []struct {
		name, data string
		want       error
	}{
		{"plain objects", objStmPDF(t, "", 1, "<</Type/Catalog>>", page), nil},
		{"GoTo behind reference", objStmPDF(t, "", 1, "<</Type/Catalog/OpenAction 2 0 R>>", "<</S/GoTo/D[3 0 R/Fit]>>", page), nil},
		{"script", objStmPDF(t, "", 1, "<</Type/Catalog>>", js), errActivePDF},
		{"escaped script name", objStmPDF(t, "", 1, "<</S/J#61vaScript/JS(x)>>"), errActivePDF},
		{"URI behind reference", objStmPDF(t, "", 1, "<</OpenAction 2 0 R>>", "<</S/URI/URI(x)>>"), errActivePDF},
		{"harmless copy outside, URI inside", objStmPDF(t, "", 1, "<</OpenAction 2 0 R>>", "<</S/URI/URI(x)>>") + "2 0 obj [3 0 R/Fit]", errActivePDF},
		{"escaped type name", strings.Replace(objStmPDF(t, "", 1, js), "/ObjStm", "/Obj#53tm", 1), errActivePDF},
		{"compressed twice", objStmPDF(t, "", 2, js), errUnreadablePDF},
		{"predictor", objStmPDF(t, "/DecodeParms<</Predictor 12>>", 1, js), errUnreadablePDF},
		{"unknown filter", strings.Replace(objStmPDF(t, "", 1, js), "/FlateDecode", "/LZWDecode", 1), errUnreadablePDF},
		{"encrypted", objStmPDF(t, "", 1, page) + "trailer<</Encrypt 9 0 R>>", errProtectedPDF},
		{"uncompressed", objStmPDF(t, "", 0, "<</OpenAction 2 0 R>>", "[3 0 R/Fit]"), nil},
	} {
		err := checkPDF(strings.NewReader(tc.data), int64(len(tc.data)))
		if !errors.Is(err, tc.want) || tc.want == nil && err != nil {
			t.Errorf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestCheckPDFScansWholeFile(t *testing.T) {
	noise := make([]byte, 40<<20)
	rand.New(rand.NewSource(1)).Read(noise) // stands in for compressed images
	pdf := append([]byte("%PDF-1.7\n"), noise...)
	if err := checkPDF(bytes.NewReader(pdf), int64(len(pdf))); err != nil {
		t.Fatalf("binary data flagged as active: %v", err)
	}
	pdf = append(pdf, " <</S/JavaScript>>"...)
	if err := checkPDF(bytes.NewReader(pdf), int64(len(pdf))); !errors.Is(err, errActivePDF) {
		t.Fatalf("script at the end of a large file: err = %v", err)
	}
	// Names cut by a chunk boundary must still be found.
	for shift := pdfChunk - pdfOverlap - 20; shift < pdfChunk+20; shift += 7 {
		b := append(bytes.Repeat([]byte(" "), shift), "/JavaScript"...)
		if checkPDF(bytes.NewReader(b), int64(len(b))) == nil {
			t.Fatalf("name at offset %d missed", shift)
		}
	}
}

func TestCheckPDFNamesInProse(t *testing.T) {
	for _, tc := range []struct {
		body   string
		active bool
	}{
		{"<</Title(Belajar HTML/CSS/JavaScript)>>", false},
		{"<</Title(HTML/JavaScript 101 untuk pemula)>>", false},
		{"<</Title(Product/Launch)>>", false},
		{"<</S/JavaScript/JS(x)>>", true},
		{"<</S /JavaScript>>", true},
		{"<</S%c\n/JavaScript>>", true},
		{"<</#53/JavaScript>>", true},
		{"<</Names<</Dests 5 0 R/JavaScript 6 0 R>>>>", true},
		{"<</Names<</A/B/JavaScript%c\n6 0 R>>>>", true},
		{"<</Names<</A/B/JavaScript<</Names[]>>>>>>", true},
		{"<</S 7 0 R/JS(x)>> (HTML/JavaScript)", true},
		{"<</Title(x <</S/JavaScript/JS(y)>>)>>", true},
		{"<</Type/EmbeddedFile>>", true},
		{"<</Type/Filespec/EF<</F 9 0 R>>>>", true},
	} {
		for _, pdf := range []string{"%PDF-1.7\n1 0 obj\n" + tc.body, objStmPDF(t, "", 1, tc.body)} {
			err := checkPDF(strings.NewReader(pdf), int64(len(pdf)))
			if tc.active != errors.Is(err, errActivePDF) || !tc.active && err != nil {
				t.Errorf("%q: err = %v, want active = %v", tc.body, err, tc.active)
			}
		}
	}
}
