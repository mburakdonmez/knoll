package authz

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Route is the permission check for one Node API call.
type Route struct {
	Kind       string // node | den
	DenID      string
	Action     string
	FilterList bool // GET /api/v1/dens: filter the list per den
	// FilterMetrics: GET /api/v1/metrics/current, keep the dens the caller may view.
	FilterMetrics bool
	ViewOnlyVNC   bool // vnc: view alone is enough, the relay then drops RFB input
	PortHTTP      bool // the HTTP proxy of a den port: cookies and app headers pass
	LinkOwner     bool // links writes: only the owner of the node's registration
	SecretUse     bool // secrets/use: the relay also checks use on the secret and grants it
	// FilterEntrances: GET /api/v1/entrances, keep the entrances whose listen
	// den the caller may view.
	FilterEntrances bool
	// EntranceGrant: POST /dens/{id}/entrances, the relay also checks forward
	// on the target den and grants the entrance id.
	EntranceGrant bool
	// CloneGrant: POST /dens/{id}/clone, the relay also checks create on
	// the target node, reserves a den slot and, for another node, grants
	// the clone id.
	CloneGrant bool
	// Import: POST /api/v1/imports creates a den from the archive in the body; the relay
	// counts it against the den limit of the team and records its creator, as a create.
	Import bool
}

var manageNode = Route{Kind: KindNode, Action: model.ActionManage}

// RouteFor maps a Node API call (path relative to the node root, with or
// without its query) to the action it needs. Unknown calls need manage on the node.
func RouteFor(method, nodeAPIPath string) Route {
	p, rawQuery, _ := strings.Cut(nodeAPIPath, "?")
	p = strings.Trim(p, "/")
	rest, ok := strings.CutPrefix(p, "api/v1/")
	if !ok {
		return manageNode
	}
	parts := strings.Split(rest, "/")
	node := func(action string) Route { return Route{Kind: KindNode, Action: action} }
	switch parts[0] {
	case "node":
		if len(parts) == 1 && method == http.MethodGet {
			return node(model.ActionView)
		}
	case "metrics":
		if method != http.MethodGet {
			break
		}
		switch {
		case len(parts) == 2 && parts[1] == "current":
			return Route{Kind: KindNode, Action: model.ActionView, FilterMetrics: true}
		case len(parts) == 2 && parts[1] == "node":
			return node(model.ActionView)
		case len(parts) == 3 && parts[1] == "dens" && parts[2] != "":
			return Route{Kind: KindDen, DenID: parts[2], Action: model.ActionView}
		case len(parts) == 4 && parts[1] == "dens" && parts[2] != "" && parts[3] == "processes":
			return Route{Kind: KindDen, DenID: parts[2], Action: model.ActionUse}
		}
	case "engines", "images":
		switch {
		case len(parts) == 1 && method == http.MethodGet:
			return node(model.ActionView)
		case len(parts) == 2 && parts[1] != "" && method == http.MethodPost:
			return node(model.ActionManage)
		}
	case "jobs":
		if len(parts) == 1 && method == http.MethodGet {
			return node(model.ActionView)
		}
	case "links":
		// The node cuts the answer to the caller; writes need the registration owner.
		switch {
		case len(parts) == 1 && method == http.MethodGet:
			return node(model.ActionView)
		case len(parts) == 1 && method == http.MethodPost, len(parts) == 2 && parts[1] != "" && method == http.MethodDelete:
			return Route{Kind: KindNode, Action: model.ActionView, LinkOwner: true}
		}
	case "record":
		if len(parts) == 2 && parts[1] == "folders" {
			switch method {
			case http.MethodGet:
				return node(model.ActionView)
			case http.MethodPut:
				return node(model.ActionManage)
			}
		}
	case "upgrade":
		switch {
		case len(parts) == 1 && method == http.MethodPost, len(parts) == 3 && parts[1] == "files" && parts[2] != "" && method == http.MethodPut:
			return node(model.ActionUpgrade)
		}
	case "root-helper":
		if len(parts) == 2 && parts[1] == "setup" && method == http.MethodPost {
			return node(model.ActionUpgrade) // the person at that machine still answers its own password prompt
		}
	case "imports":
		if len(parts) == 1 && method == http.MethodPost {
			return Route{Kind: KindNode, Action: model.ActionCreate, Import: true}
		}
	case "clones":
		// The plan of a clone: create on the target node. Other clone calls
		// stay manage; the node also wants the relay's clone grant for them.
		if len(parts) == 2 && parts[1] == "check" && method == http.MethodPost {
			return node(model.ActionCreate)
		}
	case "entrances":
		if len(parts) == 1 && method == http.MethodGet {
			return Route{Kind: KindNode, Action: model.ActionView, FilterEntrances: true}
		}
	case "activity":
		if len(parts) == 2 && parts[1] == "defaults" {
			switch method {
			case http.MethodGet:
				return node(model.ActionView)
			case http.MethodPut:
				return node(model.ActionManage)
			}
		}
	case "dens":
		if len(parts) == 1 {
			switch method {
			case http.MethodGet:
				return Route{Kind: KindNode, Action: model.ActionView, FilterList: true}
			case http.MethodPost:
				return node(model.ActionCreate)
			}
			return manageNode
		}
		if parts[1] == "" {
			return manageNode
		}
		if r, ok := activityRoute(method, parts[2:], rawQuery); ok {
			r.Kind, r.DenID = KindDen, parts[1]
			return r
		}
		if r, ok := denRoute(method, parts[2:]); ok {
			if r.Action == model.ActionUse && fileRoute(parts[2:]) && wantsRoot(rawQuery) {
				r.Action = model.ActionManage
			}
			r.Kind, r.DenID = KindDen, parts[1]
			return r
		}
	}
	return manageNode
}

