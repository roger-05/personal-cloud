package server

import (
	"bytes"
	"testing"
)

func mediaBytes(head string, n int) []byte {
	b := make([]byte, n)
	copy(b, head)
	for i := len(head); i < n; i++ {
		b[i] = byte(i * 7)
	}
	return b
}

func TestMediaPreviewAndPlayback(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")

	cases := []struct {
		name, kind, ctype string
		data              []byte
	}{
		{"song.mp3", "audio", "audio/mpeg", mediaBytes("ID3\x04\x00\x00\x00\x00\x00\x00", 40000)},
		{"voice.m4a", "audio", "audio/mp4", mediaBytes("\x00\x00\x00\x20ftypM4A ", 40000)},
		{"track.flac", "audio", "audio/flac", mediaBytes("fLaC", 40000)},
		{"sound.wav", "audio", "audio/wav", mediaBytes("RIFF\x00\x00\x00\x00WAVEfmt ", 40000)},
		{"talk.ogg", "audio", "audio/ogg", mediaBytes("OggS\x00\x02", 40000)},
		{"clip.mp4", "video", "video/mp4", mediaBytes("\x00\x00\x00\x18ftypisom", 40000)},
		{"clip.webm", "video", "video/webm", mediaBytes("\x1a\x45\xdf\xa3", 40000)},
	}
	for _, c := range cases {
		f := alice.mustUpload("", c.name, c.data)
		st, p := alice.preview(f.ID)
		if st != 200 || p.Kind != c.kind || !p.Supported || p.MimeType != c.ctype {
			t.Errorf("%s preview: %d %+v", c.name, st, p)
			continue
		}
		st, body, h := alice.get("/files/" + f.ID + "/inline")
		if st != 200 || h.Get("Content-Type") != c.ctype || h.Get("Accept-Ranges") != "bytes" || h.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s inline: %d type=%q ranges=%q nosniff=%q", c.name, st, h.Get("Content-Type"), h.Get("Accept-Ranges"), h.Get("X-Content-Type-Options"))
		}
		if !bytes.Equal(body, c.data) {
			t.Errorf("%s inline body differs", c.name)
		}
		// Seeking is a Range request and must be answered with exactly that slice.
		if st, part := alice.getRange("/files/"+f.ID+"/inline", "bytes=1000-1999"); st != 206 || !bytes.Equal(part, c.data[1000:2000]) {
			t.Errorf("%s range: %d (%d bytes)", c.name, st, len(part))
		}
	}
}

func TestMediaNeverPlaysAsWhatItIsNot(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	html := []byte("<html><script>alert(1)</script></html>" + string(make([]byte, 2000)))
	for _, name := range []string{"fake.mp3", "fake.mp4", "fake.flac", "fake.wav", "fake.webm"} {
		f := alice.mustUpload("", name, html)
		if st, p := alice.preview(f.ID); st != 200 || p.Supported || p.Kind != "none" {
			t.Errorf("%s preview: %d %+v", name, st, p)
		}
		if st, _, _ := alice.get("/files/" + f.ID + "/inline"); st != 415 {
			t.Errorf("%s served inline: %d", name, st)
		}
	}
	// A wrong container for the name is refused too (an mp4 called .ogg).
	f := alice.mustUpload("", "liar.ogg", mediaBytes("\x00\x00\x00\x18ftypisom", 5000))
	if st, _, _ := alice.get("/files/" + f.ID + "/inline"); st != 415 {
		t.Errorf("mislabelled container: %d", st)
	}
	// Formats browsers cannot play are not offered.
	f = alice.mustUpload("", "old.avi", mediaBytes("RIFF\x00\x00\x00\x00AVI LIST", 5000))
	if _, p := alice.preview(f.ID); p.Supported {
		t.Errorf("avi offered for playback: %+v", p)
	}
}

func TestMediaPlaysOnShareLinks(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	data := mediaBytes("ID3\x04\x00\x00\x00\x00\x00\x00", 30000)
	f := alice.mustUpload("", "song.mp3", data)
	sh := alice.mustShare(f.ID, map[string]any{})
	visitor := env.anonymous()

	st, body, h := visitor.get("/public/shares/" + sh.token() + "/inline")
	if st != 200 || h.Get("Content-Type") != "audio/mpeg" || !bytes.Equal(body, data) {
		t.Fatalf("shared inline: %d %q", st, h.Get("Content-Type"))
	}
	if st, part := visitor.getRange("/public/shares/"+sh.token()+"/inline", "bytes=500-999"); st != 206 || !bytes.Equal(part, data[500:1000]) {
		t.Errorf("shared range: %d", st)
	}
	var out struct {
		Preview previewDTO `json:"preview"`
	}
	if st := visitor.call("GET", "/public/shares/"+sh.token()+"/preview", nil, &out); st != 200 || out.Preview.Kind != "audio" || !out.Preview.Supported {
		t.Errorf("shared preview: %d %+v", st, out.Preview)
	}
}
