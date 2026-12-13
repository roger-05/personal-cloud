package files

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/activity"
	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
	"github.com/personal-cloud/personal-cloud/backend/internal/blobcrypt"
	"github.com/personal-cloud/personal-cloud/backend/internal/blobstore"
)

const uploadSlack = 64 << 10

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func IsID(s string) bool { return uuidRe.MatchString(s) }

// Service holds the business rules.
type Service struct {
	store         Store
	blobs         BlobStore
	log           *slog.Logger
	tracker       *inflight
	trashKeep     time.Duration // 0 = keep trashed items forever
	versionMaxAge time.Duration // 0 = never prune by age
}

// ServiceOption configures a Service.
type ServiceOption func(*Service)

// WithTrashRetention sets how long trashed items are kept before automatic permanent deletion.
func WithTrashRetention(d time.Duration) ServiceOption { return func(s *Service) { s.trashKeep = d } }

// WithVersionMaxAge sets how old a non-current version may get before it is pruned.
func WithVersionMaxAge(d time.Duration) ServiceOption {
	return func(s *Service) { s.versionMaxAge = d }
}

func NewService(store Store, blobs BlobStore, log *slog.Logger, opts ...ServiceOption) *Service {
	s := &Service{store: store, blobs: blobs, log: log, tracker: newInflight()}
	for _, o := range opts {
		o(s)
	}
	return s
}

func (s *Service) Blobs() BlobStore { return s.blobs }

// BlobStore is where file contents live.
type BlobStore interface {
	Open(id string) (blobstore.Blob, error)
	Put(ctx context.Context, r io.Reader) (blobstore.PutResult, error)
	Delete(id string) error
	CleanTemp(maxAge time.Duration) (int, error)
}

func mapError(err error) error {
	var ae *apperror.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ae):
		return err
	case errors.Is(err, ErrNotFound):
		return apperror.NotFound("not_found", "Not found")
	case errors.Is(err, ErrNameConflict):
		return apperror.Conflict("name_conflict", "An item with that name already exists in this folder")
	case errors.Is(err, ErrQuotaExceeded):
		return apperror.New(413, "quota_exceeded", "Not enough storage space left for this file")
	case errors.Is(err, ErrInvalidMove):
		return apperror.BadRequest("invalid_move", "A folder cannot be moved into itself or one of its subfolders")
	case errors.Is(err, ErrNotInTrash):
		return apperror.NotFound("not_found", "Not found")
	case errors.Is(err, ErrAlreadyCurrent):
		return apperror.Conflict("already_current", "That version is already the current one")
	case errors.Is(err, ErrCurrentVersion):
		return apperror.Conflict("current_version", "The current version cannot be deleted; delete or trash the file instead")
	case errors.Is(err, ErrVersionConflict):
		return apperror.Conflict("version_conflict", "The file was changed by someone else since the version you based your change on")
	case errors.Is(err, ErrRevisionConflict):
		return apperror.Conflict("revision_conflict", "The item was changed by someone else since the revision you based your change on")
	case errors.Is(err, ErrFolderNotEmpty):
		return apperror.Conflict("folder_not_empty", "The folder is not empty")
	case errors.Is(err, ErrChecksumMismatch):
		return apperror.BadRequest("checksum_mismatch", "The uploaded content does not match the SHA-256 that was declared")
	case errors.Is(err, blobcrypt.ErrCorrupt):
		return apperror.New(500, "content_corrupt", "The stored content failed its integrity check")
	case errors.Is(err, blobcrypt.ErrUnknownKey):
		return apperror.New(500, "content_unreadable", "The encryption key for this content is not available")
	case errors.Is(err, ErrInvalidCriteria):
		return apperror.BadRequest("invalid_search", "The search filters are not valid")
	case errors.Is(err, ErrTooDeep):
		return apperror.BadRequest("too_deep", fmt.Sprintf("Folders can be nested at most %d levels deep", MaxFolderDepth))
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, context.Canceled):
		return apperror.BadRequest("upload_incomplete", "The upload was interrupted before it finished")
	case errors.Is(err, os.ErrDeadlineExceeded):
		return apperror.New(408, "upload_timeout", "The upload stalled and timed out")
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return apperror.New(408, "upload_timeout", "The upload stalled and timed out")
	}
	return apperror.Internal(err)
}

