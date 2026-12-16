package model

import "time"

// A den archive (docs/cli.md, "Export and import a den") is a zstd stream of one tar with these
// entries, in this order: ArchiveManifestName, then ArchivePartRootFS when the manifest lists
// it, then ArchivePartHome when the manifest lists it. Nothing else.
const (
	// DenArchiveFormat is the value of DenArchiveManifest.Format.
	DenArchiveFormat = "knoll-den"
	// DenArchiveVersion is the only archive version that this build writes and reads.
	DenArchiveVersion = 1
	// DenArchiveExt is the file name extension of a den archive.
	DenArchiveExt = ".den.tar.zst"

	ArchiveManifestName = "manifest.json"
	// ArchivePartRootFS is a docker save archive of one image, tagged only with
	// DenArchiveManifest.ImageRef: the root file system of the den without /home/knoll.
	ArchivePartRootFS = "rootfs.tar"
	// ArchivePartHome is a tar of /home/knoll: every entry is "knoll" or under "knoll/".
	ArchivePartHome = "home.tar"
)

// DenArchiveManifest is manifest.json of a den archive.
type DenArchiveManifest struct {
	Format     string    `json:"format"`  // DenArchiveFormat
	Version    int       `json:"version"` // DenArchiveVersion
	ExportedAt time.Time `json:"exported_at"`
	// ExportedBy names the program that wrote the archive, for people only.
	ExportedBy string `json:"exported_by,omitempty"`
	// ImageRef is the only tag of the rootfs part: knoll-clone/<12 hex>:<tag>. Empty without that part.
	ImageRef string           `json:"image_ref,omitempty"`
	Den      DenArchiveDen    `json:"den"`
	Parts    []DenArchivePart `json:"parts"`
}

// DenArchiveDen is the den of an archive: its settings, never its secrets, forwards or entrances.
type DenArchiveDen struct {
	Name string  `json:"name"`
	Kind DenKind `json:"kind"`
	// Image is the base image of the den. The rootfs part replaces it on import.
	Image string `json:"image"`
	// Engine and Isolation of the den when it was exported. Import never takes runc from
	// the archive: only runsc can raise the isolation default of the target runtime.
	Engine    string            `json:"engine,omitempty"`
	Isolation string            `json:"isolation,omitempty"`
	Arch      string            `json:"arch,omitempty"` // of the rootfs part: amd64, arm64
	Resources Resources         `json:"resources"`
	Display   *Display          `json:"display,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"` // the labels the user set
	// Managed: the den runs the Knoll den image contract (user knoll, home volume).
	Managed   bool          `json:"managed"`
	CreatedAt time.Time     `json:"created_at"`
	Ports     []ArchivePort `json:"ports"`
}

// ArchivePort is a port setting of an archived den.
type ArchivePort struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"` // tcp or udp
	Name     string `json:"name,omitempty"`
	HTTP     bool   `json:"http"`
	Enabled  bool   `json:"enabled"`
}

// DenArchivePart is one part of a den archive: its size and SHA-256 (hex) as stored in the tar.
type DenArchivePart struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// ImportDenRequest holds the query of POST /api/v1/imports; the body is the archive.
type ImportDenRequest struct {
	Name   string // empty: the name in the archive, or <name>-copy when it is taken
	Engine string // empty: the default runtime of the node
}

// LocalDenExportRequest is POST /api/v1/local/den-exports of a local hub: it saves the archive of
// a den to Path on this machine. The desktop app uses it: its webview cannot save a browser download.
type LocalDenExportRequest struct {
	Node string `json:"node"`
	Den  string `json:"den"`
	Live bool   `json:"live,omitempty"` // copy a running den without a stop
	Path string `json:"path"`           // absolute file path on this machine; ~ is the home folder
}

// Query parameters of the den archive endpoints.
const (
	ArchiveQueryLive    = "live"    // GET /api/v1/dens/{id}/export?live=true: copy a running den without a stop
	ArchiveQueryName    = "name"    // POST /api/v1/imports?name=
	ArchiveQueryRuntime = "runtime" // POST /api/v1/imports?runtime=docker|builtin
)
