package server

import (
	"net/url"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func seedLibrary(t *testing.T, env *testEnv, c *client) map[string]fileDTO {
	t.Helper()
	work := c.mustMkdir("", "Work")
	y := c.mustMkdir(work.ID, "2024")
	c.mustMkdir("", "Photos")
	up := func(parent, name string, data []byte) fileDTO { return c.mustUpload(parent, name, data) }
	m := map[string]fileDTO{
		"Report 2024.pdf": up("", "Report 2024.pdf", pdfBytes(3000)),
		"photo.png":       up("", "photo.png", pngBytes(500)),
		"notes.txt":       up("", "notes.txt", []byte("some notes")),
		"100%_done.txt":   up("", "100%_done.txt", []byte("done")),
		"Résumé.docx":     up("", "Résumé.docx", randBytes(9000)),
		"data.xlsx":       up("", "data.xlsx", randBytes(100)),
		"work-report.pdf": up(work.ID, "work-report.pdf", pdfBytes(1500)),
		"q1.png":          up(y.ID, "q1.png", pngBytes(2500)),
		"q1-notes.txt":    up(y.ID, "q1-notes.txt", []byte("quarterly")),
	}

	days := map[string]int{"Report 2024.pdf": 1, "photo.png": 5, "notes.txt": 10, "100%_done.txt": 20, "Résumé.docx": 30,
		"data.xlsx": 40, "work-report.pdf": 50, "q1.png": 60, "q1-notes.txt": 70}
	for name, d := range days {
		env.exec(`UPDATE files SET updated_at = now() - make_interval(days => $2) WHERE id = $1::uuid`, m[name].ID, d)
	}
	return m
}

func sorted(s []string) []string { c := append([]string(nil), s...); sort.Strings(c); return c }

func TestSearchByNameTypeAndExtension(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	seedLibrary(t, env, alice)

	q := func(kv ...string) []string {
		t.Helper()
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		st, out := alice.search(v)
		if st != 200 {
			t.Fatalf("search %v: %d", v, st)
		}
		return sorted(names(out.Items))
	}
	cases := []struct {
		name string
		kv   []string
		want []string
	}{
		{"substring, case-insensitive", []string{"q", "REPORT"}, []string{"Report 2024.pdf", "work-report.pdf"}},
		{"matches folders by name too", []string{"q", "work"}, []string{"Work", "work-report.pdf"}},
		{"unicode", []string{"q", "résumé"}, []string{"Résumé.docx"}},
		{"percent is literal", []string{"q", "%"}, []string{"100%_done.txt"}},
		{"underscore is literal", []string{"q", "_"}, []string{"100%_done.txt"}},
		{"backslash is literal", []string{"q", `\`}, nil},
		{"no match", []string{"q", "zzz"}, nil},
		{"image", []string{"type", "image"}, []string{"photo.png", "q1.png"}},
		{"pdf", []string{"type", "pdf"}, []string{"Report 2024.pdf", "work-report.pdf"}},
		{"document by extension (sniffs as zip/binary)", []string{"type", "document"}, []string{"Résumé.docx"}},
		{"spreadsheet", []string{"type", "spreadsheet"}, []string{"data.xlsx"}},
		{"text", []string{"type", "text"}, []string{"100%_done.txt", "notes.txt", "q1-notes.txt"}},
		{"folders only", []string{"type", "folder"}, []string{"2024", "Photos", "Work"}},
		{"type combined with name", []string{"type", "image", "q", "q1"}, []string{"q1.png"}},
		{"extension", []string{"ext", "txt"}, []string{"100%_done.txt", "notes.txt", "q1-notes.txt"}},
		{"extension with dot, any case", []string{"ext", ".PDF"}, []string{"Report 2024.pdf", "work-report.pdf"}},
		{"empty query lists everything", []string{}, []string{"100%_done.txt", "2024", "Photos", "Report 2024.pdf", "Résumé.docx", "Work",
			"data.xlsx", "notes.txt", "photo.png", "q1-notes.txt", "q1.png", "work-report.pdf"}},
	}
	for _, c := range cases {
		if got := q(c.kv...); !reflect.DeepEqual(got, sorted(c.want)) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("%s: got %v, want %v", c.name, got, sorted(c.want))
		}
	}
}

func TestSearchWithinFolders(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	seedLibrary(t, env, alice)
	_, l := alice.list("")
	var work string
	for _, f := range l.Folders {
		if f.Name == "Work" {
			work = f.ID
		}
	}
	run := func(kv ...string) []string {
		t.Helper()
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		st, out := alice.search(v)
		if st != 200 {
			t.Fatalf("%v: %d", v, st)
		}
		return sorted(names(out.Items))
	}
	if got, want := run("folder_id", work), sorted([]string{"work-report.pdf", "2024", "q1.png", "q1-notes.txt"}); !reflect.DeepEqual(got, want) {
		t.Errorf("recursive scope: %v", got)
	}
	if got, want := run("folder_id", work, "recursive", "false"), sorted([]string{"work-report.pdf", "2024"}); !reflect.DeepEqual(got, want) {
		t.Errorf("direct children: %v", got)
	}
	if got, want := run("folder_id", work, "q", "notes"), []string{"q1-notes.txt"}; !reflect.DeepEqual(got, want) {
		t.Errorf("name within folder: %v", got)
	}
	if got := run("folder_id", work, "type", "pdf"); !reflect.DeepEqual(got, []string{"work-report.pdf"}) {
		t.Errorf("type within folder: %v", got)
	}
	if got, want := run("folder_id", "root", "recursive", "false"),
		sorted([]string{"Work", "Photos", "Report 2024.pdf", "photo.png", "notes.txt", "100%_done.txt", "Résumé.docx", "data.xlsx"}); !reflect.DeepEqual(got, want) {
		t.Errorf("top level only: %v", got)
	}
	if got := run("folder_id", "root", "recursive", "true"); len(got) != 12 {
		t.Errorf("root + recursive is the whole library: %v", got)
	}

	_, out := alice.search(url.Values{"q": {"q1.png"}})
	if len(out.Items) != 1 || out.Items[0].Path != "/Work/2024" || out.Items[0].Category != "image" {
		t.Errorf("result decoration: %+v", out.Items)
	}
	_, out = alice.search(url.Values{"q": {"photo"}})
	if out.Items[0].Path != "/" {
		t.Errorf("top-level path = %q", out.Items[0].Path)
	}
}

func TestSearchByDate(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	seedLibrary(t, env, alice)
	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, -n).Format("2006-01-02") }
	run := func(kv ...string) []string {
		v := url.Values{"type": {"pdf"}}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		st, out := alice.search(v)
		if st != 200 {
			t.Fatalf("%v: %d", v, st)
		}
		return sorted(names(out.Items))
	}

	if got := run("modified_after", day(7)); !reflect.DeepEqual(got, []string{"Report 2024.pdf"}) {
		t.Errorf("after: %v", got)
	}
	if got := run("modified_before", day(7)); !reflect.DeepEqual(got, []string{"work-report.pdf"}) {
		t.Errorf("before: %v", got)
	}
	if got := run("modified_after", day(60), "modified_before", day(30)); !reflect.DeepEqual(got, []string{"work-report.pdf"}) {
		t.Errorf("window: %v", got)
	}
	if got := run("modified_after", time.Now().Add(-48*time.Hour).UTC().Format(time.RFC3339)); !reflect.DeepEqual(got, []string{"Report 2024.pdf"}) {
		t.Errorf("RFC 3339: %v", got)
	}
	if got := run("modified_after", day(1000), "modified_before", day(500)); len(got) != 0 {
		t.Errorf("empty window: %v", got)
	}
	for _, bad := range []url.Values{
		{"modified_after": {"yesterday"}}, {"modified_before": {"31/12/2024"}},
	} {
		if st, _ := alice.search(bad); st != 400 {
			t.Errorf("%v: %d", bad, st)
		}
	}
	if st, _ := alice.search(url.Values{"modified_after": {day(1)}, "modified_before": {day(10)}}); st != 422 {
		t.Error("inverted window should be rejected")
	}
}

func TestSearchSortingAndPaging(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	seedLibrary(t, env, alice)
	files := url.Values{"type": {"pdf"}}
	_ = files
	all := func(sort, order string) []string {
		v := url.Values{"sort": {sort}, "order": {order}, "ext": {"png"}}
		_, out := alice.search(v)
		return names(out.Items)
	}

	if got := all("size", "asc"); !reflect.DeepEqual(got, []string{"photo.png", "q1.png"}) {
		t.Errorf("size asc: %v", got)
	}
	if got := all("size", "desc"); !reflect.DeepEqual(got, []string{"q1.png", "photo.png"}) {
		t.Errorf("size desc: %v", got)
	}
	if got := all("modified", "desc"); !reflect.DeepEqual(got, []string{"photo.png", "q1.png"}) {
		t.Errorf("modified desc: %v", got)
	}
	if got := all("modified", "asc"); !reflect.DeepEqual(got, []string{"q1.png", "photo.png"}) {
		t.Errorf("modified asc: %v", got)
	}

	_, out := alice.search(url.Values{"type": {"folder"}})
	if got := names(out.Items); !reflect.DeepEqual(got, []string{"2024", "Photos", "Work"}) {
		t.Errorf("default sort: %v", got)
	}
	_, out = alice.search(url.Values{"sort": {"name"}, "order": {"desc"}, "ext": {"txt"}})
	if got := names(out.Items); !reflect.DeepEqual(got, []string{"q1-notes.txt", "notes.txt", "100%_done.txt"}) {
		t.Errorf("name desc: %v", got)
	}

	var collected []string
	for off := 0; ; off += 5 {
		st, p := alice.search(url.Values{"sort": {"size"}, "limit": {"5"}, "offset": {itoa(off)}})
		if st != 200 {
			t.Fatalf("page %d: %d", off, st)
		}
		if p.Total != 12 || p.Limit != 5 {
			t.Fatalf("page metadata: %+v", p)
		}
		collected = append(collected, names(p.Items)...)
		if len(p.Items) < 5 {
			break
		}
	}
	if len(collected) != 12 || len(sorted(collected)) != 12 {
		t.Fatalf("paging lost or repeated items: %v", collected)
	}
	seen := map[string]bool{}
	for _, n := range collected {
		if seen[n] {
			t.Errorf("%q appears on two pages", n)
		}
		seen[n] = true
	}
	if _, p := alice.search(url.Values{"limit": {"5000"}}); p.Limit != 200 {
		t.Errorf("limit not capped: %d", p.Limit)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestSearchRejectsBadCriteria(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	bobDir := bob.mustMkdir("", "bobs")
	for name, v := range map[string]url.Values{
		"sort":     {"sort": {"size; DROP TABLE files"}},
		"order":    {"order": {"sideways"}},
		"type":     {"type": {"image' OR '1'='1"}},
		"ext":      {"ext": {"p'ng"}},
		"limit":    {"limit": {"-1"}},
		"offset":   {"offset": {"abc"}},
		"recurse":  {"recursive": {"maybe"}},
		"longtext": {"q": {strings.Repeat("a", 300)}},
	} {
		if st, _ := alice.search(v); st != 422 && st != 400 {
			t.Errorf("%s: accepted (%d)", name, st)
		}
	}
	if st, _ := alice.search(url.Values{"folder_id": {"not-a-uuid"}}); st != 404 {
		t.Errorf("malformed folder id: %d", st)
	}
	// Anyone may search inside someone else's folder; a folder that does not exist is still a 404.
	if st, _ := alice.search(url.Values{"folder_id": {bobDir.ID}}); st != 200 {
		t.Errorf("foreign folder scope: %d", st)
	}
	if st, _ := alice.search(url.Values{"folder_id": {"00000000-0000-0000-0000-000000000000"}}); st != 404 {
		t.Errorf("missing folder scope: %d", st)
	}
	if st, _, _ := env.anonymous().get("/search?q=x"); st != 401 {
		t.Errorf("anonymous search: %d", st)
	}

	alice.mustUpload("", "o'brien.txt", []byte("x"))
	for _, q := range []string{`'; DROP TABLE files; --`, `" OR 1=1 --`, `o'brien`, "\x00", `%' OR name LIKE '%`} {
		st, out := alice.search(url.Values{"q": {q}})
		if q == "\x00" {
			if st != 200 && st != 400 && st != 422 && st != 500 {
				t.Errorf("NUL query: %d", st)
			}
			continue
		}
		if st != 200 {
			t.Errorf("query %q: %d", q, st)
		}
		if q == `o'brien` && len(out.Items) != 1 {
			t.Errorf("apostrophe search: %+v", out.Items)
		}
		if q != `o'brien` && len(out.Items) != 0 {
			t.Errorf("hostile query %q matched %v", q, names(out.Items))
		}
	}
	if st, out := alice.search(url.Values{}); st != 200 || out.Total != 1 {
		t.Errorf("table damaged? %d %+v", st, out)
	}
}

func TestSearchIsolationAndTrash(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	f := alice.mustUpload("", "shared-name.txt", []byte("a"))
	bob.mustUpload("", "shared-name.txt", []byte("b"))
	dir := alice.mustMkdir("", "shared-dir")

	_, out := alice.search(url.Values{"q": {"shared"}})
	if out.Total != 2 {
		t.Fatalf("alice sees %d results", out.Total)
	}
	for _, it := range out.Items {
		if it.ID != f.ID && it.ID != dir.ID {
			t.Errorf("alice's results include a foreign item: %+v", it)
		}
	}
	if _, o := bob.search(url.Values{"q": {"shared"}}); o.Total != 1 || o.Items[0].Kind != "file" {
		t.Errorf("bob's results: %+v", o)
	}
	alice.doJSON("DELETE", "/files/"+f.ID, nil)
	alice.doJSON("DELETE", "/folders/"+dir.ID, nil)
	if _, o := alice.search(url.Values{"q": {"shared"}}); o.Total != 0 {
		t.Errorf("trashed items are searchable: %+v", o.Items)
	}
	alice.doJSON("POST", "/trash/file/"+f.ID+"/restore", nil)
	if _, o := alice.search(url.Values{"q": {"shared"}}); o.Total != 1 {
		t.Errorf("restored item missing from search: %+v", o.Items)
	}
}

func TestRecentFiles(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	a := alice.mustUpload("", "a.txt", []byte("a"))
	b := alice.mustUpload("", "b.txt", []byte("b"))
	c := alice.mustUpload("", "c.txt", []byte("c"))
	bob.mustUpload("", "bob.txt", []byte("x"))
	for i, f := range []fileDTO{a, b, c} {
		env.exec(`UPDATE files SET updated_at = now() - make_interval(hours => $2) WHERE id = $1::uuid`, f.ID, 10-i)
	}
	recent := func(q string) []string {
		var out struct{ Items []searchItemDTO }
		if st := alice.call("GET", "/recent"+q, nil, &out); st != 200 {
			t.Fatalf("recent: %d", st)
		}
		return names(out.Items)
	}
	if got := recent(""); !reflect.DeepEqual(got, []string{"c.txt", "b.txt", "a.txt"}) {
		t.Errorf("recent order: %v", got)
	}

	alice.mustAddVersion(a.ID, []byte("a2"))
	if got := recent(""); got[0] != "a.txt" {
		t.Errorf("modified file not first: %v", got)
	}
	alice.doJSON("DELETE", "/files/"+b.ID, nil)
	if got := recent(""); !reflect.DeepEqual(got, []string{"a.txt", "c.txt"}) {
		t.Errorf("trashed file in recents: %v", got)
	}
	if got := recent("?limit=1"); len(got) != 1 {
		t.Errorf("limit: %v", got)
	}
	if st, _, _ := env.anonymous().get("/recent"); st != 401 {
		t.Error("anonymous recents")
	}
}
