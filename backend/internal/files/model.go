package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
)

// Folder is a directory node.
type Folder struct {
	ID        string    `json:"id"`
	ParentID  *string   `json:"parent_id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// File is a stored file's metadata.
type File struct {
	ID        string    `json:"id"`
	FolderID  *string   `json:"folder_id"`
	Name      string    `json:"name"`
	MimeType  string    `json:"mime_type"`
	Size      int64     `json:"size_bytes"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	StorageID string    `json:"-"`
}

// Crumb is one ancestor in a breadcrumb trail.
type Crumb struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Contents is what the explorer shows for one folder (or the root).
type Contents struct {
	Folder      *Folder  `json:"folder"`
	Breadcrumbs []Crumb  `json:"breadcrumbs"`
	Folders     []Folder `json:"folders"`
	Files       []File   `json:"files"`

	Owner       OwnerInfo   `json:"owner"`
	Permissions Permissions `json:"permissions"`
}

// OwnerInfo is the public profile of a user whose files others can browse.
type OwnerInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	IsYou       bool   `json:"is_you,omitempty"`
}

// Permissions is what the signed-in user may do in one owner's space.
type Permissions struct {
	CanModify bool `json:"can_modify"`
	CanUpload bool `json:"can_upload"`
}

// Usage is a user's storage consumption.
type Usage struct {
	UsedBytes   int64 `json:"used_bytes"`
	LimitBytes  int64 `json:"limit_bytes"`
	FileCount   int64 `json:"file_count"`
	FolderCount int64 `json:"folder_count"`
}

// ConflictPolicy says what to do when the target name is already taken.
type ConflictPolicy string

const (
	ConflictReject ConflictPolicy = "reject"
	ConflictRename ConflictPolicy = "rename"
)

// ParentRef distinguishes "leave the parent alone" (Set=false) from "move to the root" (Set=true, ID=nil) and "move into folder X".
type ParentRef struct {
	Set bool
	ID  *string
}

// UnmarshalJSON records that the field was present (Set) and whether it held a folder id or null (top level).
func (p *ParentRef) UnmarshalJSON(b []byte) error {
	p.Set, p.ID = true, nil
	if string(bytes.TrimSpace(b)) == "null" {
		return nil
	}
	var id string
	if err := json.Unmarshal(b, &id); err != nil {
		return err
	}
	p.ID = &id
	return nil
}

var (
	ErrNotFound      = errors.New("files: not found")
	ErrNameConflict  = errors.New("files: name already exists in this folder")
	ErrQuotaExceeded = errors.New("files: storage quota exceeded")
	ErrInvalidMove   = errors.New("files: cannot move a folder into itself or its descendants")
	ErrTooDeep       = errors.New("files: folder nesting too deep")
)

const MaxFolderDepth = 64

// Version is one retained revision of a file.
type Version struct {
	Number       int       `json:"version"`
	Size         int64     `json:"size_bytes"`
	MimeType     string    `json:"mime_type"`
	SHA256       string    `json:"sha256"`
	CreatedAt    time.Time `json:"created_at"`
	RestoredFrom *int      `json:"restored_from"`
	IsCurrent    bool      `json:"is_current"`
	StorageID    string    `json:"-"`
}

// NewVersion describes an already-stored object that becomes a file's new current version.
type NewVersion struct {
	StorageID    string
	Size         int64
	SHA256       []byte
	MimeType     string
	RestoredFrom *int
}

// TrashKind says which table a trash entry lives in.
type TrashKind string

const (
	TrashFileKind   TrashKind = "file"
	TrashFolderKind TrashKind = "folder"
)

func (k TrashKind) Valid() bool { return k == TrashFileKind || k == TrashFolderKind }

// TrashEntry is one item the user deleted (a file, or a folder with its whole subtree).
type TrashEntry struct {
	Kind         TrashKind  `json:"kind"`
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	MimeType     string     `json:"mime_type,omitempty"`
	Size         int64      `json:"size_bytes"`
	FileCount    int64      `json:"file_count"`
	DeletedAt    time.Time  `json:"deleted_at"`
	OriginalPath string     `json:"original_path"`
	PurgeAt      *time.Time `json:"purge_at"` // when automatic cleanup will remove it; nil = never
}

// Restored reports where a trash entry ended up.
type Restored struct {
	Kind     TrashKind `json:"kind"`
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	ParentID *string   `json:"parent_id"`
	// Relocated is true when the original folder no longer exists (or is itself in the trash) and the item went to the top level instead.
	Relocated bool `json:"relocated"`
	Renamed   bool `json:"renamed"`
}

// SearchQuery selects files (and folders) by name, type, date and location.
type SearchQuery struct {
	Text       string
	Category   string // see Categories; "" = any, "folder" = folders only
	Ext        string
	Scope      ParentRef
	Recursive  bool
	ModifiedAt *time.Time
	ModifiedTo *time.Time // modified before
	Sort       string
	Desc       bool
	Limit      int
	Offset     int
}

