package files

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"github.com/roger-05/personal-cloud/backend/internal/blobstore"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/roger-05/personal-cloud/backend/internal/apperror"
)

// Preview limits.
const (
	MaxTextPreview   = 256 << 10
	maxOfficeFile    = 32 << 20
	maxOfficeXML     = 8 << 20
	maxOfficeEntries = 4000
)

// Preview describes how a file can be shown.
type Preview struct {
	Kind      string `json:"kind"`
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
	MimeType  string `json:"mime_type"`
	Text      string `json:"text,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Only these image types are ever served inline.
var inlineImages = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/bmp": true,
}

type mediaInfo struct{ kind, mime string }

// Audio and video that at least one mainstream browser can play. The type sent to the browser comes from these tables,
// never from stored metadata.
var mediaByExt = map[string]mediaInfo{
	"mp3": {"audio", "audio/mpeg"}, "m4a": {"audio", "audio/mp4"}, "aac": {"audio", "audio/aac"}, "flac": {"audio", "audio/flac"},
	"wav": {"audio", "audio/wav"}, "ogg": {"audio", "audio/ogg"}, "oga": {"audio", "audio/ogg"}, "opus": {"audio", "audio/ogg"},
	"weba": {"audio", "audio/webm"},
	"mp4":  {"video", "video/mp4"}, "m4v": {"video", "video/mp4"}, "mov": {"video", "video/quicktime"},
	"webm": {"video", "video/webm"}, "ogv": {"video", "video/ogg"}, "mkv": {"video", "video/x-matroska"},
}

var mediaByMIME = map[string]mediaInfo{
	"audio/mpeg": {"audio", "audio/mpeg"}, "audio/wav": {"audio", "audio/wav"}, "audio/wave": {"audio", "audio/wav"},
	"audio/x-wav": {"audio", "audio/wav"}, "audio/ogg": {"audio", "audio/ogg"}, "application/ogg": {"audio", "audio/ogg"},
	"audio/mp4": {"audio", "audio/mp4"}, "audio/aac": {"audio", "audio/aac"}, "audio/flac": {"audio", "audio/flac"},
	"video/mp4": {"video", "video/mp4"}, "video/webm": {"video", "video/webm"}, "video/ogg": {"video", "video/ogg"},
	"video/quicktime": {"video", "video/quicktime"},
}

// mediaOf says whether a file is playable media. The extension decides first (it tells audio-only m4a from mp4),
// then the detected type.
func mediaOf(mime, name string) mediaInfo {
	if m, ok := mediaByExt[extOf(name)]; ok {
		return m
	}
	return mediaByMIME[mime]
}

// hasMediaSignature checks the container header, so a file is only played as what its bytes say it is.
func hasMediaSignature(served string, h []byte) bool {
	at := func(off int, s string) bool { return len(h) >= off+len(s) && string(h[off:off+len(s)]) == s }
	sync := func(mask byte, want byte) bool { return len(h) >= 2 && h[0] == 0xFF && h[1]&mask == want }
	switch served {
	case "audio/mpeg":
		return at(0, "ID3") || sync(0xE0, 0xE0)
	case "audio/aac":
		return at(0, "ID3") || sync(0xF6, 0xF0)
	case "audio/flac":
		return at(0, "fLaC")
	case "audio/wav":
		return at(0, "RIFF") && at(8, "WAVE")
	case "audio/ogg", "video/ogg":
		return at(0, "OggS")
	case "audio/webm", "video/webm", "video/x-matroska":
		return at(0, "\x1a\x45\xdf\xa3")
	case "audio/mp4", "video/mp4", "video/quicktime":
		return at(4, "ftyp")
	}
	return false
}

func isTextual(mime, name string) bool {
	ext := extOf(name)
	if ext == "csv" || ext == "tsv" {
		return true
	}
	return Classify(mime, name) == "text"
}

func previewKind(mime, name string) string {
	ext := extOf(name)
	switch {
	case ext == "svg":
		return "text" // never an image: SVG can carry script, so show its source
	case inlineImages[mime]:
		return "image"
	case mime == "application/pdf":
		return "pdf"
	case mediaOf(mime, name).kind != "":
		return mediaOf(mime, name).kind
	case ext == "docx" || ext == "odt":
		return "document"
	case isTextual(mime, name):
		return "text"
	}
	return "none"
}

func sniffHead(h io.ReaderAt) ([]byte, error) {
	buf := make([]byte, SniffLen)
	n, err := h.ReadAt(buf, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:n], nil
}

// InlineMIME validates that a local file's bytes match the type that may be served inline.
func InlineMIME(name, mimeType string, r io.ReaderAt) (string, bool, error) {
	kind := previewKind(mimeType, name)
	media := kind == "audio" || kind == "video"
	if kind != "image" && kind != "pdf" && !media {
		return "", false, nil
	}
	head, err := sniffHead(r)
	if err != nil {
		return "", false, err
	}
	if media {
		served := mediaOf(mimeType, name).mime
		if !hasMediaSignature(served, head) {
			return "", false, nil
		}
		return served, true, nil
	}
	if bareType(http.DetectContentType(head)) != mimeType {
		return "", false, nil
	}
	return mimeType, true, nil
}

// OpenInline opens f for inline display.
func (s *Service) OpenInline(f File) (blobstore.Blob, string, error) {
	kind := previewKind(f.MimeType, f.Name)
	media := kind == "audio" || kind == "video"
	if kind != "image" && kind != "pdf" && !media {
		return nil, "", apperror.New(http.StatusUnsupportedMediaType, "not_previewable", "This file type cannot be previewed inline")
	}
	h, err := s.OpenBlob(f)
	if err != nil {
		return nil, "", err
	}
	served, valid, err := InlineMIME(f.Name, f.MimeType, h)
	if err != nil {
		h.Close()
		return nil, "", apperror.Internal(err)
	}
	if !valid {
		h.Close()
		s.log.Warn("stored media type does not match content; refusing inline display", "file_id", f.ID)
		return nil, "", apperror.New(http.StatusUnsupportedMediaType, "not_previewable", "This file type cannot be previewed inline")
	}
	return h, served, nil
}

func (s *Service) PreviewOf(f File) (Preview, error) {
	h, err := s.OpenBlob(f)
	if err != nil {
		return Preview{}, err
	}
	defer h.Close()
	return PreviewFromReaderAt(f.Name, f.MimeType, h, f.Size)
}

// PreviewFromReaderAt applies the Cloud preview rules to a file outside the object store.
func PreviewFromReaderAt(name, mimeType string, h io.ReaderAt, size int64) (Preview, error) {
	p := Preview{Kind: previewKind(mimeType, name), MimeType: mimeType}
	none := func(reason string) (Preview, error) {
		return Preview{Kind: "none", Reason: reason, MimeType: mimeType}, nil
	}
	switch p.Kind {
	case "none":
		return none("unsupported_type")
	}

	if p.Kind == "audio" || p.Kind == "video" {
		m := mediaOf(mimeType, name)
		head, err := sniffHead(h)
		if err != nil || !hasMediaSignature(m.mime, head) {
			return none("unsupported_type")
		}
		p.Supported, p.MimeType = true, m.mime
		return p, nil
	}

	if p.Kind == "image" || p.Kind == "pdf" {
		// Only advertise what OpenInline will actually serve.
		head, err := sniffHead(h)
		if err != nil || bareType(http.DetectContentType(head)) != mimeType {
			return none("unsupported_type")
		}
		p.Supported = true
		return p, nil
	}

	if p.Kind == "text" {
		buf, truncated, err := readCapped(io.NewSectionReader(h, 0, size), MaxTextPreview)
		if err != nil {
			return none("unreadable")
		}
		txt, ok := cleanUTF8(buf, truncated)
		if !ok {
			return none("binary")
		}
		p.Supported, p.Text, p.Truncated = true, txt, truncated
		return p, nil
	}

	if size > maxOfficeFile {
		return none("too_large")
	}
	var txt string
	var truncated bool
	var err error
	if extOf(name) == "docx" {
		txt, truncated, err = extractDocText(h, size, "word/document.xml", wordNS)
	} else {
		txt, truncated, err = extractDocText(h, size, "content.xml", odfNS)
	}
	if err != nil {
		return none("unreadable")
	}
	p.Supported, p.Text, p.Truncated = true, txt, truncated
	return p, nil
}

func readCapped(r io.Reader, max int) ([]byte, bool, error) {
	buf, err := io.ReadAll(io.LimitReader(r, int64(max)+1))
	if err != nil {
		return nil, false, err
	}
	if len(buf) > max {
		return buf[:max], true, nil
	}
	return buf, false, nil
}

// cleanUTF8 accepts text only: no NUL bytes and valid UTF-8 (a rune cut in half by the size cap is tolerated).
func cleanUTF8(b []byte, truncated bool) (string, bool) {
	if bytes.IndexByte(b, 0) >= 0 {
		return "", false
	}
	if truncated {
		for i := 0; i < utf8.UTFMax && len(b) > 0 && !utf8.Valid(b); i++ {
			b = b[:len(b)-1]
		}
	}
	if !utf8.Valid(b) {
		return "", false
	}
	return strings.TrimPrefix(string(b), "\uFEFF"), true
}

const (
	wordNS = "http://schemas.openxmlformats.org/wordprocessingml/2006/main"
	odfNS  = "urn:oasis:names:tc:opendocument:xmlns:text:1.0"
)

// extractDocText pulls plain paragraph text out of a .docx or .odt.
func extractDocText(r io.ReaderAt, size int64, part, ns string) (string, bool, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return "", false, err
	}
	if len(zr.File) > maxOfficeEntries {
		return "", false, errors.New("too many entries")
	}
	var zf *zip.File
	for _, f := range zr.File {
		if f.Name == part {
			zf = f
			break
		}
	}
	if zf == nil {
		return "", false, errors.New("document part not found")
	}
	rc, err := zf.Open()
	if err != nil {
		return "", false, err
	}
	defer rc.Close()
	lr := &io.LimitedReader{R: rc, N: maxOfficeXML + 1}
	dec := xml.NewDecoder(lr)

	var out strings.Builder
	truncated := false
	odf := part == "content.xml"
	inText, paras := false, 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			if lr.N <= 0 {
				// Decompression cap reached: a preview only needs the start, so show what we have rather than refuse.
				truncated = true
				break
			}
			return "", false, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Space != ns {
				continue
			}
			switch t.Name.Local {
			case "t":
				inText = true
			case "p", "h":
				paras++
			case "tab":
				out.WriteByte('\t')
			case "br", "line-break":
				out.WriteByte('\n')
			case "s":
				out.WriteByte(' ')
			}
		case xml.EndElement:
			if t.Name.Space != ns {
				continue
			}
			switch t.Name.Local {
			case "t":
				inText = false
			case "p", "h":
				paras--
				out.WriteByte('\n')
			}
		case xml.CharData:
			if (odf && paras > 0) || (!odf && inText) {
				if room := MaxTextPreview + 1 - out.Len(); room > 0 {
					if len(t) > room {
						t = t[:room]
					}
					out.Write(t)
				}
			}
		}
		if out.Len() > MaxTextPreview {
			truncated = true
			break
		}
	}
	txt := out.String()
	if len(txt) > MaxTextPreview {
		txt = txt[:MaxTextPreview]
		for !utf8.ValidString(txt) && len(txt) > 0 {
			txt = txt[:len(txt)-1]
		}
	}
	return strings.TrimSpace(txt), truncated, nil
}
