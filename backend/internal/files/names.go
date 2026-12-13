package files

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxNameBytes = 255

// ValidateName checks a single path component supplied by a user.
func ValidateName(name string) error {
	switch {
	case name == "":
		return fmt.Errorf("name must not be empty")
	case len(name) > MaxNameBytes:
		return fmt.Errorf("name must be at most %d bytes", MaxNameBytes)
	case !utf8.ValidString(name):
		return fmt.Errorf("name must be valid UTF-8")
	case name == "." || name == "..":
		return fmt.Errorf("name must not be %q", name)
	case strings.TrimSpace(name) != name:
		return fmt.Errorf("name must not start or end with whitespace")
	case strings.HasSuffix(name, "."):
		return fmt.Errorf("name must not end with a dot")
	}
	for _, r := range name {
		switch {
		case r == '/' || r == '\\':
			return fmt.Errorf("name must not contain slashes")
		case r == 0:
			return fmt.Errorf("name must not contain NUL characters")
		case unicode.IsControl(r):
			return fmt.Errorf("name must not contain control characters")
		case r == '\u202e' || r == '\u2066' || r == '\u2067' || r == '\u2068' || r == '\u2069' ||
			r == '\u202a' || r == '\u202b' || r == '\u202c' || r == '\u202d':
			return fmt.Errorf("name must not contain bidirectional override characters")
		}
	}
	return nil
}

// SanitizeUploadName reduces a client-supplied upload filename to its final path component.
func SanitizeUploadName(raw string) string {
	if i := strings.LastIndexAny(raw, `/\`); i >= 0 {
		raw = raw[i+1:]
	}
	return raw
}

func splitName(name string) (stem, ext string) {
	i := strings.LastIndexByte(name, '.')
	if i <= 0 {
		return name, ""
	}
	stem, ext = name[:i], name[i:]
	if strings.HasSuffix(strings.ToLower(stem), ".tar") {
		stem, ext = stem[:len(stem)-4], stem[len(stem)-4:]+ext
	}
	return stem, ext
}

// conflictName returns the n-th alternative for name: "a.txt" -> "a (1).txt".
func conflictName(name string, n int) string {
	stem, ext := splitName(name)
	suffix := fmt.Sprintf(" (%d)", n)
	for len(stem)+len(suffix)+len(ext) > MaxNameBytes && len(stem) > 0 {
		_, size := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-size]
	}
	return strings.TrimRight(stem, " ") + suffix + ext
}
