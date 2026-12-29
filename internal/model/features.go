package model

import (
	"slices"
	"strconv"
	"strings"
)

// API features of a node (NodeInfo.APIFeatures). Each one names Node API
// endpoints that a client may call only when the node has the feature.
const (
	FeaturePrepare = "prepare" // POST /api/v1/prepare
	FeatureJobs    = "jobs"    // /api/v1/jobs
	FeatureImages  = "images"  // /api/v1/images
	FeatureUpgrade = "upgrade" // POST /api/v1/upgrade
	FeaturePorts   = "ports"   // /api/v1/dens/{id}/ports, /api/v1/dens/{id}/listening
	FeatureFS      = "fs"      // /api/v1/dens/{id}/fs/..., Range, if_mtime and as=root on /files
	// FeatureRecord: /api/v1/record/folders, /api/v1/dens/{id}/recordings,
	// /api/v1/dens/{id}/record/..., POST /api/v1/dens/{id}/screenshot.
	FeatureRecord  = "record"
	FeatureSecrets = "secrets" // CreateDenRequest.secrets, PUT /api/v1/dens/{id}/secrets
	FeatureTyping  = "typing"  // InputRequest.typing and the InputResult body of POST /api/v1/dens/{id}/input
	// FeatureUpgradeFiles: UpgradeRequest.version and from_hub, UpgradeResponse.hub_files, PUT /api/v1/upgrade/files/{name}.
	FeatureUpgradeFiles = "upgrade_files"
	FeatureSecretUse    = "secret_use" // POST /api/v1/dens/{id}/secrets/use
	FeatureMetrics      = "metrics"    // /api/v1/metrics/... (current, node, dens/{id}, dens/{id}/processes)
	FeatureMotion       = "motion"     // InputRequest.motion and the motion fields of InputResult
	// FeatureActivity: /api/v1/dens/{id}/activity..., /api/v1/activity/defaults, CreateDenRequest.activity.
	FeatureActivity = "activity"
	// FeatureEntrances: /api/v1/entrances, /api/v1/dens/{id}/entrances...,
	// ?idle= on the port tunnel and udp, and the entrance.* activity actions.
	FeatureEntrances = "entrances"
	// FeatureUDP: ?protocol=udp on ports, /api/v1/dens/{id}/ports/{port}/udp,
	// Den.udp_ports and /api/v1/dens/{id}/listening?protocol=all.
	FeatureUDP = "udp"
	// FeatureUpgradeCask: POST /api/v1/upgrade installs a Homebrew cask (the desktop app). Older
	// nodes answer manual_update for a cask.
	FeatureUpgradeCask = "upgrade_cask"
	// FeatureEngineGVisor: Engine.gvisor and default_isolation, NodeEngine.default_isolation, and the engine
	// actions set_isolation, add_gvisor, update_gvisor and remove_gvisor.
	FeatureEngineGVisor = "engine_gvisor"
	// FeatureRootHelper: POST /api/v1/root-helper/setup, UpdateStatus.root_setup and root_helper.
	FeatureRootHelper = "root_helper"
	// FeatureClone: GET /api/v1/dens/{id}/clone/source, POST /api/v1/dens/{id}/clone, /api/v1/clones..., Den.clone.
	FeatureClone = "clone"
	// FeatureDeleteOnStop: CreateDenRequest.delete_on_stop, Den.delete_on_stop and deleted,
	// PATCH /api/v1/dens/{id} and POST /api/v1/dens/{id}/restart.
	FeatureDeleteOnStop = "delete_on_stop"
	// FeatureDenArchive: GET /api/v1/dens/{id}/export and POST /api/v1/imports (den archives).
	FeatureDenArchive = "den_archive"
	// FeatureHumanInput: the typing and motion mode "human" of InputRequest and InputResult. An older node
	// knows only the names LegacyTypingHuman and LegacyMotionHuman.
	FeatureHumanInput = "human_input"
	// FeatureUpdateWaits: POST /api/v1/upgrade answers 409 while any job runs or waits that the restart loses
	// (jobs.BlocksRestart). An older node looks only at its runtime jobs, so the hub checks its jobs first.
	FeatureUpdateWaits = "update_waits"
	// FeatureDenForget: DELETE /api/v1/dens/{id}?forget=true, the error detail engine_other, Den.engine_other
	// and Engine.other_engines. An older node ignores forget and deletes the den.
	FeatureDenForget = "den_forget"
	// FeatureAudio: GET /api/v1/dens/{id}/audio/speaker, the sound of a desktop den.
	FeatureAudio = "audio"
	// FeatureMicrophone: GET /api/v1/dens/{id}/audio/microphone, the microphone of a user in a desktop den.
	FeatureMicrophone = "microphone"
)

