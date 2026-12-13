package files

import "testing"

func TestMediaOf(t *testing.T) {
	cases := []struct{ mime, name, kind, served string }{
		{"audio/mpeg", "a.mp3", "audio", "audio/mpeg"},
		{"application/octet-stream", "a.flac", "audio", "audio/flac"},
		{"video/mp4", "a.m4a", "audio", "audio/mp4"}, // sniffed as video/mp4, but the name says audio only
		{"application/ogg", "a.opus", "audio", "audio/ogg"},
		{"video/mp4", "clip.MP4", "video", "video/mp4"},
		{"video/webm", "clip.mkv", "video", "video/x-matroska"},
		{"video/quicktime", "no-extension", "video", "video/quicktime"},
		{"audio/wave", "no-extension", "audio", "audio/wav"},
		{"video/avi", "old.avi", "", ""},
		{"text/html", "page.html", "", ""},
		{"application/octet-stream", "blob.bin", "", ""},
	}
	for _, c := range cases {
		if m := mediaOf(c.mime, c.name); m.kind != c.kind || m.mime != c.served {
			t.Errorf("mediaOf(%q, %q) = %+v, want %s %s", c.mime, c.name, m, c.kind, c.served)
		}
	}
}

func TestHasMediaSignature(t *testing.T) {
	cases := []struct {
		served string
		head   string
		ok     bool
	}{
		{"audio/mpeg", "ID3\x04\x00rest", true},
		{"audio/mpeg", "\xff\xfb\x90\x00", true},
		{"audio/mpeg", "<html><script>", false},
		{"audio/mpeg", "\xff", false},
		{"audio/aac", "\xff\xf1\x50\x80", true},
		{"audio/aac", "\xff\xfb\x90\x00", false}, // an mp3 frame is not ADTS
		{"audio/flac", "fLaC\x00\x00", true},
		{"audio/flac", "OggS", false},
		{"audio/wav", "RIFF\x24\x00\x00\x00WAVEfmt ", true},
		{"audio/wav", "RIFF\x24\x00\x00\x00AVI LIST", false},
		{"audio/ogg", "OggS\x00\x02", true},
		{"video/webm", "\x1a\x45\xdf\xa3\x01", true},
		{"video/x-matroska", "\x1a\x45\xdf\xa3\x01", true},
		{"video/mp4", "\x00\x00\x00\x18ftypisom", true},
		{"audio/mp4", "\x00\x00\x00\x20ftypM4A ", true},
		{"video/mp4", "\x00\x00\x00\x08free", false},
		{"video/mp4", "short", false},
		{"video/unknown", "\x00\x00\x00\x18ftypisom", false},
	}
	for _, c := range cases {
		if got := hasMediaSignature(c.served, []byte(c.head)); got != c.ok {
			t.Errorf("hasMediaSignature(%s, %q) = %v, want %v", c.served, c.head, got, c.ok)
		}
	}
}
