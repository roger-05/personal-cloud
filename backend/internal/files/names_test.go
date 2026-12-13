package files

import (
	"strings"
	"testing"
)

func TestValidateName(t *testing.T) {
	good := []string{
		"a", "report.pdf", "My Photo (1).jpg", ".bashrc", "日本語.txt", "emoji 😀.md",
		"a..b", "...hidden", strings.Repeat("x", 255), "tab-free name",
	}
	for _, n := range good {
		if err := ValidateName(n); err != nil {
			t.Errorf("ValidateName(%q) = %v, want ok", n, err)
		}
	}
	bad := map[string]string{
		"empty":            "",
		"dot":              ".",
		"dotdot":           "..",
		"slash":            "a/b",
		"leading slash":    "/etc/passwd",
		"traversal":        "../../etc/passwd",
		"backslash":        `..\..\windows`,
		"nul":              "a\x00b",
		"newline":          "a\nb",
		"tab":              "a\tb",
		"del":              "a\x7fb",
		"too long":         strings.Repeat("x", 256),
		"too long unicode": strings.Repeat("日", 86),
		"leading space":    " a",
		"trailing space":   "a ",
		"trailing dot":     "a.",
		"invalid utf8":     "a\xffb",
		"rtl override":     "photo\u202egpj.exe",
	}
	for label, n := range bad {
		if err := ValidateName(n); err == nil {
			t.Errorf("%s: ValidateName(%q) = nil, want error", label, n)
		}
	}
}

func TestSanitizeUploadName(t *testing.T) {
	cases := map[string]string{
		"a.txt":                  "a.txt",
		"dir/a.txt":              "a.txt",
		`C:\fakepath\a.txt`:      "a.txt",
		"../../etc/passwd":       "passwd",
		"/abs/path/file.bin":     "file.bin",
		"trailing/":              "",
		"mixed/dir\\and/last.md": "last.md",
	}
	for in, want := range cases {
		if got := SanitizeUploadName(in); got != want {
			t.Errorf("SanitizeUploadName(%q) = %q, want %q", in, got, want)
		}
	}
	// A sanitised traversal attempt can never contain a separator.
	for _, in := range []string{"../a", `..\a`, "a/../../b", "....//x"} {
		if strings.ContainsAny(SanitizeUploadName(in), `/\`) {
			t.Errorf("separator survived sanitising %q", in)
		}
	}
}

func TestConflictName(t *testing.T) {
	cases := []struct {
		name string
		n    int
		want string
	}{
		{"a.txt", 1, "a (1).txt"},
		{"a.txt", 12, "a (12).txt"},
		{"archive.tar.gz", 2, "archive (2).tar.gz"},
		{".bashrc", 1, ".bashrc (1)"},
		{"noext", 1, "noext (1)"},
		{"my.report.pdf", 3, "my.report (3).pdf"},
	}
	for _, c := range cases {
		if got := conflictName(c.name, c.n); got != c.want {
			t.Errorf("conflictName(%q,%d) = %q, want %q", c.name, c.n, got, c.want)
		}
	}
	long := strings.Repeat("日", 80) + ".txt"
	got := conflictName(long, 10)
	if err := ValidateName(got); err != nil {
		t.Errorf("truncated conflict name invalid: %v (%q)", err, got)
	}
	if !strings.HasSuffix(got, " (10).txt") {
		t.Errorf("suffix lost: %q", got)
	}
}

func TestDetectMIME(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	cases := []struct {
		label string
		head  []byte
		name  string
		want  string
	}{
		{"png by content, wrong ext", png, "photo.txt", "image/png"},
		{"pdf by content", []byte("%PDF-1.7\n..."), "x", "application/pdf"},
		{"text refined by ext", []byte("a,b,c\n1,2,3\n"), "data.csv", "text/csv"},
		{"plain text", []byte("hello world"), "notes", "text/plain"},
		{"binary unknown ext", []byte{0, 1, 2, 3, 0xff, 0xfe}, "blob.zzzzz", "application/octet-stream"},
		{"empty file with known ext", nil, "empty.json", "application/json"},
		{"empty file no ext", nil, "empty", "text/plain"},
		{"html content stays html", []byte("<!DOCTYPE html><html>"), "a.txt", "text/html"},
	}
	for _, c := range cases {
		if got := DetectMIME(c.head, c.name); got != c.want {
			t.Errorf("%s: got %q, want %q", c.label, got, c.want)
		}
	}
	// Result is always a bare type/subtype, whatever the input.
	for _, name := range []string{"a.html", "b.js", "c.xml", "d.svg", "e"} {
		got := DetectMIME([]byte("<html>"), name)
		if strings.ContainsAny(got, "; \r\n") || strings.Count(got, "/") != 1 {
			t.Errorf("%s: non-bare mime %q", name, got)
		}
	}
}
