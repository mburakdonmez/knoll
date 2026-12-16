package model

import "time"

// File types of FileEntry.Type and FileEntry.LinkType.
const (
	FileTypeFile  = "file"
	FileTypeDir   = "dir"
	FileTypeLink  = "link"
	FileTypeOther = "other" // fifo, socket, device
)

// AsRoot is the value of the `as` query parameter of the file endpoints that
// runs the operation as root instead of the den user. It needs manage.
const AsRoot = "root"

// FileEntry is one entry of a den folder.
type FileEntry struct {
	Name string `json:"name"`
	Type string `json:"type"` // FileType*
	Size int64  `json:"size"`
	// Mode is the octal permission bits with setuid, setgid and sticky, for example "0755".
	Mode  string    `json:"mode"`
	UID   int       `json:"uid"`
	GID   int       `json:"gid"`
	User  string    `json:"user,omitempty"` // owner name from /etc/passwd; empty when unknown
	MTime time.Time `json:"mtime"`
	// LinkTarget is the target of a symbolic link, as stored in the link.
	LinkTarget string `json:"link_target,omitempty"`
	// LinkType is the type a symbolic link points to: file, dir or other. Empty for a broken link.
	LinkType string `json:"link_type,omitempty"`
}

// FileList is GET /api/v1/dens/{id}/fs/list.
type FileList struct {
	Path    string      `json:"path"`
	Entries []FileEntry `json:"entries"`
}

// FileStat is GET /api/v1/dens/{id}/fs/stat and the answer of the fs
// actions that make or change one path.
type FileStat struct {
	Path string `json:"path"`
	FileEntry
}

// MkdirRequest is POST /api/v1/dens/{id}/fs/mkdir. Missing parents are made.
type MkdirRequest struct {
	Path string `json:"path"`
}

// MoveRequest is POST /api/v1/dens/{id}/fs/move and /fs/copy. To is the
// full new path, not the folder to put From in.
type MoveRequest struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Overwrite replaces an existing To (a folder with all its content).
	// Without it an existing To is 409 conflict with detail "exists".
	Overwrite bool `json:"overwrite,omitempty"`
}

// DeleteRequest is POST /api/v1/dens/{id}/fs/delete.
type DeleteRequest struct {
	Paths []string `json:"paths"`
	// Recursive deletes folders with their content. Without it only empty folders go.
	Recursive bool `json:"recursive,omitempty"`
}

// ChmodRequest is POST /api/v1/dens/{id}/fs/chmod.
type ChmodRequest struct {
	Path string `json:"path"`
	Mode string `json:"mode"` // octal, for example "644" or "0755"
}

// DiskUsage is GET /api/v1/dens/{id}/fs/du.
type DiskUsage struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"` // disk usage (du -k × 1024)
	// Partial is true when some subfolders could not be read.
	Partial bool `json:"partial,omitempty"`
}

// Archive formats of GET /api/v1/dens/{id}/fs/archive.
const (
	ArchiveTarGz = "tar.gz"
	ArchiveZip   = "zip"
)

// Error details of the file endpoints.
const (
	// DetailExists (409 conflict): the target path exists and overwrite is false.
	DetailExists = "exists"
	// DetailModified (412): the file changed after the if_mtime of the PUT.
	DetailModified = "modified"
	// DetailPermission (403 forbidden): the den user may not do this
	// (a file system permission, not a team rule). As root may work.
	DetailPermission = "permission_denied"
	// DetailNotEmpty (409 conflict): a folder to delete has content and recursive is false.
	DetailNotEmpty = "not_empty"
)
