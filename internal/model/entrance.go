package model

import "time"

// Kinds of an entrance: where a forward accepts traffic for its target.
const (
	EntranceMachine   = "machine"    // a port of the machine of a local hub
	EntranceDen       = "den"        // a port in another den
	EntranceRoute     = "route"      // an HTTP route of the relay
	EntranceRelayPort = "relay_port" // a TCP or UDP port of the relay
	EntranceConnect   = "connect"    // `knoll connect <team>/<name>`
)

// Who of a relay entrance.
const (
	AccessTeam   = "team"   // members of the team after login
	AccessUsers  = "users"  // named users and groups of the team after login
	AccessLink   = "link"   // anyone with the secret link
	AccessPublic = "public" // anyone
)

// Entrance is one way into a target port of a den (GET /api/v1/entrances).
// A forward is the set of entrances that share one target (node, den,
// remote port, protocol). Each entrance is stored where it runs.
type Entrance struct {
	Ref            string            `json:"ref"` // opaque: PATCH/DELETE /api/v1/entrances/{ref}
	ID             string            `json:"id"`
	Kind           string            `json:"kind"`
	Node           string            `json:"node"` // target node ref (hub) or node id (relay)
	Den            string            `json:"den"`
	DenName        string            `json:"den_name,omitempty"`
	RemotePort     int               `json:"remote_port"`
	Protocol       string            `json:"protocol"`
	Bind           string            `json:"bind,omitempty"` // machine, den
	Port           int               `json:"port,omitempty"` // machine: local port; den: port in the listen den; relay_port: relay port
	ListenNode     string            `json:"listen_node,omitempty"`
	ListenDen      string            `json:"listen_den,omitempty"`
	ListenDenName  string            `json:"listen_den_name,omitempty"`
	TeamID         string            `json:"team_id,omitempty"`
	Name           string            `json:"name,omitempty"` // route, relay_port, connect
	URL            string            `json:"url,omitempty"`  // route URL, "tcp://host:port", "udp://host:port", or "knoll connect <team>/<name>"
	Mode           string            `json:"mode"`           // ForwardPersistent | ForwardEphemeral
	State          string            `json:"state"`          // Forward* states
	Message        string            `json:"message,omitempty"`
	IdleTimeoutSec int               `json:"idle_timeout_sec"`
	Connections    int               `json:"connections"` // TCP connections, or HTTP requests in flight
	Flows          int               `json:"flows"`       // UDP flows
	BytesIn        int64             `json:"bytes_in"`
	BytesOut       int64             `json:"bytes_out"`
	Access         *EntranceAccess   `json:"access,omitempty"`
	Route          *RouteOptions     `json:"route,omitempty"`
	Limit          *EntranceLimitHit `json:"limit,omitempty"`
	CreatedBy      string            `json:"created_by"` // ForwardBy*
	Owner          *User             `json:"owner,omitempty"`
	OwnerPID       int               `json:"owner_pid,omitempty"`
	CreatedAt      time.Time         `json:"created_at"`
}