func nameError(field string, err error) error {
	return apperror.Validation(map[string]string{field: err.Error()})
}

func validParent(id *string) error {
	if id != nil && !IsID(*id) {
		return apperror.Validation(map[string]string{"parent_id": "must be a folder id or null"})
	}
	return nil
}

// Contents lists a folder; an empty folderID means the top level.
func (s *Service) Contents(ctx context.Context, owner, folderID string) (Contents, error) {
	c := Contents{Breadcrumbs: []Crumb{}}
	var parent *string
	if folderID != "" {
		if !IsID(folderID) {
			return c, mapError(ErrNotFound)
		}
		f, err := s.store.GetFolder(ctx, owner, folderID)
		if err != nil {
			return c, mapError(err)
		}
		c.Folder = &f
		parent = &folderID
		if c.Breadcrumbs, err = s.store.Breadcrumbs(ctx, owner, folderID); err != nil {
			return c, mapError(err)
		}
	}
	var err error
	if c.Folders, err = s.store.ListFolders(ctx, owner, parent); err != nil {
		return c, mapError(err)
	}
	if c.Files, err = s.store.ListFiles(ctx, owner, parent); err != nil {
		return c, mapError(err)
	}
	return c, nil
}

func (s *Service) Usage(ctx context.Context, owner string) (Usage, error) {
	u, err := s.store.Usage(ctx, owner)
	return u, mapError(err)
}

func (s *Service) CreateFolder(ctx context.Context, owner string, parent *string, name string) (Folder, error) {
	if err := ValidateName(name); err != nil {
		return Folder{}, nameError("name", err)
	}
	if err := validParent(parent); err != nil {
		return Folder{}, err
	}
	f, err := s.store.CreateFolder(ctx, owner, parent, name)
	return f, mapError(err)
}

func (s *Service) UpdateFolder(ctx context.Context, owner, id string, name *string, parent ParentRef) (Folder, error) {
	if !IsID(id) {
		return Folder{}, mapError(ErrNotFound)
	}
	if name == nil && !parent.Set {
		return Folder{}, apperror.BadRequest("empty_update", "Provide a new name and/or a new parent_id")
	}
	if name != nil {
		if err := ValidateName(*name); err != nil {
			return Folder{}, nameError("name", err)
		}
	}
	if err := validParent(parent.ID); err != nil {
		return Folder{}, err
	}
	f, err := s.store.UpdateFolder(ctx, owner, id, name, parent)
	return f, mapError(err)
}

func (s *Service) DeleteFolder(ctx context.Context, owner, id string) error {
	if !IsID(id) {
		return mapError(ErrNotFound)
	}
	n, err := s.store.TrashFolder(ctx, owner, id)
	if err != nil {
		return mapError(err)
	}
	s.log.Info("folder trashed", "owner_id", owner, "folder_id", id, "files", n)
	return nil
}

func (s *Service) GetFile(ctx context.Context, owner, id string) (File, error) {
	if !IsID(id) {
		return File{}, mapError(ErrNotFound)
	}
	f, err := s.store.GetFile(ctx, owner, id)
	return f, mapError(err)
}

func (s *Service) OpenFile(ctx context.Context, owner, id string) (File, blobstore.Blob, error) {
	f, err := s.GetFile(ctx, owner, id)
	if err != nil {
		return File{}, nil, err
	}
	h, err := s.blobs.Open(f.StorageID)
	if errors.Is(err, blobstore.ErrNotFound) {
		s.log.Error("file content missing from storage", "file_id", f.ID, "storage_id", f.StorageID)
		return File{}, nil, apperror.New(500, "content_missing", "The stored content for this file is missing")
	}
	if err != nil {
		return File{}, nil, mapError(err)
	}
	return f, h, nil
}

