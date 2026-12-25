package files

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestReaderAtPreviewUsesCloudRules(t *testing.T) {
	var imageBytes bytes.Buffer
	pic := image.NewRGBA(image.Rect(0, 0, 1, 1))
	pic.Set(0, 0, color.White)
	if err := png.Encode(&imageBytes, pic); err != nil {
		t.Fatal(err)
	}

	p, err := PreviewFromReaderAt("photo.png", "image/png", bytes.NewReader(imageBytes.Bytes()), int64(imageBytes.Len()))
	if err != nil || !p.Supported || p.Kind != "image" {
		t.Fatalf("image preview = %+v, %v", p, err)
	}
	mimeType, valid, err := InlineMIME("photo.png", "image/png", bytes.NewReader(imageBytes.Bytes()))
	if err != nil || !valid || mimeType != "image/png" {
		t.Fatalf("inline image = %q, %v, %v", mimeType, valid, err)
	}

	text := []byte("hello local file")
	p, err = PreviewFromReaderAt("notes.txt", "text/plain; charset=utf-8", bytes.NewReader(text), int64(len(text)))
	if err != nil || !p.Supported || p.Kind != "text" || p.Text != string(text) {
		t.Fatalf("text preview = %+v, %v", p, err)
	}
}

func TestReaderAtPreviewRejectsMismatchedImage(t *testing.T) {
	data := []byte("<script>not an image</script>")
	p, err := PreviewFromReaderAt("fake.png", "image/png", bytes.NewReader(data), int64(len(data)))
	if err != nil || p.Supported || p.Reason != "unsupported_type" {
		t.Fatalf("mismatched image preview = %+v, %v", p, err)
	}
	if _, valid, err := InlineMIME("fake.png", "image/png", bytes.NewReader(data)); err != nil || valid {
		t.Fatalf("mismatched image inline = %v, %v", valid, err)
	}
}
