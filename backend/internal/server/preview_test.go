package server

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

type previewDTO struct {
	Kind      string `json:"kind"`
	Supported bool   `json:"supported"`
	Reason    string `json:"reason"`
	MimeType  string `json:"mime_type"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

func (c *client) preview(id string) (int, previewDTO) {
	c.t.Helper()
	var out struct {
		Preview previewDTO `json:"preview"`
	}
	st := c.call("GET", "/files/"+id+"/preview", nil, &out)
	return st, out.Preview
}

func zipOf(t *testing.T, entries map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range entries {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const wordHead = `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`

func docx(t *testing.T, paragraphs ...string) []byte {
	var b strings.Builder
	b.WriteString(wordHead)
	for _, p := range paragraphs {
		b.WriteString("<w:p><w:r><w:t>" + p + "</w:t></w:r></w:p>")
	}
	b.WriteString("</w:body></w:document>")
	return zipOf(t, map[string]string{"word/document.xml": b.String()})
}

func TestPreviewKindsAndSafeHandling(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	up := func(name string, data []byte) fileDTO { return alice.mustUpload("", name, data) }

	type want struct {
		kind, reason string
		supported    bool
	}
	odt := zipOf(t, map[string]string{"content.xml": `<?xml version="1.0"?><office:document-content
		xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0">
		<office:automatic-styles><text:junk>IGNORED</text:junk></office:automatic-styles>
		<office:body><office:text><text:h>Title</text:h><text:p>Hello <text:s/>ODT</text:p></office:text></office:body></office:document-content>`})

	cases := []struct {
		file fileDTO
		want want
	}{
		{up("pic.png", pngBytes(2000)), want{"image", "", true}},
		{up("doc.pdf", pdfBytes(2000)), want{"pdf", "", true}},
		{up("readme.md", []byte("# Title\nbody")), want{"text", "", true}},
		{up("page.html", []byte("<html><script>alert(1)</script></html>")), want{"text", "", true}},
		{up("logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"/>`)), want{"text", "", true}},
		{up("table.csv", []byte("a,b\n1,2\n")), want{"text", "", true}},
		{up("words.docx", docx(t, "Hello", "World")), want{"document", "", true}},
		{up("words.odt", odt), want{"document", "", true}},
		{up("blob.bin", randBytes(3000)), want{"none", "unsupported_type", false}},
		{up("sheet.xlsx", randBytes(3000)), want{"none", "unsupported_type", false}},
		{up("movie.mp4", randBytes(3000)), want{"none", "unsupported_type", false}},
		// Names and contents that disagree must never be shown as what the name claims.
		{up("binary.txt", randBytes(3000)), want{"none", "binary", false}},
		{up("fake.pdf", []byte("this is not a pdf, just text")), want{"none", "unsupported_type", false}},
		{up("fake.png", []byte("<html><script>alert(1)</script></html>")), want{"none", "unsupported_type", false}},
		{up("broken.docx", []byte("not a zip at all")), want{"none", "unreadable", false}},
	}
	for _, c := range cases {
		st, p := alice.preview(c.file.ID)
		if st != 200 || p.Kind != c.want.kind || p.Reason != c.want.reason || p.Supported != c.want.supported {
			t.Errorf("%s: %d %+v, want %+v", c.file.Name, st, p, c.want)
		}
	}

	_, p := alice.preview(cases[6].file.ID)
	if p.Text != "Hello\nWorld" {
		t.Errorf("docx text = %q", p.Text)
	}
	_, p = alice.preview(cases[7].file.ID)
	if p.Text != "Title\nHello  ODT" || strings.Contains(p.Text, "IGNORED") {
		t.Errorf("odt text = %q", p.Text)
	}
	// Active content comes back as inert text, never as a renderable type.
	_, p = alice.preview(cases[3].file.ID)
	if p.Text != "<html><script>alert(1)</script></html>" || p.MimeType == "image/svg+xml" {
		t.Errorf("html preview: %+v", p)
	}
}

