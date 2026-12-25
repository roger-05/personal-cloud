package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalLinksArePrivateUntilShared(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")

	dir := filepath.Join(env.linkDir, "photos")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	text := []byte("only shared readers should see this")
	if err := os.WriteFile(filepath.Join(dir, "readme.txt"), text, 0o600); err != nil {
		t.Fatal(err)
	}
	image := pngBytes(900)
	if err := os.WriteFile(filepath.Join(dir, "photo.png"), image, 0o600); err != nil {
		t.Fatal(err)
	}

	status, body := alice.doJSON("POST", "/links", map[string]string{"path": "photos"})
	if status != http.StatusCreated {
		t.Fatalf("link folder: %d %s", status, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("decode created link %q: %v", body, err)
	}

	status, body, _ = bob.get("/links")
	if status != http.StatusOK {
		t.Fatalf("unshared link list: %d %s", status, body)
	}
	var privateList struct {
		Links []map[string]any `json:"links"`
	}
	if err := json.Unmarshal(body, &privateList); err != nil || len(privateList.Links) != 0 {
		t.Fatalf("unshared links leaked: %s (%v)", body, err)
	}
	for _, endpoint := range []string{
		"/links/" + created.ID,
		"/links/" + created.ID + "/content?path=readme.txt",
		"/links/" + created.ID + "/preview?path=readme.txt",
	} {
		if status, body, _ := bob.get(endpoint); status != http.StatusNotFound {
			t.Errorf("unshared %s: %d %s", endpoint, status, body)
		}
	}

	if status, body = alice.doJSON("PUT", "/links/"+created.ID+"/shares", map[string][]string{"user_ids": {bob.ID}}); status != http.StatusNoContent {
		t.Fatalf("share link: %d %s", status, body)
	}
	status, body, _ = bob.get("/links/" + created.ID + "/preview?path=" + url.QueryEscape("readme.txt"))
	var preview struct {
		Preview previewDTO `json:"preview"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &preview) != nil || !preview.Preview.Supported || preview.Preview.Text != string(text) {
		t.Fatalf("shared text preview: %d %s", status, body)
	}
	status, got, headers := bob.get("/links/" + created.ID + "/content?path=photo.png")
	if status != http.StatusOK || string(got) != string(image) || headers.Get("Content-Type") != "image/png" {
		t.Fatalf("shared image content: %d %q %q", status, headers.Get("Content-Type"), got)
	}
	if status, body = alice.doJSON("PUT", "/links/"+created.ID+"/shares", map[string][]string{"user_ids": {}}); status != http.StatusNoContent {
		t.Fatalf("revoke link access: %d %s", status, body)
	}
	if status, body, _ := bob.get("/links/" + created.ID + "/content?path=readme.txt"); status != http.StatusNotFound {
		t.Errorf("revoked content: %d %s", status, body)
	}

	// Sharing everything also covers links added afterwards.
	if status, body = alice.doJSON("POST", "/link-shares", map[string][]string{"user_ids": {bob.ID}}); status != http.StatusNoContent {
		t.Fatalf("share everything: %d %s", status, body)
	}
	if status, body = alice.doJSON("POST", "/links", map[string]string{"path": "."}); status != http.StatusCreated {
		t.Fatalf("link root: %d %s", status, body)
	}
	status, body, _ = bob.get("/links")
	if status != http.StatusOK || json.Unmarshal(body, &privateList) != nil || len(privateList.Links) != 2 {
		t.Fatalf("shared everything list: %d %s", status, body)
	}
	if status, body = bob.doJSON("POST", "/link-shares", map[string][]string{"user_ids": {alice.ID}}); status != http.StatusForbidden {
		t.Errorf("non-admin share everything: %d %s", status, body)
	}
	if status, body = alice.doJSON("DELETE", "/link-shares/"+bob.ID, nil); status != http.StatusNoContent {
		t.Fatalf("revoke everything: %d %s", status, body)
	}
	if status, body, _ := bob.get("/links/" + created.ID); status != http.StatusNotFound {
		t.Errorf("after revoking everything: %d %s", status, body)
	}
}