func denRoute(method string, sub []string) (Route, bool) {
	if len(sub) == 1 && sub[0] == "secrets" && method == http.MethodPut {
		// The relay also checks use on each attached secret.
		return Route{Action: model.ActionManage}, true
	}
	if len(sub) == 2 && sub[0] == "secrets" && sub[1] == "use" && method == http.MethodPost {
		return Route{Action: model.ActionUse, SecretUse: true}, true
	}
	if len(sub) == 0 {
		switch method {
		case http.MethodGet:
			return Route{Action: model.ActionView}, true
		case http.MethodDelete:
			return Route{Action: model.ActionDelete}, true
		case http.MethodPatch:
			// The relay also checks delete when delete_on_stop turns on.
			return Route{Action: model.ActionManage}, true
		}
		return Route{}, false
	}
	if len(sub) == 2 && sub[0] == "fs" {
		switch method + " " + sub[1] {
		case "GET list", "GET stat", "GET du", "GET archive", "PUT archive",
			"POST mkdir", "POST move", "POST copy", "POST delete", "POST chmod":
			return Route{Action: model.ActionUse}, true
		}
		return Route{}, false
	}
	if sub[0] == "ports" && len(sub) >= 2 {
		return portRoute(method, sub[1:])
	}
	if sub[0] == "entrances" {
		return entranceRoute(method, sub[1:])
	}
	if r, ok := recordRoute(method, sub); ok {
		return r, true
	}
	if len(sub) == 2 && sub[0] == "clone" && sub[1] == "source" && method == http.MethodGet {
		return Route{Action: model.ActionView}, true
	}
	if len(sub) == 2 && sub[0] == "audio" && sub[1] == "speaker" && method == http.MethodGet {
		// Listening is as watching the live screen. The node reads only acks from the listener.
		return Route{Action: model.ActionView}, true
	}
	if len(sub) == 2 && sub[0] == "audio" && sub[1] == "microphone" && method == http.MethodGet {
		// The microphone is input, as the keyboard and the mouse.
		return Route{Action: model.ActionUse}, true
	}
	if len(sub) != 1 {
		return Route{}, false
	}
	switch method + " " + sub[0] {
	case "GET screenshot", "GET logs", "GET listening", "GET ports":
		return Route{Action: model.ActionView}, true
	case "GET vnc":
		return Route{Action: model.ActionUse, ViewOnlyVNC: true}, true
	case "POST start", "POST stop", "POST restart", "POST exec", "POST input", "GET files", "PUT files", "GET terminal":
		return Route{Action: model.ActionUse}, true
	case "POST clone":
		return Route{Action: model.ActionUse, CloneGrant: true}, true
	case "GET export":
		// The archive holds every file of the den, root's too: as fs calls with as=root.
		return Route{Action: model.ActionManage}, true
	}
	return Route{}, false
}