// UploadInput describes one file arriving as a stream.
type UploadInput struct {
	OwnerID       string
	FolderID      *string
	Name          string
	Body          io.Reader
	ContentLength int64 // request size hint; <=0 when unknown
	Conflict      ConflictPolicy
}

// ingested is an object that has been streamed to storage but not yet registered in the database.
type ingested struct {
	blobstore.PutResult
	head []byte
}

// ingest streams body to a new object while enforcing the owner's quota early.
func (s *Service) ingest(ctx context.Context, owner string, body io.Reader, contentLength int64) (ingested, error) {
	usage, err := s.store.Usage(ctx, owner)
	if err != nil {
		return ingested{}, mapError(err)
	}
	available := usage.LimitBytes - usage.UsedBytes - s.tracker.total(owner)
	if contentLength > 0 && contentLength-uploadSlack > available {
		return ingested{}, mapError(ErrQuotaExceeded)
	}
	gr := &guardedReader{
		ctx: ctx, src: body, tracker: s.tracker, owner: owner,
		used: usage.UsedBytes, limit: usage.LimitBytes,
		refresh: func(ctx context.Context) (int64, int64, error) {
			u, err := s.store.Usage(ctx, owner)
			return u.UsedBytes, u.LimitBytes, err
		},
	}
	defer gr.release()
	res, err := s.blobs.Put(ctx, gr)
	if err != nil {
		return ingested{}, mapError(err)
	}
	return ingested{PutResult: res, head: gr.head}, nil
}

func (s *Service) Upload(ctx context.Context, in UploadInput) (File, error) {
	if err := ValidateName(in.Name); err != nil {
		return File{}, nameError("filename", err)
	}
	if err := validParent(in.FolderID); err != nil {
		return File{}, err
	}
	if in.FolderID != nil {
		// Fail before accepting any data if the destination is not ours.
		if _, err := s.store.GetFolder(ctx, in.OwnerID, *in.FolderID); err != nil {
			return File{}, mapError(err)
		}
	}
	start := time.Now()
	obj, err := s.ingest(ctx, in.OwnerID, in.Body, in.ContentLength)
	if err != nil {
		return File{}, err
	}
	policy := in.Conflict
	if policy == "" {
		policy = ConflictReject
	}
	f, err := s.store.CreateFile(ctx, NewFile{
		OwnerID: in.OwnerID, FolderID: in.FolderID, Name: in.Name,
		MimeType: DetectMIME(obj.head, in.Name), Size: obj.Size, StorageID: obj.ID, SHA256: obj.SHA256,
	}, policy)
	if err != nil {
		s.discard(obj.ID)
		return File{}, mapError(err)
	}
	s.log.Info("file uploaded", "owner_id", in.OwnerID, "file_id", f.ID, "bytes", f.Size,
		"duration_ms", time.Since(start).Milliseconds())
	return f, nil
}

// discard removes an object that never got a database row.
func (s *Service) discard(storageID string) {
	if err := s.blobs.Delete(storageID); err != nil {
		s.log.Error("failed to remove unreferenced object", "storage_id", storageID, "error", err)
	}
}

func (s *Service) UpdateFile(ctx context.Context, owner, id string, name *string, parent ParentRef) (File, error) {
	if !IsID(id) {
		return File{}, mapError(ErrNotFound)
	}
	if name == nil && !parent.Set {
		return File{}, apperror.BadRequest("empty_update", "Provide a new name and/or a new parent_id")
	}
	if name != nil {
		if err := ValidateName(*name); err != nil {
			return File{}, nameError("name", err)
		}
	}
	if err := validParent(parent.ID); err != nil {
		return File{}, err
	}
	f, err := s.store.UpdateFile(ctx, owner, id, name, parent)
	return f, mapError(err)
}

