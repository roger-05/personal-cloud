package engine

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/personal-cloud/personal-cloud/desktop/internal/state"
)

func lf(path, sha string) LocalItem {
	return LocalItem{Path: path, Kind: state.KindFile, Size: int64(len(sha)), SHA: sha, MtimeNs: 1}
}
func ld(path string) LocalItem { return LocalItem{Path: path, Kind: state.KindDir} }

func bf(id, path, sha string) state.Base {
	return state.Base{RemoteID: id, Path: path, Kind: state.KindFile, SHA256: sha, Size: int64(len(sha)), Version: 1}
}
func bd(id, path string) state.Base { return state.Base{RemoteID: id, Path: path, Kind: state.KindDir} }

func rf(id, parent, path, sha string, ver int) RemoteItem {
	return RemoteItem{ID: id, Kind: state.KindFile, ParentID: parent, Name: pathBase(path), Path: path, SHA: sha, Size: int64(len(sha)), Version: ver, Revision: int64(ver)}
}
func rd(id, parent, path string) RemoteItem {
	return RemoteItem{ID: id, Kind: state.KindDir, ParentID: parent, Name: pathBase(path), Path: path, Revision: 1}
}
func pathBase(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}

type world struct {
	base   []state.Base
	remote []RemoteItem
	local  []LocalItem
	frozen []string
}

func (w world) plan() []Op {
	in := Input{Base: w.base, Live: map[string]RemoteItem{}, Local: map[string]LocalItem{}, Frozen: map[string]bool{}}
	for _, r := range w.remote {
		in.Live[r.ID] = r
	}
	for _, l := range w.local {
		in.Local[l.Path] = l
	}
	for _, p := range w.frozen {
		in.Frozen[p] = true
	}
	return Plan(in)
}

