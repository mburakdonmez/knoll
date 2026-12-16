package model

import "time"

// Recording formats (RecordOptions.Format).
const (
	RecordFormatMP4  = "mp4"  // H.264 in fragmented MP4 (default)
	RecordFormatWebM = "webm" // VP9 in WebM
)

// Where a recording is written (Recording.Where).
const (
	RecordOnNode = "node"  // a file on the node host, written by the node
	RecordLocal  = "local" // a file on the user's machine, written by the local hub
)

// Recording states.
const (
	RecordingRunning = "running"
	RecordingDone    = "done"
	RecordingFailed  = "failed"
)

// Why a recording ended (Recording.StopReason).
const (
	StopUser        = "user"         // Stop in the UI, the CLI, MCP or the Jobs panel
	StopMaxDuration = "max_duration" // RecordOptions.MaxDurationSec reached
	StopMaxSize     = "max_size"     // RecordOptions.MaxBytes reached
	StopDenStopped  = "den_stopped"  // the den stopped or was deleted
	StopRestart     = "restart"      // a local recording: the local Knoll stopped
)

// Defaults and limits of RecordOptions.
const (
	RecordFPSDefault = 15
	RecordFPSMax     = 30
	RecordScaleMin   = 0.25
)

// RecordOptions are the encoder options of a recording.
type RecordOptions struct {
	Format string `json:"format,omitempty"` // mp4 (default) or webm
	FPS    int    `json:"fps,omitempty"`    // 1-30, 0: 15
	// Scale of the picture, 0.25-1 (0: 1). The size stays even.
	Scale float64 `json:"scale,omitempty"`
	// MaxDurationSec and MaxBytes stop the recording (0: no limit).
	MaxDurationSec int64 `json:"max_duration_sec,omitempty"`
	MaxBytes       int64 `json:"max_bytes,omitempty"`
}

// RecordingRequest is POST /api/v1/dens/{id}/recordings: a recording
// written on the node.
type RecordingRequest struct {
	RecordOptions
	// Dir is a folder on the node host: the default folder or one inside an
	// allowed folder (RecordFolders). Empty: $KNOLL_HOME/recordings/<den>.
	Dir string `json:"dir,omitempty"`
	// Name is the file name without the extension. It may use {den},
	// {date} (2006-01-02) and {time} (150405). Empty: "{den}-{date}-{time}".
	// An existing file is never overwritten: a suffix -1, -2 ... is added.
	Name string `json:"name,omitempty"`
}

// RecordingPart is one file of a recording. A recording that continues after
// a node restart gets a new part ("<name>.part2.mp4").
type RecordingPart struct {
	Path        string     `json:"path"`
	Bytes       int64      `json:"bytes"`
	DurationSec float64    `json:"duration_sec"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
}

// Recording is one screen recording of a desktop den.
type Recording struct {
	ID    string `json:"id"`    // "rec_" + 12 hex
	Where string `json:"where"` // node or local
	// NodeID and NodeRef name the node of the den. NodeRef is set on local
	// recordings (the hub ref of the node).
	NodeID     string `json:"node_id,omitempty"`
	NodeRef    string `json:"node_ref,omitempty"`
	DenID      string `json:"den_id"`
	DenName    string `json:"den_name"`
	State      string `json:"state"` // running, done or failed
	Error      string `json:"error,omitempty"`
	StopReason string `json:"stop_reason,omitempty"`
	RecordOptions
	// Path is the file of the first part: a node host path (node) or a path
	// on the user's machine (local).
	Path  string          `json:"path"`
	Parts []RecordingPart `json:"parts"`
	// Width and Height of the video in pixels.
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
	// Audio is false: den desktops have no audio source.
	Audio bool `json:"audio"`
	// Bytes and DurationSec add up all parts.
	Bytes       int64      `json:"bytes"`
	DurationSec float64    `json:"duration_sec"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at,omitempty"`
	JobID       string     `json:"job_id,omitempty"`     // the node job while it runs (node recordings)
	CreatedBy   string     `json:"created_by,omitempty"` // relay user id, when started through a relay
}