// CopyFile duplicates a file's content into a new object.
func (s *Service) CopyFile(ctx context.Context, owner, id string, dest ParentRef, name *string, policy ConflictPolicy) (File, error) {
	return s.CopyFileAs(ctx, owner, owner, id, dest, name, policy)
}

func (s *Service) CopyFileAs(ctx context.Context, srcOwner, dstOwner, id string, dest ParentRef, name *string, policy ConflictPolicy) (File, error) {
	owner := dstOwner
	src, err := s.GetFile(ctx, srcOwner, id)
	if err != nil {
		return File{}, err
	}
	target := src.FolderID
	if dest.Set {
		target = dest.ID
	}
	if err := validParent(target); err != nil {
		return File{}, err
	}
	newName := src.Name
	if name != nil {
		if err := ValidateName(*name); err != nil {
			return File{}, nameError("name", err)
		}
		newName = *name
	}
	if target != nil && (dstOwner != srcOwner || !samePtr(target, src.FolderID)) {
		if _, err := s.store.GetFolder(ctx, owner, *target); err != nil {
			return File{}, mapError(err)
		}
	}
	usage, err := s.store.Usage(ctx, owner)
	if err != nil {
		return File{}, mapError(err)
	}
	if usage.UsedBytes+s.tracker.total(owner)+src.Size > usage.LimitBytes {
		return File{}, mapError(ErrQuotaExceeded)
	}

	h, err := s.blobs.Open(src.StorageID)
	if errors.Is(err, blobstore.ErrNotFound) {
		s.log.Error("file content missing from storage", "file_id", src.ID, "storage_id", src.StorageID)
		return File{}, apperror.New(500, "content_missing", "The stored content for this file is missing")
	}
	if err != nil {
		return File{}, mapError(err)
	}
	defer h.Close()

	s.tracker.add(owner, src.Size)
	defer s.tracker.add(owner, -src.Size)

	res, err := s.blobs.Put(ctx, h)
	if err != nil {
		return File{}, mapError(err)
	}
	if res.Size != src.Size || hex.EncodeToString(res.SHA256) != src.SHA256 {
		s.discard(res.ID)
		s.log.Error("copy checksum mismatch: source object is corrupt", "file_id", src.ID)
		return File{}, apperror.New(500, "content_corrupt", "The stored content for this file failed its integrity check")
	}
	if policy == "" {
		policy = ConflictRename
	}
	f, err := s.store.CreateFile(ctx, NewFile{
		OwnerID: owner, FolderID: target, Name: newName, MimeType: src.MimeType,
		Size: res.Size, StorageID: res.ID, SHA256: res.SHA256,
		Activity: activity.FileCopied, ActivityDetail: map[string]any{"source": src.Name},
	}, policy)
	if err != nil {
		s.discard(res.ID)
		return File{}, mapError(err)
	}
	return f, nil
}

func (s *Service) DeleteFile(ctx context.Context, owner, id string) error {
	if !IsID(id) {
		return mapError(ErrNotFound)
	}
	return mapError(s.store.TrashFile(ctx, owner, id))
}

func (s *Service) sweepAfterDelete() {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := s.SweepDeletions(ctx, 500); err != nil {
		s.log.Warn("post-delete sweep failed; the periodic sweeper will retry", "error", err)
	}
}

func (s *Service) SweepDeletions(ctx context.Context, batch int) (int, error) {
	ids, err := s.store.PendingDeletions(ctx, batch)
	if err != nil {
		return 0, err
	}
	done := make([]string, 0, len(ids))
	for _, id := range ids {
		if err := s.blobs.Delete(id); err != nil {
			s.log.Error("failed to delete object; will retry", "storage_id", id, "error", err)
			continue
		}
		done = append(done, id)
	}
	return len(done), s.store.ForgetDeletions(ctx, done)
}