// API features of a relay (RelayInfo.APIFeatures).
const (
	RelayFeatureUpgrade = "upgrade" // GET /api/v1/admin/update, POST /api/v1/admin/upgrade
	RelayFeatureSecrets = "secrets" // /api/v1/teams/{team}/secrets..., /api/v1/admin/secrets...
	// RelayFeatureManage: POST, DELETE and PATCH on the admin users, teams
	// and nodes, GET and PATCH /api/v1/admin/settings, GET /api/v1/admin/users/{id}.
	RelayFeatureManage = "manage"
	// RelayFeatureSecretsAdmin: GET /api/v1/admin/secrets/stores and POST
	// /api/v1/admin/secrets/{store,unlock,lock}.
	RelayFeatureSecretsAdmin = "secrets_admin"
	RelayFeatureTeamsAdmin   = "teams_admin" // POST /api/v1/admin/teams
	// RelayFeatureInstall: GET /install.sh, /install.ps1, /releases/..., GET /api/v1/relay/install
	// and POST /api/v1/admin/teams/{team}/pairings.
	RelayFeatureInstall = "install"
	// RelayFeatureSecretUse: the relay grants POST /api/v1/dens/{id}/secrets/use of a node.
	RelayFeatureSecretUse = "secret_use"
	// RelayFeatureMetrics: GET /api/v1/metrics/current of the relay, and the metrics routes of the proxy.
	RelayFeatureMetrics = "metrics"
	// RelayFeatureTOTP: Secret.kind and totp, SecretCreateRequest.kind, POST
	// /api/v1/teams/{team}/secrets/{name}/otp, SecretUseRequest.value and
	// SecretsStoreStatus.clock.
	RelayFeatureTOTP = "totp"
	// RelayFeatureRoutes: /api/v1/teams/{team}/entrances (kind route),
	// /api/v1/entrances, /api/v1/route-logins, /api/v1/admin/entrances, /f/
	// on the routes host, RelayInfo.entrances and the actions expose.team,
	// expose.link and expose.public.
	RelayFeatureRoutes = "routes"
	// RelayFeatureRelayPorts: entrance kind relay_port (a TCP or UDP port of
	// the relay), the action expose.port, EntranceSettings.relay_ports.
	RelayFeatureRelayPorts = "relay_ports"
	// RelayFeatureConnect: entrance kind connect, the action connect and GET
	// /api/v1/teams/{team}/entrances/{name}/connect (knoll connect).
	RelayFeatureConnect = "connect"
	// RelayFeatureEntranceLimits: EntranceSettings.limits,
	// AdminTeamRequest.entrance_limits and AdminTeam.entrance_limits.
	RelayFeatureEntranceLimits = "entrance_limits"
	// RelayFeatureEntranceDial: the relay grants POST /api/v1/dens/{id}/entrances
	// of a node, and serves /api/v1/nodes/{id}/entrances/{eid}/dial and
	// /api/v1/nodes/{id}/entrances/check to nodes.
	RelayFeatureEntranceDial = "entrance_dial"
	// RelayFeatureClone: the relay grants POST /api/v1/dens/{id}/clone of a node, and serves /api/v1/nodes/{id}/clones/... to nodes.
	RelayFeatureClone = "clone"
	// RelayFeatureUpgradeFiles: PUT /api/v1/admin/upgrade/files/{name} (release files from the hub) and
	// UpgradeRequest.from_hub on POST /api/v1/admin/upgrade. The name is older than this meaning:
	// relays 0.2.25 to 0.2.27 report it, and they also took a GitHub token from the operator.
	RelayFeatureUpgradeFiles = "update_token"
	// RelayFeatureIdentity: POST /api/v1/relay/identity (a node moves a link to a new URL of the relay).
	RelayFeatureIdentity = "relay_identity"
	// RelayFeatureAudio: view on a den is enough for GET /api/v1/dens/{id}/audio/speaker of a node. An older relay
	// wants manage on the node.
	RelayFeatureAudio = "audio"
	// RelayFeatureMicrophone: use on a den is enough for GET /api/v1/dens/{id}/audio/microphone of a node. An older
	// relay wants manage on the node.
	RelayFeatureMicrophone = "microphone"
)