func fileRoute(sub []string) bool {
	return len(sub) > 0 && (sub[0] == "fs" || sub[0] == "files")
}

// wantsRoot is true when the query has an "as" parameter (as=root runs file
// calls as root) or cannot be parsed, so the node never sees an unchecked one.
func wantsRoot(rawQuery string) bool {
	if rawQuery == "" {
		return false
	}
	q, err := url.ParseQuery(rawQuery)
	return err != nil || q.Has("as")
}

// activityRoute maps the calls under /dens/{id}/activity. Reads with any
// "detailed" parameter (or an unparsable query) need manage.
func activityRoute(method string, sub []string, rawQuery string) (Route, bool) {
	if len(sub) == 0 || sub[0] != "activity" || len(sub) > 2 {
		return Route{}, false
	}
	view, manage := Route{Action: model.ActionView}, Route{Action: model.ActionManage}
	detailed := func() bool {
		if rawQuery == "" {
			return false
		}
		q, err := url.ParseQuery(rawQuery)
		return err != nil || q.Has("detailed")
	}
	op := ""
	if len(sub) == 2 {
		op = sub[1]
	}
	switch method + " " + op {
	case "GET ", "GET export":
		if detailed() {
			return manage, true
		}
		return view, true
	case "GET status", "GET verify":
		return view, true
	case "PUT settings", "POST delete":
		return manage, true
	case "POST events":
		return Route{Action: model.ActionUse}, true
	}
	return Route{}, false
}

// portRoute maps the calls under /dens/{id}/ports/{port}.
func portRoute(method string, sub []string) (Route, bool) {
	if sub[0] == "" {
		return Route{}, false
	}
	switch {
	case len(sub) == 1 && (method == http.MethodPut || method == http.MethodDelete):
		return Route{Action: model.ActionForward}, true
	case len(sub) == 2 && (sub[1] == "tunnel" || sub[1] == "udp") && method == http.MethodGet:
		return Route{Action: model.ActionForward}, true
	case len(sub) >= 2 && sub[1] == "http":
		return Route{Action: model.ActionUse, PortHTTP: true}, true
	}
	return Route{}, false
}

// entranceRoute maps the calls under /dens/{id}/entrances (the listen den).
func entranceRoute(method string, sub []string) (Route, bool) {
	switch {
	case len(sub) == 0 && method == http.MethodGet:
		return Route{Action: model.ActionView}, true
	case len(sub) == 0 && method == http.MethodPost:
		return Route{Action: model.ActionForward, EntranceGrant: true}, true
	case len(sub) == 1 && sub[0] != "" && (method == http.MethodPatch || method == http.MethodDelete):
		return Route{Action: model.ActionForward}, true
	case len(sub) == 2 && sub[0] != "" && sub[1] == "hold" && method == http.MethodGet:
		return Route{Action: model.ActionForward}, true
	}
	return Route{}, false
}

// recordRoute maps screenshot saves and the calls under /dens/{id}/recordings and /record: all need use.
func recordRoute(method string, sub []string) (Route, bool) {
	use := Route{Action: model.ActionUse}
	switch {
	case len(sub) == 1 && method == http.MethodPost && sub[0] == "screenshot":
		return use, true
	case sub[0] == "recordings" && len(sub) == 1:
		return use, method == http.MethodGet || method == http.MethodPost
	case sub[0] == "recordings" && len(sub) == 2 && sub[1] != "":
		return use, method == http.MethodGet || method == http.MethodDelete
	case sub[0] == "recordings" && len(sub) == 3 && sub[1] != "":
		return use, method+" "+sub[2] == "POST stop" || method+" "+sub[2] == "GET file"
	case sub[0] == "record" && len(sub) == 4 && sub[1] == "stream" && sub[2] != "":
		return use, method == http.MethodPost && sub[3] == "stop"
	case sub[0] == "record" && len(sub) == 2:
		switch method + " " + sub[1] {
		case "GET stream", "GET folders", "POST folders":
			return use, true
		}
	}
	return Route{}, false
}