func (s *Service) Maintain(ctx context.Context) {
	for {
		n, err := s.SweepDeletions(ctx, 1000)
		if err != nil {
			s.log.Error("deletion sweep failed", "error", err)
			break
		}
		if n < 1000 {
			break
		}
	}
	s.maintainRetention(ctx)
	for {
		n, err := s.SweepDeletions(ctx, 1000)
		if err != nil || n < 1000 {
			break
		}
	}
	if m, ok := s.blobs.(interface{ Maintain(context.Context) }); ok {
		m.Maintain(ctx)
	}
	if n, err := s.blobs.CleanTemp(24 * time.Hour); err != nil {
		s.log.Error("temp cleanup failed", "error", err)
	} else if n > 0 {
		s.log.Info("removed stale temporary upload files", "count", n)
	}
}

func (s *Service) Trash(ctx context.Context, owner string) ([]TrashEntry, error) {
	entries, err := s.store.ListTrash(ctx, owner)
	if err != nil {
		return nil, mapError(err)
	}
	if s.trashKeep > 0 {
		for i := range entries {
			t := entries[i].DeletedAt.Add(s.trashKeep)
			entries[i].PurgeAt = &t
		}
	}
	return entries, nil
}

func trashKind(kind string) (TrashKind, error) {
	k := TrashKind(kind)
	if !k.Valid() {
		return "", mapError(ErrNotFound)
	}
	return k, nil
}

func (s *Service) RestoreTrash(ctx context.Context, owner, kind, id string) (Restored, error) {
	k, err := trashKind(kind)
	if err != nil || !IsID(id) {
		return Restored{}, mapError(ErrNotFound)
	}
	r, err := s.store.RestoreTrash(ctx, owner, k, id)
	return r, mapError(err)
}

func (s *Service) PurgeTrash(ctx context.Context, owner, kind, id string) error {
	k, err := trashKind(kind)
	if err != nil || !IsID(id) {
		return mapError(ErrNotFound)
	}
	if _, err := s.store.PurgeTrash(ctx, owner, k, id); err != nil {
		return mapError(err)
	}
	s.sweepAfterDelete()
	return nil
}

func (s *Service) EmptyTrash(ctx context.Context, owner string) (int64, error) {
	n, err := s.store.EmptyTrash(ctx, owner)
	if err != nil {
		return 0, mapError(err)
	}
	s.sweepAfterDelete()
	return n, nil
}

// DiscardUpload permanently removes a file that was created by a request that then turned out to be invalid.
func (s *Service) DiscardUpload(ctx context.Context, owner, id string) error {
	if err := s.store.DiscardFile(ctx, owner, id); err != nil {
		return mapError(err)
	}
	s.sweepAfterDelete()
	return nil
}

func (s *Service) maintainRetention(ctx context.Context) {
	if s.trashKeep > 0 {
		n, err := s.store.PurgeExpiredTrash(ctx, time.Now().Add(-s.trashKeep), 100)
		if err != nil {
			s.log.Error("trash cleanup failed", "error", err)
		} else if n > 0 {
			s.log.Info("expired trash entries deleted", "count", n)
		}
	}
	if s.versionMaxAge > 0 {
		n, err := s.store.PruneOldVersions(ctx, time.Now().Add(-s.versionMaxAge), 100)
		if err != nil {
			s.log.Error("version pruning failed", "error", err)
		} else if n > 0 {
			s.log.Info("old file versions deleted", "count", n)
		}
	}
}

func (s *Service) Versions(ctx context.Context, owner, fileID string) ([]Version, error) {
	if !IsID(fileID) {
		return nil, mapError(ErrNotFound)
	}
	v, err := s.store.ListVersions(ctx, owner, fileID)
	return v, mapError(err)
}