func summary(ops []Op) []string {
	var out []string
	for _, o := range ops {
		s := string(o.Kind) + ":" + o.Path
		if o.To != "" {
			s += "->" + o.To
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func expect(t *testing.T, w world, want ...string) []Op {
	t.Helper()
	ops := w.plan()
	got := summary(ops)
	sort.Strings(want)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("plan:\n  got  %v\n  want %v", got, want)
	}
	return ops
}

func find(ops []Op, kind OpKind) Op {
	for _, o := range ops {
		if o.Kind == kind {
			return o
		}
	}
	return Op{}
}

func TestInSyncPlansNothing(t *testing.T) {
	expect(t, world{
		base:   []state.Base{bd("d", "docs"), bf("f", "docs/a.txt", "h1")},
		remote: []RemoteItem{rd("d", "", "docs"), rf("f", "d", "docs/a.txt", "h1", 1)},
		local:  []LocalItem{ld("docs"), lf("docs/a.txt", "h1")},
	})
}

func TestNewRemoteItemsAreCreatedLocally(t *testing.T) {
	expect(t, world{
		remote: []RemoteItem{rd("d", "", "docs"), rf("f", "d", "docs/a.txt", "h1", 1)},
	}, "mkdir-local:docs", "download:docs/a.txt")
}

func TestNewLocalItemsAreCreatedRemotely(t *testing.T) {
	expect(t, world{
		local: []LocalItem{ld("docs"), lf("docs/a.txt", "h1")},
	}, "mkdir-remote:docs", "create:docs/a.txt")
}

func TestLocalEditIsUploadedAgainstTheKnownVersion(t *testing.T) {
	ops := expect(t, world{
		base:   []state.Base{bf("f", "a.txt", "old")},
		remote: []RemoteItem{rf("f", "", "a.txt", "old", 3)},
		local:  []LocalItem{lf("a.txt", "new")},
	}, "upload:a.txt")
	if ops[0].BaseVersion != 3 || ops[0].ID != "f" {
		t.Errorf("upload must be conditional on the version the server has: %+v", ops[0])
	}
}

func TestRemoteEditIsDownloadedOnlyOverTheUnmodifiedLocalCopy(t *testing.T) {
	ops := expect(t, world{
		base:   []state.Base{bf("f", "a.txt", "old")},
		remote: []RemoteItem{rf("f", "", "a.txt", "new", 2)},
		local:  []LocalItem{lf("a.txt", "old")},
	}, "download:a.txt")
	if ops[0].ExpectSHA != "old" {
		t.Errorf("the download must verify the local file is still unmodified: %+v", ops[0])
	}
}

func TestEditsOnBothSidesAreAConflictNotAnOverwrite(t *testing.T) {
	ops := expect(t, world{
		base:   []state.Base{bf("f", "a.txt", "old")},
		remote: []RemoteItem{rf("f", "", "a.txt", "theirs", 2)},
		local:  []LocalItem{lf("a.txt", "mine")},
	}, "conflict:a.txt")
	if ops[0].Conflict != "edit-edit" {
		t.Errorf("conflict kind = %q", ops[0].Conflict)
	}
}

func TestIdenticalEditsOnBothSidesAreNotAConflict(t *testing.T) {
	expect(t, world{
		base:   []state.Base{bf("f", "a.txt", "old")},
		remote: []RemoteItem{rf("f", "", "a.txt", "same", 2)},
		local:  []LocalItem{lf("a.txt", "same")},
	}, "adopt:a.txt")
}

func TestUnchangedContentIsNeverTransferredAgain(t *testing.T) {
	ops := expect(t, world{
		base:   []state.Base{bf("f", "a.txt", "h")},
		remote: []RemoteItem{rf("f", "", "a.txt", "h", 7)},
		local:  []LocalItem{lf("a.txt", "h")},
	}, "adopt:a.txt")
	if find(ops, OpDownload).Kind != "" || find(ops, OpUpload).Kind != "" {
		t.Error("no transfer expected")
	}
}

func TestLocalDeleteIsPropagatedOnlyWhileTheServerCopyIsUnchanged(t *testing.T) {
	ops := expect(t, world{
		base:   []state.Base{bf("f", "a.txt", "h")},
		remote: []RemoteItem{rf("f", "", "a.txt", "h", 4)},
	}, "delete-remote:a.txt")
	if ops[0].BaseVersion != 4 {
		t.Errorf("delete must be conditional on the server version: %+v", ops[0])
	}
}

func TestLocalDeleteDoesNotDestroyAnEditMadeElsewhere(t *testing.T) {
	ops := expect(t, world{
		base:   []state.Base{bf("f", "a.txt", "old")},
		remote: []RemoteItem{rf("f", "", "a.txt", "edited elsewhere", 2)},
	}, "download:a.txt")
	if ops[0].Conflict != "delete-edit" || ops[0].ExpectSHA != "" {
		t.Errorf("the edited version must be restored and the user told: %+v", ops[0])
	}
}

func TestRemoteDeleteRemovesAnUnmodifiedLocalFile(t *testing.T) {
	expect(t, world{
		base:  []state.Base{bf("f", "a.txt", "h")},
		local: []LocalItem{lf("a.txt", "h")},
	}, "delete-local:a.txt")
}

func TestRemoteDeleteNeverRemovesALocallyEditedFile(t *testing.T) {
	w := world{
		base:  []state.Base{bf("f", "a.txt", "old")},
		local: []LocalItem{lf("a.txt", "my unsaved work")},
	}
	ops := expect(t, w, "forget:a.txt")
	if ops[0].Conflict != "delete-edit" {
		t.Errorf("the user must be told: %+v", ops[0])
	}

	w.base = nil
	expect(t, w, "create:a.txt")
}

func TestDeletedOnBothSidesIsForgotten(t *testing.T) {
	expect(t, world{base: []state.Base{bf("f", "a.txt", "h")}}, "forget:a.txt")
}

func TestFolderDeleteWaitsForItsContentsAndOnlyThenReachesTheServer(t *testing.T) {
	// Files inside were deleted here too; they go first, and the folder only once the server no longer lists anything inside it.
	w := world{
		base:   []state.Base{bd("d", "docs"), bf("f", "docs/a.txt", "h")},
		remote: []RemoteItem{rd("d", "", "docs"), rf("f", "d", "docs/a.txt", "h", 1)},
	}
	expect(t, w, "delete-remote:docs/a.txt")
	w.base = []state.Base{bd("d", "docs")}
	w.remote = []RemoteItem{rd("d", "", "docs")}
	expect(t, w, "delete-remote-dir:docs")
}

func TestFolderDeleteIsHeldWhenTheServerHasSomethingWeHaveNotSeen(t *testing.T) {
	// A new remote file sits inside the folder we deleted.
	expect(t, world{
		base:   []state.Base{bd("d", "docs")},
		remote: []RemoteItem{rd("d", "", "docs"), rf("new", "d", "docs/new.txt", "x", 1)},
	}, "download:docs/new.txt")
}

func TestRemoteFolderDeleteRemovesTheLocalFolder(t *testing.T) {
	expect(t, world{
		base:  []state.Base{bd("d", "docs")},
		local: []LocalItem{ld("docs")},
	}, "delete-local:docs")
}

func TestFirstSyncAdoptsIdenticalFilesAndKeepsBothWhenTheyDiffer(t *testing.T) {
	expect(t, world{
		remote: []RemoteItem{rf("f", "", "a.txt", "h", 1)},
		local:  []LocalItem{lf("a.txt", "h")},
	}, "adopt:a.txt")
	ops := expect(t, world{
		remote: []RemoteItem{rf("f", "", "a.txt", "server", 1)},
		local:  []LocalItem{lf("a.txt", "mine")},
	}, "conflict:a.txt")
	if ops[0].Conflict != "create-create" {
		t.Errorf("kind = %q", ops[0].Conflict)
	}
}

func TestAFileWhereAFolderIsIsAConflict(t *testing.T) {
	ops := expect(t, world{
		base:   []state.Base{bd("d", "x")},
		remote: []RemoteItem{rd("d", "", "x")},
		local:  []LocalItem{lf("x", "h")},
	}, "conflict:x")
	if ops[0].Conflict != "type" {
		t.Errorf("kind = %q", ops[0].Conflict)
	}
}

func TestServerRenameIsAppliedLocallyToTheRenamedItemOnly(t *testing.T) {
	// "old" was renamed to "new" on the server.
	expect(t, world{
		base:   []state.Base{bd("d", "old"), bf("f", "old/a.txt", "h")},
		remote: []RemoteItem{rd("d", "", "new"), rf("f", "d", "new/a.txt", "h", 1)},
		local:  []LocalItem{ld("old"), lf("old/a.txt", "h")},
	}, "move-local:old->new")
}

func TestServerMoveOfAFileIntoAnotherFolder(t *testing.T) {
	expect(t, world{
		base:   []state.Base{bd("a", "A"), bd("b", "B"), bf("f", "A/x.txt", "h")},
		remote: []RemoteItem{rd("a", "", "A"), rd("b", "", "B"), rf("f", "b", "B/x.txt", "h", 1)},
		local:  []LocalItem{ld("A"), ld("B"), lf("A/x.txt", "h")},
	}, "move-local:A/x.txt->B/x.txt")
}

func TestLocalFileRenameIsRecognisedByContent(t *testing.T) {
	expect(t, world{
		base:   []state.Base{bf("f", "old.txt", "unique content")},
		remote: []RemoteItem{rf("f", "", "old.txt", "unique content", 1)},
		local:  []LocalItem{lf("new.txt", "unique content")},
	}, "move-remote:old.txt->new.txt")
}

func TestLocalMoveIntoAnotherFolderIsRecognised(t *testing.T) {
	expect(t, world{
		base:   []state.Base{bd("a", "A"), bd("b", "B"), bf("f", "A/x.txt", "content")},
		remote: []RemoteItem{rd("a", "", "A"), rd("b", "", "B"), rf("f", "a", "A/x.txt", "content", 1)},
		local:  []LocalItem{ld("A"), ld("B"), lf("B/x.txt", "content")},
	}, "move-remote:A/x.txt->B/x.txt")
}

func TestAmbiguousRenamesAreNotGuessed(t *testing.T) {
	ops := expect(t, world{
		base:   []state.Base{bf("f1", "a.txt", "same"), bf("f2", "b.txt", "same")},
		remote: []RemoteItem{rf("f1", "", "a.txt", "same", 1), rf("f2", "", "b.txt", "same", 1)},
		local:  []LocalItem{lf("c.txt", "same"), lf("d.txt", "same")},
	}, "delete-remote:a.txt", "delete-remote:b.txt", "create:c.txt", "create:d.txt")
	if find(ops, OpMoveRemote).Kind != "" {
		t.Error("ambiguous rename was guessed")
	}
}

func TestRenameCombinedWithAnEditIsADeleteAndACreateNotALostFile(t *testing.T) {
	expect(t, world{
		base:   []state.Base{bf("f", "old.txt", "v1")},
		remote: []RemoteItem{rf("f", "", "old.txt", "v1", 1)},
		local:  []LocalItem{lf("new.txt", "v2 edited too")},
	}, "delete-remote:old.txt", "create:new.txt")
}

func TestWholeFolderRenameIsOneOperation(t *testing.T) {
	ops := expect(t, world{
		base: []state.Base{bd("d", "photos"), bd("s", "photos/2024"),
			bf("f1", "photos/a.jpg", "A"), bf("f2", "photos/2024/b.jpg", "B")},
		remote: []RemoteItem{rd("d", "", "photos"), rd("s", "d", "photos/2024"),
			rf("f1", "d", "photos/a.jpg", "A", 1), rf("f2", "s", "photos/2024/b.jpg", "B", 1)},
		local: []LocalItem{ld("pictures"), ld("pictures/2024"), lf("pictures/a.jpg", "A"), lf("pictures/2024/b.jpg", "B")},
	}, "move-remote-dir:photos->pictures")
	if ops[0].ID != "d" {
		t.Errorf("the folder keeps its identity: %+v", ops[0])
	}
}

func TestFolderRenameWithOneEditedFileStillMovesTheFolderAndUploadsTheEdit(t *testing.T) {
	w := world{
		base: []state.Base{bd("d", "photos"), bf("f1", "photos/a.jpg", "A"), bf("f2", "photos/b.jpg", "B")},
		remote: []RemoteItem{rd("d", "", "photos"),
			rf("f1", "d", "photos/a.jpg", "A", 1), rf("f2", "d", "photos/b.jpg", "B", 1)},
		local: []LocalItem{ld("pictures"), lf("pictures/a.jpg", "A"), lf("pictures/b.jpg", "B edited")},
	}
	expect(t, w, "move-remote-dir:photos->pictures")
	// After the move the records follow the folder; the edit is then an ordinary new version of the same file, not a delete plus a create.
	w.base = []state.Base{bd("d", "pictures"), bf("f1", "pictures/a.jpg", "A"), bf("f2", "pictures/b.jpg", "B")}
	w.remote = []RemoteItem{rd("d", "", "pictures"),
		rf("f1", "d", "pictures/a.jpg", "A", 1), rf("f2", "d", "pictures/b.jpg", "B", 1)}
	expect(t, w, "upload:pictures/b.jpg")
}

func TestFolderWhoseFilesMostlyChangedIsNotGuessedToBeARename(t *testing.T) {
	ops := world{
		base: []state.Base{bd("d", "photos"), bf("f1", "photos/a.jpg", "A"), bf("f2", "photos/b.jpg", "B"), bf("f3", "photos/c.jpg", "C")},
		remote: []RemoteItem{rd("d", "", "photos"),
			rf("f1", "d", "photos/a.jpg", "A", 1), rf("f2", "d", "photos/b.jpg", "B", 1), rf("f3", "d", "photos/c.jpg", "C", 1)},
		local: []LocalItem{ld("pictures"), lf("pictures/a.jpg", "A"), lf("pictures/b.jpg", "B2"), lf("pictures/c.jpg", "C2")},
	}.plan()
	if find(ops, OpMoveRemoteDir).Kind != "" {
		t.Errorf("only one of three files matched; that is not a rename: %v", summary(ops))
	}
	for _, o := range ops {
		if o.Kind == OpDeleteLocal || o.Kind == OpDownload {
			t.Errorf("must never touch local data here: %v", summary(ops))
		}
	}
}

func TestMovedFileWaitsForItsNewFolderToExistOnTheServer(t *testing.T) {
	w := world{
		base:   []state.Base{bf("f", "x.txt", "content")},
		remote: []RemoteItem{rf("f", "", "x.txt", "content", 1)},
		local:  []LocalItem{ld("new"), lf("new/x.txt", "content")},
	}

	expect(t, w, "mkdir-remote:new")
	w.base = append(w.base, bd("nd", "new"))
	w.remote = append(w.remote, rd("nd", "", "new"))
	expect(t, w, "move-remote:x.txt->new/x.txt")
}

func TestServerMoveAndLocalEditAreBothKept(t *testing.T) {
	w := world{
		base:   []state.Base{bf("f", "a.txt", "v1")},
		remote: []RemoteItem{rf("f", "", "b.txt", "v1", 1)},
		local:  []LocalItem{lf("a.txt", "v1 edited")},
	}
	expect(t, w, "move-local:a.txt->b.txt")

	w.base = []state.Base{bf("f", "b.txt", "v1")}
	w.local = []LocalItem{lf("b.txt", "v1 edited")}
	expect(t, w, "upload:b.txt")
}

// ---- things the engine must leave alone ----
func TestFilesStillBeingWrittenAreLeftAlone(t *testing.T) {
	busy := lf("big.iso", "")
	busy.Unsettled = true
	expect(t, world{local: []LocalItem{busy}})
	// An unsettled file is also not mistaken for a deletion of its synced self.
	expect(t, world{
		base:   []state.Base{bf("f", "big.iso", "h")},
		remote: []RemoteItem{rf("f", "", "big.iso", "h", 1)},
		local:  []LocalItem{busy},
	})
}

func TestPathsWaitingOutARetryDelayAreLeftAlone(t *testing.T) {
	expect(t, world{
		local:  []LocalItem{lf("flaky.txt", "h")},
		frozen: []string{"flaky.txt"},
	})

	expect(t, world{
		local:  []LocalItem{lf("flaky.txt", "h"), lf("fine.txt", "h2")},
		frozen: []string{"flaky.txt"},
	}, "create:fine.txt")
}

func TestPlanningTwiceAfterConvergenceIsQuiet(t *testing.T) {
	w := world{
		remote: []RemoteItem{rd("d", "", "docs"), rf("f", "d", "docs/a.txt", "h", 2)},
		local:  []LocalItem{lf("loose.txt", "x")},
	}
	first := w.plan()
	if len(first) == 0 {
		t.Fatal("expected work")
	}
	w.base = []state.Base{bd("d", "docs"), bf("f", "docs/a.txt", "h"), bf("new", "loose.txt", "x")}
	w.base[1].Version = 2
	w.local = []LocalItem{ld("docs"), lf("docs/a.txt", "h"), lf("loose.txt", "x")}
	w.remote = append(w.remote, rf("new", "", "loose.txt", "x", 1))
	expect(t, w)
}

func TestFolderRenameSurvivesAChildMovedOutInTheSameBreath(t *testing.T) {
	base := []state.Base{bd("d", "photos"), bd("dest", "archive"),
		bf("f1", "photos/a.jpg", "A"), bf("f2", "photos/b.jpg", "B"), bf("f3", "photos/c.jpg", "C")}
	remote := []RemoteItem{rd("d", "", "photos"), rd("dest", "", "archive"),
		rf("f1", "d", "photos/a.jpg", "A", 1), rf("f2", "d", "photos/b.jpg", "B", 1), rf("f3", "d", "photos/c.jpg", "C", 1)}

	local := []LocalItem{ld("pictures"), ld("archive"), lf("pictures/a.jpg", "A"), lf("pictures/b.jpg", "B"), lf("archive/c.jpg", "C")}
	ops := world{base: base, remote: remote, local: local}.plan()
	got := summary(ops)
	want := []string{"move-remote-dir:photos->pictures", "move-remote:photos/c.jpg->archive/c.jpg"}
	sort.Strings(want)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestFolderMovedUnderNewParentsCreatesOnlyThoseParentsFirst(t *testing.T) {
	w := world{
		base: []state.Base{bd("d", "big"), bd("s", "big/sub"),
			bf("f1", "big/x.txt", "X"), bf("f2", "big/sub/y.txt", "Y")},
		remote: []RemoteItem{rd("d", "", "big"), rd("s", "d", "big/sub"),
			rf("f1", "d", "big/x.txt", "X", 1), rf("f2", "s", "big/sub/y.txt", "Y", 1)},
		local: []LocalItem{ld("moved"), ld("moved/deep"), ld("moved/deep/big"), ld("moved/deep/big/sub"),
			lf("moved/deep/big/x.txt", "X"), lf("moved/deep/big/sub/y.txt", "Y")},
	}
	// Only the missing parents; never the destination itself or its subfolders, which must be reached by moving the existing folder.
	expect(t, w, "mkdir-remote:moved", "mkdir-remote:moved/deep")
	w.base = append(w.base, bd("m", "moved"), bd("md", "moved/deep"))
	w.remote = append(w.remote, rd("m", "", "moved"), rd("md", "m", "moved/deep"))
	ops := expect(t, w, "move-remote-dir:big->moved/deep/big")
	if ops[0].ID != "d" {
		t.Errorf("the folder must keep its identity: %+v", ops[0])
	}
}