// NodeFeatureSince is the first Knoll version that has each node feature.
// A node that does not report api_features gets the features of its version.
var NodeFeatureSince = map[string]string{
	FeaturePrepare:      "0.2.2",
	FeatureJobs:         "0.2.2",
	FeatureImages:       "0.2.2",
	FeatureUpgrade:      "0.2.3",
	FeaturePorts:        "0.2.3",
	FeatureFS:           "0.2.3",
	FeatureRecord:       "0.2.4",
	FeatureSecrets:      "0.2.4",
	FeatureTyping:       "0.2.4",
	FeatureUpgradeFiles: "0.2.5",
	FeatureSecretUse:    "0.2.12",
	FeatureMetrics:      "0.2.15",
	FeatureMotion:       "0.2.15",
	FeatureActivity:     "0.2.15",
	FeatureUDP:          "0.2.21",
	FeatureEntrances:    "0.2.21",
	FeatureUpgradeCask:  "0.2.24",
	FeatureEngineGVisor: "0.2.24",
	FeatureRootHelper:   "0.2.25",
	FeatureClone:        "0.2.29",
	FeatureDeleteOnStop: "0.2.29",
	FeatureDenArchive:   "0.3.0",
	FeatureHumanInput:   "0.3.2",
	FeatureUpdateWaits:  "0.3.2",
	FeatureDenForget:    "0.3.2",
	FeatureAudio:        "0.3.4",
	FeatureMicrophone:   "0.3.4",
}

// RelayFeatureSince is NodeFeatureSince for relays.
var RelayFeatureSince = map[string]string{
	RelayFeatureUpgrade:        "0.2.3",
	RelayFeatureSecrets:        "0.2.4",
	RelayFeatureManage:         "0.2.4",
	RelayFeatureSecretsAdmin:   "0.2.5",
	RelayFeatureTeamsAdmin:     "0.2.5",
	RelayFeatureInstall:        "0.2.5",
	RelayFeatureSecretUse:      "0.2.12",
	RelayFeatureMetrics:        "0.2.15",
	RelayFeatureTOTP:           "0.2.15",
	RelayFeatureRoutes:         "0.2.21",
	RelayFeatureRelayPorts:     "0.2.21",
	RelayFeatureConnect:        "0.2.21",
	RelayFeatureEntranceLimits: "0.2.21",
	RelayFeatureEntranceDial:   "0.2.21",
	RelayFeatureUpgradeFiles:   "0.2.25",
	RelayFeatureClone:          "0.2.29",
	RelayFeatureIdentity:       "0.3.2",
	RelayFeatureAudio:          "0.3.4",
	RelayFeatureMicrophone:     "0.3.4",
}

// lastUnreported is the newest version that did not report api_features.
// A version that cannot be read (a development build) without the list
// gets the features of this version.
const lastUnreported = "0.2.2"

// NodeFeatures are the node features of this build, sorted.
func NodeFeatures() []string { return sortedKeys(NodeFeatureSince) }

// RelayFeatures are the relay features of this build, sorted.
func RelayFeatures() []string { return sortedKeys(RelayFeatureSince) }

// API features of a local hub (Me.APIFeatures of GET /api/v1/me).
const (
	HubFeatureEntrances = "entrances" // /api/v1/entrances
	HubFeatureForwards  = "forwards"  // /api/v1/local/forwards
	HubFeatureMetrics   = "metrics"   // GET /api/v1/metrics/current
	HubFeatureUDP       = "udp"       // ForwardRequest.protocol and EntranceRequest.protocol udp
	// HubFeatureUpgradeAll: /api/v1/updates/all... (upgrade every node, relay host and this machine).
	HubFeatureUpgradeAll = "upgrade_all"
	HubFeatureLinkURL    = "link_url"   // PATCH /api/v1/links/{id}
	HubFeatureLostLinks  = "lost_links" // /api/v1/lost-links...
)