func TestInlineServesOnlyVerifiedImagesAndPDFs(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	img, pdf := pngBytes(1500), pdfBytes(1500)
	fi := alice.mustUpload("", "pic.png", img)
	fp := alice.mustUpload("", "doc.pdf", pdf)

	st, got, h := alice.get("/files/" + fi.ID + "/inline")
	if st != 200 || !bytes.Equal(got, img) || h.Get("Content-Type") != "image/png" {
		t.Fatalf("image inline: %d %q", st, h.Get("Content-Type"))
	}
	if !strings.HasPrefix(h.Get("Content-Disposition"), "inline") || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.Contains(h.Get("Content-Security-Policy"), "sandbox") || !strings.Contains(h.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Errorf("image headers: %v", h)
	}
	st, got, h = alice.get("/files/" + fp.ID + "/inline")
	if st != 200 || !bytes.Equal(got, pdf) || h.Get("Content-Type") != "application/pdf" {
		t.Fatalf("pdf inline: %d %q", st, h.Get("Content-Type"))
	}
	if h.Get("X-Frame-Options") != "SAMEORIGIN" || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'self'") {
		t.Errorf("pdf must be frameable by this origin only: %v", h)
	}

	if st, part := alice.getRange("/files/"+fp.ID+"/inline", "bytes=0-99"); st != 206 || len(part) != 100 {
		t.Errorf("range: %d %d", st, len(part))
	}
	// Everything else is refused with 415 - it must be downloaded instead.
	for name, data := range map[string][]byte{
		"page.html": []byte("<html><script>alert(1)</script></html>"),
		"logo.svg":  []byte(`<svg onload="alert(1)"/>`),
		"fake.png":  []byte("<script>alert(1)</script>"),
		"fake.pdf":  []byte("plain text pretending to be a pdf"),
		"data.bin":  randBytes(200),
		"note.txt":  []byte("hello"),
	} {
		f := alice.mustUpload("", name, data)
		st, b, _ := alice.get("/files/" + f.ID + "/inline")
		if st != 415 || errCode(b) != "not_previewable" {
			t.Errorf("%s inline: %d %s", name, st, b)
		}
	}
}

func TestPreviewTruncatesLargeText(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "big.txt", bytes.Repeat([]byte("a"), 400_000))
	st, p := alice.preview(f.ID)
	if st != 200 || !p.Truncated || len(p.Text) != 256<<10 {
		t.Errorf("large text: %d truncated=%v len=%d", st, p.Truncated, len(p.Text))
	}
	// A multi-byte character cut by the limit must not produce invalid text.
	f = alice.mustUpload("", "wide.txt", bytes.Repeat([]byte("é"), 200_000))
	if _, p = alice.preview(f.ID); !p.Truncated || p.Kind != "text" || strings.ContainsRune(p.Text, '\uFFFD') {
		t.Errorf("rune split: kind=%s truncated=%v", p.Kind, p.Truncated)
	}
	small := alice.mustUpload("", "small.txt", []byte("tiny"))
	if _, p = alice.preview(small.ID); p.Truncated || p.Text != "tiny" {
		t.Errorf("small: %+v", p)
	}
}

func TestOfficePreviewResistsDecompressionBombs(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")

	bomb := zipOf(t, map[string]string{"word/document.xml": wordHead + "<w:p><w:r><w:t>" + strings.Repeat("A", 60<<20) + "</w:t></w:r></w:p></w:body></w:document>"})
	if len(bomb) > 1<<20 {
		t.Fatalf("test bomb is not small enough (%d)", len(bomb))
	}
	f := alice.mustUpload("", "bomb.docx", bomb)
	start := time.Now()
	st, p := alice.preview(f.ID)
	// Bounded, not refused: the start of the text is shown, flagged truncated.
	if st != 200 || p.Kind != "document" || !p.Truncated || len(p.Text) > 256<<10 || strings.Trim(p.Text, "A") != "" {
		t.Errorf("bomb: status %d kind=%s truncated=%v text length %d", st, p.Kind, p.Truncated, len(p.Text))
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("preview of a bomb took %v", d)
	}

	var many strings.Builder
	many.WriteString(wordHead)
	for i := 0; i < 60_000; i++ {
		fmt.Fprintf(&many, "<w:p><w:r><w:t>paragraph number %d</w:t></w:r></w:p>", i)
	}
	many.WriteString("</w:body></w:document>")
	f = alice.mustUpload("", "long.docx", zipOf(t, map[string]string{"word/document.xml": many.String()}))
	st, p = alice.preview(f.ID)
	if st != 200 || p.Kind != "document" || !p.Truncated || len(p.Text) > 256<<10 || !strings.HasPrefix(p.Text, "paragraph number 0\n") {
		t.Errorf("long document: %d kind=%s truncated=%v len=%d", st, p.Kind, p.Truncated, len(p.Text))
	}

	f = alice.mustUpload("", "hollow.docx", zipOf(t, map[string]string{"readme.txt": "no document here"}))
	if _, p = alice.preview(f.ID); p.Kind != "none" || p.Reason != "unreadable" {
		t.Errorf("hollow docx: %+v", p)
	}
	env.settle()
}

func TestPreviewRespectsOwnershipAndTrash(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	f := alice.mustUpload("", "pic.png", pngBytes(500))
	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	if st, _ := alice.preview(f.ID); st != 404 {
		t.Errorf("trashed preview: %d", st)
	}
	if st, _, _ := alice.get("/files/" + f.ID + "/inline"); st != 404 {
		t.Errorf("trashed inline: %d", st)
	}
	if st, _, _ := alice.get("/files/not-a-uuid/preview"); st != 404 {
		t.Errorf("bad id: %d", st)
	}
}
