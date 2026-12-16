package model

import "time"

// Port protocols.
const (
	PortProtocolTCP = "tcp"
	PortProtocolUDP = "udp"
)

// Port is one forwarded TCP or UDP port of a den (GET /api/v1/dens/{id}/ports).
// The node keeps the list per den. Forwarding needs no container restart:
// the node reaches the port from inside the container on demand.
type Port struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"` // tcp or udp
	Name     string `json:"name,omitempty"`
	// HTTP marks a port that serves HTTP: only then the HTTP proxy path and
	// port URLs answer.
	HTTP    bool `json:"http"` // always false for UDP
	Enabled bool `json:"enabled"`
	// Connections is the number of open tunnel and HTTP proxy connections,
	// or of UDP flows.
	Connections int `json:"connections"`
	// CreatedBy is the user id that added the port through a relay, or
	// "local" for the local hub.
	CreatedBy string    `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// PortRequest is the body of PUT /api/v1/dens/{id}/ports/{port}. A nil
// field keeps the current value. A new port starts enabled, not HTTP.
type PortRequest struct {
	Name    *string `json:"name,omitempty"`
	HTTP    *bool   `json:"http,omitempty"`
	Enabled *bool   `json:"enabled,omitempty"`
}

// ListeningPort is a TCP or UDP port with a listening socket inside a den
// (GET /api/v1/dens/{id}/listening).
type ListeningPort struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"` // tcp, or udp with ?protocol=all
	// Address is the bound address: 0.0.0.0, 127.0.0.1, ::, ::1, ...
	Address string `json:"address"`
	// Process is the command name of the owner, when the node can tell.
	Process string `json:"process,omitempty"`
}

// PortURLRequest is the body of POST /api/v1/port-urls (Hub API).
type PortURLRequest struct {
	// Node is the node ref, as in /api/v1/nodes/{ref} (not escaped).
	Node string `json:"node"`
	Den  string `json:"den"`
	Port int    `json:"port"`
}

// PortURL is a link to the HTTP proxy of one den port that needs no
// other credentials: the URL carries a port token.
type PortURL struct {
	// URL is under the /p/<token>/ path of the hub or relay. Every HTTP
	// client can fetch it. Pages run in a sandbox there (no cookies, no storage).
	URL string `json:"url"`
	// BrowserURL is the link for a browser tab: on a local hub an origin of
	// its own (http://p<port>-<token>.localhost:<hub port>/), else URL.
	BrowserURL string `json:"browser_url"`
	// ExpiresAt moves forward on each use: the token expires after a day
	// without requests.
	ExpiresAt time.Time `json:"expires_at"`
}