// EntranceAccess says who may use a relay entrance.
type EntranceAccess struct {
	Who       string     `json:"who"`
	Users     []string   `json:"users,omitempty"`  // request: ids or emails; answer: ids
	Groups    []string   `json:"groups,omitempty"` // group ids
	AllowIPs  []string   `json:"allow_ips,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	// IdleExpirySec: the relay moves ExpiresAt to now + IdleExpirySec on use. 0: off.
	IdleExpirySec int    `json:"idle_expiry_sec,omitempty"`
	Link          string `json:"link,omitempty"`     // answer only: the secret URL, one time
	NewLink       bool   `json:"new_link,omitempty"` // PATCH only: make a new secret
}

// PathRewrite replaces the request path matches of Match (RE2) with Replace.
type PathRewrite struct {
	Match   string `json:"match"`
	Replace string `json:"replace"`
}

// HeaderOp adds, sets or removes one header.
type HeaderOp struct {
	Op    string `json:"op"` // add | set | remove
	Name  string `json:"name"`
	Value string `json:"value"`
}

// RouteOptions of a route entrance. Answers fill every default.
type RouteOptions struct {
	StripPrefix       *bool         `json:"strip_prefix,omitempty"` // true
	AddPrefix         string        `json:"add_prefix,omitempty"`
	Rewrites          []PathRewrite `json:"rewrites,omitempty"`
	HostHeader        string        `json:"host_header,omitempty"`        // "": the routes host
	OriginScheme      string        `json:"origin_scheme,omitempty"`      // "http" | "https"
	OriginServerName  string        `json:"origin_server_name,omitempty"` // SNI, "" = "localhost"
	NoTLSVerify       *bool         `json:"no_tls_verify,omitempty"`      // true
	RequestHeaders    []HeaderOp    `json:"request_headers,omitempty"`
	ResponseHeaders   []HeaderOp    `json:"response_headers,omitempty"`
	RedirectRewrite   *bool         `json:"redirect_rewrite,omitempty"`    // true
	CookiePathRewrite *bool         `json:"cookie_path_rewrite,omitempty"` // true
	ConnectTimeoutSec int           `json:"connect_timeout_sec,omitempty"` // 30
	IdleTimeoutSec    int           `json:"idle_timeout_sec,omitempty"`    // 3600
	WebSocket         *bool         `json:"websocket,omitempty"`           // true
	PathFallback      *bool         `json:"path_fallback,omitempty"`       // true: absolute paths of the app find the route (needs StripPrefix)
}

// EntranceLimitHit is the last time a team limit stopped traffic.
type EntranceLimitHit struct {
	Kind  string    `json:"kind"` // bandwidth | connections | requests
	At    time.Time `json:"at"`
	Count int64     `json:"count"`
}

// EntranceLimits of a team. 0 is no limit.
type EntranceLimits struct {
	BandwidthBps   int64 `json:"bandwidth_bps"`
	Connections    int   `json:"connections"`
	RequestsPerMin int   `json:"requests_per_min"`
}

// EntranceRequest is the body of POST /api/v1/entrances.
type EntranceRequest struct {
	Kind           string          `json:"kind"`
	Node           string          `json:"node"`
	Den            string          `json:"den"`
	RemotePort     int             `json:"remote_port"`
	Protocol       string          `json:"protocol,omitempty"` // "" = tcp
	Bind           string          `json:"bind,omitempty"`
	Port           int             `json:"port,omitempty"`        // 0 = automatic
	ListenNode     string          `json:"listen_node,omitempty"` // den kind
	ListenDen      string          `json:"listen_den,omitempty"`
	Name           string          `json:"name,omitempty"`
	Mode           string          `json:"mode,omitempty"`             // "" = ephemeral
	IdleTimeoutSec int             `json:"idle_timeout_sec,omitempty"` // 0 = default of the protocol
	Access         *EntranceAccess `json:"access,omitempty"`
	Route          *RouteOptions   `json:"route,omitempty"`
	CreatedBy      string          `json:"created_by,omitempty"`
	OwnerPID       int             `json:"owner_pid,omitempty"` // machine only
	Hold           bool            `json:"hold,omitempty"`      // den and relay kinds: end when the hold WebSocket closes
	HoldPID        int             `json:"hold_pid,omitempty"`  // den kind with hold: the process on this machine that makes the entrance again after a cut. Only the local hub reads it (after 0.3.2).
	Confirm        string          `json:"confirm,omitempty"`   // public and relay_port: must be the den name
	// Quick: the one-click relay link of a port (a link route, automatic name, idle expiry of a day; reused per user and port).
	Quick bool `json:"quick,omitempty"`
}

// EntrancePatch is the body of PATCH /api/v1/entrances/{ref}. A nil field
// keeps the value.
type EntrancePatch struct {
	Running        *bool           `json:"running,omitempty"`
	Port           *int            `json:"port,omitempty"`
	Bind           *string         `json:"bind,omitempty"`
	Mode           *string         `json:"mode,omitempty"`
	IdleTimeoutSec *int            `json:"idle_timeout_sec,omitempty"`
	Access         *EntranceAccess `json:"access,omitempty"`
	Route          *RouteOptions   `json:"route,omitempty"`
	Confirm        string          `json:"confirm,omitempty"` // a change to public needs it
}

// EntranceList is the answer of GET /api/v1/entrances. Errors name the
// places that did not answer; the list has the rest.
type EntranceList struct {
	Entrances []Entrance          `json:"entrances"`
	Errors    []EntranceListError `json:"errors"`
}

// EntranceListError is one place the list could not read.
type EntranceListError struct {
	Where        string `json:"where"` // node ref or relay URL + team
	Name         string `json:"name"`
	Error        string `json:"error"`
	NeedsVersion string `json:"needs_version,omitempty"`
	// Profile is set for a MissingNodes of a local hub: Where is then its Ref.
	Profile string `json:"profile,omitempty"`
}

// Modes of the operator ceiling of relay entrances (EntranceSettings.Modes).
// The Who "users" counts as the mode "team".
const (
	EntranceModeTeam    = "team"
	EntranceModeLink    = "link"
	EntranceModePublic  = "public"
	EntranceModePort    = "port"
	EntranceModeConnect = "connect"
)

// EntranceModes are the valid modes. DefaultEntranceModes are on when the
// operator stored none (team, link and connect: D2c).
var (
	EntranceModes        = []string{EntranceModeConnect, EntranceModeLink, EntranceModePort, EntranceModePublic, EntranceModeTeam}
	DefaultEntranceModes = []string{EntranceModeConnect, EntranceModeLink, EntranceModeTeam}
)

// EntranceSettings is GET and PATCH /api/v1/admin/entrances.
type EntranceSettings struct {
	Modes         []string `json:"modes"`           // the modes that apply now
	RoutesURL     string   `json:"routes_url"`      // the routes host that applies now; "" = no routes
	RoutesURLFlag string   `json:"routes_url_flag"` // the --routes-url flag
	// RoutesMode is the form of RoutesURL: wildcard (a host for each route), ports (a port for each route),
	// shared (one origin: routes run only on a relay with one team), or "".
	RoutesMode     string         `json:"routes_mode,omitempty"`
	RelayPorts     string         `json:"relay_ports"`      // the relay port range that applies now ("20000-20099"); "" = no relay ports
	RelayPortsFlag string         `json:"relay_ports_flag"` // the --relay-ports flag
	Limits         EntranceLimits `json:"limits"`           // the default limits of public and link entrances of every team
}

// EntranceSettingsRequest is the body of PATCH /api/v1/admin/entrances. A nil
// field keeps the value. RoutesURL "" clears the stored value: the flag applies.
type EntranceSettingsRequest struct {
	Modes     *[]string `json:"modes,omitempty"`
	RoutesURL *string   `json:"routes_url,omitempty"`
	// RelayPorts "" clears the stored range: the flag applies.
	RelayPorts *string         `json:"relay_ports,omitempty"`
	Limits     *EntranceLimits `json:"limits,omitempty"`
}

// RelayEntrances is RelayInfo.Entrances: the modes the operator allows, and
// whether the relay has a routes host.
type RelayEntrances struct {
	Modes      []string `json:"modes"`
	Routes     bool     `json:"routes"`                // routes can run now
	RoutesOff  string   `json:"routes_off,omitempty"`  // why routes cannot run now (no routes URL, a shared origin of several teams)
	RelayPorts string   `json:"relay_ports,omitempty"` // the relay port range; "" = no relay ports
}

// RouteLoginRequest is POST /api/v1/route-logins.
type RouteLoginRequest struct {
	Entrance string `json:"entrance"`
	Return   string `json:"return,omitempty"` // a path under the route prefix
}

// RouteLoginResponse is the answer of POST /api/v1/route-logins: open
// Redirect to sign in to the route.
type RouteLoginResponse struct {
	Redirect string `json:"redirect"`
	Name     string `json:"name"`      // the route name
	Den      string `json:"den"`       // the target den id
	Port     int    `json:"port"`      // the target port
	TeamName string `json:"team_name"` // the team of the route
}

// EntranceGrantHeader carries the id that the relay granted for a den
// entrance (POST /api/v1/dens/{id}/entrances through a link). A node takes
// such a create only with the header, and uses the id as the entrance id.
const EntranceGrantHeader = "X-Knoll-Entrance-Grant"

// EntranceCheckRequest is POST /api/v1/nodes/{id}/entrances/check of the
// relay: a node asks whether its cross-node and through-link den entrances
// may still run.
type EntranceCheckRequest struct {
	IDs []string `json:"ids"`
}

// EntranceCheckResponse is the answer of the check: one result per id.
type EntranceCheckResponse struct {
	Results []EntranceCheckResult `json:"results"`
}

// EntranceCheckResult is ok, or the code and message that stop the entrance.
type EntranceCheckResult struct {
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}