// SearchItem is one result row (also used for the Recent list).
type SearchItem struct {
	Kind      string    `json:"kind"`
	ID        string    `json:"id"`
	ParentID  *string   `json:"parent_id"`
	Name      string    `json:"name"`
	MimeType  string    `json:"mime_type"`
	Size      int64     `json:"size_bytes"`
	Category  string    `json:"category"`
	Path      string    `json:"path"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type SearchResult struct {
	Items  []SearchItem `json:"items"`
	Total  int          `json:"total"`
	Limit  int          `json:"limit"`
	Offset int          `json:"offset"`
}

var (
	ErrNotInTrash      = errors.New("files: item is not in the trash")
	ErrAlreadyCurrent  = errors.New("files: that version is already the current one")
	ErrCurrentVersion  = errors.New("files: the current version cannot be deleted")
	ErrInvalidCriteria = errors.New("files: invalid search criteria")
)

var (
	ErrVersionConflict  = errors.New("files: the file changed since the supplied version")
	ErrRevisionConflict = errors.New("files: the item changed since the supplied revision")
	ErrFolderNotEmpty   = errors.New("files: the folder is not empty")
)

// NewFile is everything needed to register an uploaded (or copied) object.
type NewFile struct {
	OwnerID   string
	FolderID  *string
	Name      string
	MimeType  string
	Size      int64
	StorageID string
	SHA256    []byte

	Activity       string
	ActivityDetail map[string]any
}

// Store is the persistence port for this module.
// Store is everything the Service needs from persistence, grouped by concern.
type Store interface {
	TreeStore
	TrashStore
	VersionStore
	SearchStore
	OwnerStore
	BlobQueue

	LogActivity(ctx context.Context, e activity.Event) error
	// GetLiveFile returns a live file regardless of owner.
	GetLiveFile(ctx context.Context, id string) (File, error)
}

// TreeStore reads and mutates the folder tree and the files in it.
type TreeStore interface {
	GetFolder(ctx context.Context, owner, id string) (Folder, error)
	Breadcrumbs(ctx context.Context, owner, folderID string) ([]Crumb, error)
	ListFolders(ctx context.Context, owner string, parent *string) ([]Folder, error)
	ListFiles(ctx context.Context, owner string, parent *string) ([]File, error)
	GetFile(ctx context.Context, owner, id string) (File, error)
	Usage(ctx context.Context, owner string) (Usage, error)

	CreateFolder(ctx context.Context, owner string, parent *string, name string) (Folder, error)
	UpdateFolder(ctx context.Context, owner, id string, newName *string, parent ParentRef) (Folder, error)
	CreateFile(ctx context.Context, nf NewFile, policy ConflictPolicy) (File, error)
	UpdateFile(ctx context.Context, owner, id string, newName *string, parent ParentRef) (File, error)
}

// TrashStore implements soft delete and permanent removal.
type TrashStore interface {
	TrashFile(ctx context.Context, owner, id string) error
	TrashFolder(ctx context.Context, owner, id string) (int64, error)
	ListTrash(ctx context.Context, owner string) ([]TrashEntry, error)
	RestoreTrash(ctx context.Context, owner string, kind TrashKind, id string) (Restored, error)
	PurgeTrash(ctx context.Context, owner string, kind TrashKind, id string) (int64, error)
	EmptyTrash(ctx context.Context, owner string) (int64, error)
	// PurgeExpiredTrash permanently deletes entries trashed before cutoff, across all owners, handling at most limit entries per call.
	PurgeExpiredTrash(ctx context.Context, cutoff time.Time, limit int) (int, error)
	DiscardFile(ctx context.Context, owner, id string) error
}

// VersionStore manages a file's version history.
type VersionStore interface {
	ListVersions(ctx context.Context, owner, fileID string) ([]Version, error)
	GetVersion(ctx context.Context, owner, fileID string, number int) (Version, error)
	AddVersion(ctx context.Context, owner, fileID string, nv NewVersion) (File, Version, error)
	DeleteVersion(ctx context.Context, owner, fileID string, number int) error
	// UndoVersion removes the newest version and points the file back at the one before it.
	UndoVersion(ctx context.Context, owner, fileID string, number int) error
	// PruneOldVersions purges non-current versions created before cutoff.
	PruneOldVersions(ctx context.Context, cutoff time.Time, limit int) (int, error)
}

// SearchStore answers search and recent-file queries.
type SearchStore interface {
	Search(ctx context.Context, owner string, q SearchQuery) (SearchResult, error)
	Recent(ctx context.Context, owner string, limit int) ([]SearchItem, error)
}

// OwnerStore resolves who owns what, for the shared-access policy.
type OwnerStore interface {
	FileOwner(ctx context.Context, id string) (string, error)
	FolderOwner(ctx context.Context, id string) (string, error)
	GetOwner(ctx context.Context, id string) (OwnerInfo, error)
	ListOwners(ctx context.Context) ([]OwnerInfo, error)
}

// BlobQueue is the list of stored objects waiting to be deleted from disk.
type BlobQueue interface {
	PendingDeletions(ctx context.Context, limit int) ([]string, error)
	ForgetDeletions(ctx context.Context, storageIDs []string) error
}

// A category groups file types for filtering and for choosing an icon.
type category struct {
	name  string
	mimes []string
	exts  []string
}

var categories = []category{
	{"image", []string{"image/"}, []string{"png", "jpg", "jpeg", "gif", "webp", "bmp", "svg", "avif", "heic", "tiff"}},
	{"video", []string{"video/"}, []string{"mp4", "mkv", "mov", "avi", "webm", "m4v"}},
	{"audio", []string{"audio/"}, []string{"mp3", "flac", "wav", "ogg", "m4a", "opus", "aac"}},
	{"pdf", []string{"application/pdf"}, []string{"pdf"}},
	{"document", []string{"application/msword", "application/rtf", "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"application/vnd.oasis.opendocument.text", "application/epub+zip"}, []string{"doc", "docx", "odt", "rtf", "epub"}},
	{"spreadsheet", []string{"application/vnd.ms-excel", "text/csv", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"application/vnd.oasis.opendocument.spreadsheet"}, []string{"xls", "xlsx", "ods", "csv", "tsv"}},
	{"presentation", []string{"application/vnd.ms-powerpoint", "application/vnd.openxmlformats-officedocument.presentationml.presentation",
		"application/vnd.oasis.opendocument.presentation"}, []string{"ppt", "pptx", "odp"}},
	{"archive", []string{"application/zip", "application/gzip", "application/x-tar", "application/x-7z-compressed",
		"application/vnd.rar", "application/x-rar-compressed", "application/x-bzip2", "application/x-xz"}, []string{"zip", "tar", "gz", "tgz", "7z", "rar", "bz2", "xz"}},
	{"text", []string{"text/", "application/json", "application/xml", "application/javascript", "application/x-yaml", "application/toml"},
		[]string{"txt", "md", "markdown", "json", "xml", "yaml", "yml", "toml", "ini", "cfg", "conf", "log", "go", "py", "js", "ts", "tsx", "jsx", "c", "h", "cpp", "rs", "java", "sh", "sql", "html", "css", "tex"}},
}

func Categories() []string {
	out := make([]string, 0, len(categories)+2)
	for _, c := range categories {
		out = append(out, c.name)
	}
	return append(out, "other", "folder")
}

func extOf(name string) string {
	return strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
}

func (c category) matches(mime, ext string) bool {
	for _, m := range c.mimes {
		if m == mime || (strings.HasSuffix(m, "/") && strings.HasPrefix(mime, m)) {
			return true
		}
	}
	if ext != "" {
		for _, e := range c.exts {
			if e == ext {
				return true
			}
		}
	}
	return false
}

// Classify returns the category of a file: the first category in table order that matches by media type or extension, or "other".
func Classify(mime, name string) string {
	mime, ext := strings.ToLower(mime), extOf(name)
	for _, c := range categories {
		if c.matches(mime, ext) {
			return c.name
		}
	}
	return "other"
}

func categorySQL(name, mimeCol, nameCol string) (string, bool) {
	match := func(c category) string {
		var parts []string
		for _, m := range c.mimes {
			if strings.HasSuffix(m, "/") {
				parts = append(parts, mimeCol+" LIKE '"+m+"%'")
			} else {
				parts = append(parts, mimeCol+" = '"+m+"'")
			}
		}
		parts = append(parts, "lower("+nameCol+") ~ '\\.("+strings.Join(c.exts, "|")+")$'")
		return "(" + strings.Join(parts, " OR ") + ")"
	}
	if name == "other" {
		all := make([]string, len(categories))
		for i, c := range categories {
			all[i] = match(c)
		}
		return "NOT (" + strings.Join(all, " OR ") + ")", true
	}
	var earlier []string
	for _, c := range categories {
		if c.name == name {
			cond := match(c)
			if len(earlier) > 0 {
				cond += " AND NOT (" + strings.Join(earlier, " OR ") + ")"
			}
			return "(" + cond + ")", true
		}
		earlier = append(earlier, match(c))
	}
	return "", false
}

const defaultMIME = "application/octet-stream"

const SniffLen = 512

// DetectMIME decides a file's media type from its first bytes and its name.
func DetectMIME(head []byte, name string) string {
	if len(head) > SniffLen {
		head = head[:SniffLen]
	}
	mt := bareType(http.DetectContentType(head))
	if mt == defaultMIME || mt == "text/plain" {
		if byExt := bareType(mime.TypeByExtension(strings.ToLower(filepath.Ext(name)))); byExt != "" {
			mt = byExt
		}
	}
	if mt == "" {
		return defaultMIME
	}
	return mt
}

func bareType(v string) string {
	if v == "" {
		return ""
	}
	mt, _, err := mime.ParseMediaType(v)
	if err != nil || len(mt) > 127 || !strings.Contains(mt, "/") {
		return ""
	}
	return mt
}