// HubFeatureSince is NodeFeatureSince for local hubs.
var HubFeatureSince = map[string]string{
	HubFeatureEntrances:  "0.2.21",
	HubFeatureForwards:   "0.2.7",
	HubFeatureMetrics:    "0.2.15",
	HubFeatureUDP:        "0.2.21",
	HubFeatureUpgradeAll: "0.2.31",
	HubFeatureLinkURL:    "0.3.2",
	HubFeatureLostLinks:  "0.3.2",
}

// HubFeatures are the local hub features of this build, sorted.
func HubFeatures() []string { return sortedKeys(HubFeatureSince) }

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// InferFeatures returns reported when it is not nil. Else it returns the
// features of since that version has: a node or relay older than the
// api_features field.
func InferFeatures(version string, reported []string, since map[string]string) []string {
	if reported != nil {
		return reported
	}
	v, ok := versionCore(version)
	if !ok {
		v, _ = versionCore(lastUnreported)
	}
	out := []string{}
	for f, s := range since {
		if min, ok := versionCore(s); ok && compareCore(v, min) >= 0 {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// HasFeature reports whether a node of version with reported features has f.
func HasFeature(version string, reported []string, f string) bool {
	return slices.Contains(InferFeatures(version, reported, NodeFeatureSince), f)
}

// featurePaths maps the first segment of a Node API path to its feature;
// denFeaturePaths maps the segment after dens/{id}/.
var (
	featurePaths = map[string]string{
		"prepare": FeaturePrepare, "jobs": FeatureJobs, "images": FeatureImages, "upgrade": FeatureUpgrade, "record": FeatureRecord,
		"metrics": FeatureMetrics, "activity": FeatureActivity, "entrances": FeatureEntrances, "clones": FeatureClone,
		"imports": FeatureDenArchive,
	}
	denFeaturePaths = map[string]string{"ports": FeaturePorts, "listening": FeaturePorts, "fs": FeatureFS,
		"recordings": FeatureRecord, "record": FeatureRecord, "secrets": FeatureSecrets, "activity": FeatureActivity,
		"entrances": FeatureEntrances, "clone": FeatureClone, "restart": FeatureDeleteOnStop, "export": FeatureDenArchive, "audio": FeatureAudio}
	upgradeFeaturePaths = map[string]string{"files": FeatureUpgradeFiles}
)

// FeatureForPath is the node feature that a Node API path ("/api/v1/jobs")
// needs, or "" when every node has it.
func FeatureForPath(nodeAPIPath string) string {
	p, _, _ := strings.Cut(nodeAPIPath, "?")
	parts := strings.Split(strings.TrimPrefix(strings.Trim(p, "/"), "api/v1/"), "/")
	if parts[0] == "upgrade" && len(parts) >= 2 {
		if f, ok := upgradeFeaturePaths[parts[1]]; ok {
			return f
		}
	}
	if parts[0] == "dens" && len(parts) >= 3 {
		if parts[2] == "secrets" && len(parts) >= 4 && parts[3] == "use" {
			return FeatureSecretUse
		}
		if parts[2] == "ports" && len(parts) == 5 && parts[4] == "udp" {
			return FeatureUDP
		}
		if parts[2] == "audio" && len(parts) == 4 && parts[3] == "microphone" {
			return FeatureMicrophone
		}
		return denFeaturePaths[parts[2]]
	}
	return featurePaths[parts[0]]
}

// versionCore reads the x.y.z core of "v1.2.3", "1.2.3-rc.1" or
// "v0.2.2-3-gabc"; ok is false for "dev".
func versionCore(s string) ([3]int, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	var out [3]int
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// VersionNewer reports whether version a is newer than b ("v0.2.31" and "0.2.31" are the same).
// A version that cannot be read is never newer, and every readable version is newer than one that cannot.
func VersionNewer(a, b string) bool {
	va, ok := versionCore(a)
	if !ok {
		return false
	}
	vb, ok := versionCore(b)
	return !ok || compareCore(va, vb) > 0
}

func compareCore(a, b [3]int) int {
	for i := range a {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return 0
}
