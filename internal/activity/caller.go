// Package activity keeps the activity log of each den of a node in
// SQLite ($KNOLL_HOME/activity.db): an append-only list of events with a
// SHA-256 hash chain, retention, size caps and a disk guard.
package activity

import (
	"context"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Caller is who sent a call and through which path.
type Caller struct {
	Actor     model.ActivityActor
	Via       string // local, relay, node
	Relay     string
	IP        string
	RequestID string
}

type callerKey struct{}

// WithCaller attaches the caller of a request to ctx.
func WithCaller(ctx context.Context, c Caller) context.Context {
	c.Actor.Label = Label(c.Actor)
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom returns the caller of ctx; without one it is the node itself.
func CallerFrom(ctx context.Context) Caller {
	if c, ok := ctx.Value(callerKey{}).(Caller); ok {
		return c
	}
	return NodeCaller()
}

// NodeCaller is the node acting on its own: reconcile, retention, the disk guard.
func NodeCaller() Caller {
	return Caller{Actor: model.ActivityActor{Kind: model.ActorNode, Label: "node"}, Via: "node"}
}

// Label is the short actor text of lists.
func Label(a model.ActivityActor) string {
	who := a.Email
	if who == "" {
		who = a.ID
	}
	var client string
	switch {
	case a.Agent != "":
		client = "agent:" + a.Agent
	case a.Client == "cli":
		client = "CLI"
	case a.Client == "mcp":
		client = "MCP"
	case a.Client == "api":
		client = "API"
	case a.Client == "hub":
		client = "hub" // the hub on its own, for example a forward error that its poll finds
	}
	switch a.Kind {
	case model.ActorNode:
		return "node"
	case model.ActorRelay:
		if who != "" {
			return "relay for " + who
		}
		return "relay"
	case model.ActorLocal:
		if client == "" {
			return "Local user"
		}
		return client + " (local)"
	}
	if who == "" {
		who = "unknown user"
	}
	if a.Token != "" {
		who = "token " + a.Token + " (" + who + ")"
	}
	if client == "" {
		return who
	}
	return client + " via " + who
}

// CleanClient keeps a client or agent name of a header: lowercase
// [a-z0-9._:-], 1 to 40 characters; anything else is "".
func CleanClient(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || len(s) > 40 {
		return ""
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == ':' || c == '-') {
			return ""
		}
	}
	return s
}

// ClientFromAgent guesses the client from a User-Agent when the call has no
// X-Knoll-Client header.
func ClientFromAgent(ua string) string {
	switch {
	case strings.HasPrefix(ua, "knoll/"):
		return "cli"
	case strings.Contains(ua, "Mozilla"):
		return "ui"
	case ua == "":
		return ""
	}
	return "api"
}