func (s *Service) OpenVersion(ctx context.Context, owner, fileID string, number int) (File, Version, blobstore.Blob, error) {
	f, err := s.GetFile(ctx, owner, fileID)
	if err != nil {
		return File{}, Version{}, nil, err
	}
	v, err := s.store.GetVersion(ctx, owner, fileID, number)
	if err != nil {
		return File{}, Version{}, nil, mapError(err)
	}
	h, err := s.blobs.Open(v.StorageID)
	if errors.Is(err, blobstore.ErrNotFound) {
		s.log.Error("version content missing from storage", "file_id", fileID, "version", number)
		return File{}, Version{}, nil, apperror.New(500, "content_missing", "The stored content for this version is missing")
	}
	if err != nil {
		return File{}, Version{}, nil, mapError(err)
	}
	return f, v, h, nil
}

func (s *Service) UploadVersion(ctx context.Context, owner, fileID string, body io.Reader, contentLength int64) (File, Version, error) {
	f, err := s.GetFile(ctx, owner, fileID)
	if err != nil {
		return File{}, Version{}, err
	}
	obj, err := s.ingest(ctx, owner, body, contentLength)
	if err != nil {
		return File{}, Version{}, err
	}
	nf, v, err := s.store.AddVersion(ctx, owner, fileID, NewVersion{
		StorageID: obj.ID, Size: obj.Size, SHA256: obj.SHA256, MimeType: DetectMIME(obj.head, f.Name),
	})
	if err != nil {
		s.discard(obj.ID)
		return File{}, Version{}, mapError(err)
	}
	s.sweepAfterDelete()
	return nf, v, nil
}

// RestoreVersion makes an old revision current again by recording a NEW version with a verified copy of its content.
func (s *Service) RestoreVersion(ctx context.Context, owner, fileID string, number int) (File, Version, error) {
	f, err := s.GetFile(ctx, owner, fileID)
	if err != nil {
		return File{}, Version{}, err
	}
	src, err := s.store.GetVersion(ctx, owner, fileID, number)
	if err != nil {
		return File{}, Version{}, mapError(err)
	}
	if src.IsCurrent {
		return File{}, Version{}, mapError(ErrAlreadyCurrent)
	}
	usage, err := s.store.Usage(ctx, owner)
	if err != nil {
		return File{}, Version{}, mapError(err)
	}
	if usage.UsedBytes+s.tracker.total(owner)+src.Size > usage.LimitBytes {
		return File{}, Version{}, mapError(ErrQuotaExceeded)
	}
	h, err := s.blobs.Open(src.StorageID)
	if errors.Is(err, blobstore.ErrNotFound) {
		return File{}, Version{}, apperror.New(500, "content_missing", "The stored content for this version is missing")
	}
	if err != nil {
		return File{}, Version{}, mapError(err)
	}
	defer h.Close()
	s.tracker.add(owner, src.Size)
	defer s.tracker.add(owner, -src.Size)

	res, err := s.blobs.Put(ctx, h)
	if err != nil {
		return File{}, Version{}, mapError(err)
	}
	if res.Size != src.Size || hex.EncodeToString(res.SHA256) != src.SHA256 {
		s.discard(res.ID)
		s.log.Error("restore checksum mismatch: version object is corrupt", "file_id", fileID, "version", number)
		return File{}, Version{}, apperror.New(500, "content_corrupt", "The stored content for this version failed its integrity check")
	}
	n := number
	nf, v, err := s.store.AddVersion(ctx, owner, f.ID, NewVersion{
		StorageID: res.ID, Size: res.Size, SHA256: res.SHA256, MimeType: src.MimeType, RestoredFrom: &n,
	})
	if err != nil {
		s.discard(res.ID)
		return File{}, Version{}, mapError(err)
	}
	s.sweepAfterDelete()
	return nf, v, nil
}

func (s *Service) DeleteVersion(ctx context.Context, owner, fileID string, number int) error {
	if !IsID(fileID) {
		return mapError(ErrNotFound)
	}
	if err := s.store.DeleteVersion(ctx, owner, fileID, number); err != nil {
		return mapError(err)
	}
	s.sweepAfterDelete()
	return nil
}