// RecordFolders is GET and PUT /api/v1/record/folders: where the node may
// write recordings and screenshots.
type RecordFolders struct {
	// Default is $KNOLL_HOME/recordings (read only). Each den writes to
	// <default>/<den name> unless the request names another folder.
	Default string `json:"default"`
	// Allowed are more folders on the node host (absolute paths). Requests
	// may write into them and their subfolders.
	Allowed []string `json:"allowed"`
}

// FolderEntry is one folder in a FolderList.
type FolderEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// FolderList is a folder picker page: GET /api/v1/dens/{id}/record/folders
// (node folders inside the allowed folders) and GET /api/v1/local/folders
// (folders on the local hub's machine).
type FolderList struct {
	// Path is the listed folder; "" lists the roots.
	Path string `json:"path"`
	// Parent is the folder above Path, "" when Path is a root or "".
	Parent string `json:"parent,omitempty"`
	// Roots are the folders a picker may enter: the node's default and
	// allowed folders, or the user's home on a local hub.
	Roots []string `json:"roots"`
	// Default is the folder a dialog proposes: the node's folder of this
	// den, or the local Movies/Knoll (Videos/Knoll) folder.
	Default string        `json:"default"`
	Folders []FolderEntry `json:"folders"`
}

// ScreenshotSaveRequest is POST /api/v1/dens/{id}/screenshot: save a PNG
// on the node, in Dir (same rules as RecordingRequest.Dir) as Name.png.
type ScreenshotSaveRequest struct {
	Dir  string `json:"dir,omitempty"`
	Name string `json:"name,omitempty"`
}

// SavedFile is a file that a call wrote.
type SavedFile struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// LocalRecordingRequest is POST /api/v1/local/recordings on a local hub.
type LocalRecordingRequest struct {
	RecordOptions
	Node string `json:"node"` // node ref of the hub
	Den  string `json:"den"`  // den id
	// Path is an absolute file path on this machine ("~/" is the home). A
	// folder (an existing one, or a path that ends in "/") gets the default
	// name. Empty: the default folder. An existing file is never overwritten.
	Path string `json:"path,omitempty"`
}

// LocalScreenshotRequest is POST /api/v1/local/screenshot: save a PNG of a
// den display on this machine.
type LocalScreenshotRequest struct {
	Node string `json:"node"`
	Den  string `json:"den"`
	Path string `json:"path,omitempty"` // as LocalRecordingRequest.Path
}

// LocalDownloadRequest is POST /api/v1/local/downloads: copy a part of a
// node recording to this machine.
type LocalDownloadRequest struct {
	Node      string `json:"node"`
	Den       string `json:"den"`
	Recording string `json:"recording"`
	Part      int    `json:"part,omitempty"` // 1-based, 0: 1
	Path      string `json:"path,omitempty"` // as LocalRecordingRequest.Path
}

// LocalFileDownloadRequest is POST /api/v1/local/file-downloads: copy one
// den file, or an archive of paths of one folder (Format, or more than one
// path), to Path on this machine. The desktop app uses it: its webview cannot
// save a browser download.
type LocalFileDownloadRequest struct {
	Node   string   `json:"node"`
	Den    string   `json:"den"`
	Paths  []string `json:"paths"`
	Format string   `json:"format,omitempty"` // archive: tar.gz or zip
	AsRoot bool     `json:"as_root,omitempty"`
	Path   string   `json:"path"` // absolute file path on this machine; ~ is the home folder
}

// SaveDialogRequest is POST /api/v1/desktop/save-dialog (desktop app only).
type SaveDialogRequest struct {
	Title       string `json:"title,omitempty"`
	DefaultDir  string `json:"default_dir,omitempty"`
	DefaultName string `json:"default_name,omitempty"`
	// Folder asks for a folder instead of a file.
	Folder bool `json:"folder,omitempty"`
}

// SaveDialogResponse is the answer of the save dialog. Canceled: the user
// closed it.
type SaveDialogResponse struct {
	Path     string `json:"path,omitempty"`
	Canceled bool   `json:"canceled,omitempty"`
}

// RecordingIDPrefix starts every recording id.
const RecordingIDPrefix = "rec_"