// SearchParams is the validated, API-level form of a search.
type SearchParams struct {
	Text      string
	Category  string
	Ext       string
	FolderID  string
	Recursive *bool
	After     *time.Time
	Before    *time.Time
	Sort      string
	Desc      bool
	Limit     int
	Offset    int
}

func (s *Service) Search(ctx context.Context, owner string, p SearchParams) (SearchResult, error) {
	q := SearchQuery{
		Text: strings.TrimSpace(p.Text), Category: p.Category, Ext: p.Ext, Sort: p.Sort, Desc: p.Desc,
		Limit: p.Limit, Offset: p.Offset, ModifiedAt: p.After, ModifiedTo: p.Before,
	}
	if len(q.Text) > 255 {
		return SearchResult{}, apperror.Validation(map[string]string{"q": "must be at most 255 characters"})
	}
	if q.Category != "" {
		ok := false
		for _, c := range Categories() {
			ok = ok || c == q.Category
		}
		if !ok {
			return SearchResult{}, apperror.Validation(map[string]string{"type": "must be one of " + strings.Join(Categories(), ", ")})
		}
	}
	if q.Sort != "" && q.Sort != "name" && q.Sort != "size" && q.Sort != "modified" {
		return SearchResult{}, apperror.Validation(map[string]string{"sort": "must be name, size or modified"})
	}
	if p.After != nil && p.Before != nil && !p.After.Before(*p.Before) {
		return SearchResult{}, apperror.Validation(map[string]string{"modified_after": "must be earlier than modified_before"})
	}
	switch p.FolderID {
	case "":
		q.Recursive = true
	case "root":
		q.Scope = ParentRef{Set: true}
		q.Recursive = p.Recursive != nil && *p.Recursive
	default:
		if !IsID(p.FolderID) {
			return SearchResult{}, mapError(ErrNotFound)
		}
		id := p.FolderID
		q.Scope = ParentRef{Set: true, ID: &id}
		q.Recursive = p.Recursive == nil || *p.Recursive
	}
	res, err := s.store.Search(ctx, owner, q)
	return res, mapError(err)
}

func (s *Service) Recent(ctx context.Context, owner string, limit int) ([]SearchItem, error) {
	items, err := s.store.Recent(ctx, owner, limit)
	return items, mapError(err)
}

// RecordDownload notes that the owner downloaded a file.
func (s *Service) RecordDownload(ctx context.Context, owner string, f File, version int) {
	d := map[string]any{}
	if version > 0 {
		d["version"] = version
	}
	if err := s.store.LogActivity(ctx, activity.Event{OwnerID: owner, Name: activity.FileDownloaded, FileID: f.ID, ItemName: f.Name, Detail: d}); err != nil {
		s.log.Warn("could not record download", "file_id", f.ID, "error", err)
	}
}

// GetLive returns a live file with no ownership check.
func (s *Service) GetLive(ctx context.Context, id string) (File, error) {
	if !IsID(id) {
		return File{}, mapError(ErrNotFound)
	}
	f, err := s.store.GetLiveFile(ctx, id)
	return f, mapError(err)
}

func (s *Service) OpenBlob(f File) (blobstore.Blob, error) {
	h, err := s.blobs.Open(f.StorageID)
	if errors.Is(err, blobstore.ErrNotFound) {
		s.log.Error("file content missing from storage", "file_id", f.ID)
		return nil, apperror.New(500, "content_missing", "The stored content for this file is missing")
	}
	return h, mapError(err)
}

func (s *Service) UndoVersion(ctx context.Context, owner, fileID string, number int) error {
	if err := s.store.UndoVersion(ctx, owner, fileID, number); err != nil {
		return mapError(err)
	}
	s.sweepAfterDelete()
	return nil
}
