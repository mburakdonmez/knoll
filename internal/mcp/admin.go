package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// limitsInput changes entrance limits: a field you give replaces its value.
type limitsInput struct {
	BandwidthBps   *int64 `json:"bandwidth_bps,omitempty" jsonschema:"Bytes per second of the public and link entrances of a team, both ways. 0: no limit."`
	Connections    *int   `json:"connections,omitempty" jsonschema:"TCP connections, UDP flows, HTTP requests in flight and WebSockets of a team. 0: no limit."`
	RequestsPerMin *int   `json:"requests_per_min,omitempty" jsonschema:"HTTP requests of a team per minute. 0: no limit."`
}

func (in *limitsInput) apply(l model.EntranceLimits) model.EntranceLimits {
	if in.BandwidthBps != nil {
		l.BandwidthBps = *in.BandwidthBps
	}
	if in.Connections != nil {
		l.Connections = *in.Connections
	}
	if in.RequestsPerMin != nil {
		l.RequestsPerMin = *in.RequestsPerMin
	}
	return l
}

type updateEntranceSettingsInput struct {
	Modes      []string     `json:"modes,omitempty" jsonschema:"The modes that are on (the list replaces the current one): team, link, public, port, connect. public and port let anyone on the internet reach den ports: ask the user first. Absent: keep."`
	RoutesURL  *string      `json:"routes_url,omitempty" jsonschema:"The routes URL: https://*.<domain> gives each route a host, https://<host>:<from>-<to> gives each route a port, https://<host> is one shared origin (routes run only while the relay has one team). \"\": the --routes-url flag of the relay applies. Absent: keep."`
	RelayPorts *string      `json:"relay_ports,omitempty" jsonschema:"The relay port range a-b, like 20000-20099. \"\": the --relay-ports flag of the relay applies. Absent: keep."`
	Limits     *limitsInput `json:"limits,omitempty" jsonschema:"Default limits of the public and link entrances of each team. Absent: keep."`
}

type teamLimitsInput struct {
	Team    string       `json:"team" jsonschema:"Team id or slug."`
	Limits  *limitsInput `json:"limits,omitempty" jsonschema:"Own limits of the team, over the relay defaults. A field you do not give keeps the current override (or 0)."`
	Default bool         `json:"default,omitempty" jsonschema:"Remove the own limits of the team: the relay defaults apply."`
}

// teamLimitsView is one team in get_entrance_settings.
type teamLimitsView struct {
	ID     string                `json:"id"`
	Slug   string                `json:"slug"`
	Name   string                `json:"name"`
	Limits *model.EntranceLimits `json:"entrance_limits"` // null: the relay defaults apply
}

type entranceSettingsResult struct {
	model.EntranceSettings
	Teams []teamLimitsView `json:"teams"`
}

func registerAdmin(s *sdk.Server, src ClientSource) {
	sdk.AddTool(s, &sdk.Tool{
		Name: "get_entrance_settings",
		Description: "Relay operator only. Show the entrance settings of the relay: modes (team, link, public, port, connect), " +
			"routes_url and relay_ports (with the flags of the relay), the default limits of the public and link entrances of each team, " +
			"and teams: the own limits of each team (null: the defaults apply).",
		Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: new(false)},
	}, bindTarget(src, getEntranceSettings))

	sdk.AddTool(s, &sdk.Tool{
		Name: "update_entrance_settings",
		Description: "Relay operator only. Change the entrance modes, the routes URL, the relay port range or the default limits of each team. " +
			"A field you do not give keeps its value. The modes public and port let anyone on the internet reach den ports: ask the user first. " +
			"Returns the settings.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
		InputSchema: schema[updateEntranceSettingsInput](func(p map[string]*jsonschema.Schema) {
			p["modes"].Items.Enum = enum(model.EntranceModes...)
		}),
	}, bindTarget(src, updateEntranceSettings))

	sdk.AddTool(s, &sdk.Tool{
		Name: "set_team_entrance_limits",
		Description: "Relay operator only. Set own entrance limits of a team (over the relay defaults), or remove them with default true. " +
			"The limits apply to the public and link entrances of the team, together. Returns the team with entrance_limits.",
		Annotations: &sdk.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}, bindTarget(src, setTeamEntranceLimits))
}

func adminRelay(t *apiclient.Target) (*apiclient.Client, error) {
	c, err := t.Relay()
	if err != nil {
		return nil, fmt.Errorf("entrance settings live on a relay: %w", err)
	}
	return c, nil
}

func getEntranceSettings(ctx context.Context, t *apiclient.Target, _ emptyInput) (*sdk.CallToolResult, any, error) {
	c, err := adminRelay(t)
	if err != nil {
		return nil, nil, err
	}
	s, err := c.AdminEntrances(ctx)
	if err != nil {
		return nil, nil, err
	}
	teams, err := c.AdminTeams(ctx)
	if err != nil {
		return nil, nil, err
	}
	out := entranceSettingsResult{EntranceSettings: *s, Teams: make([]teamLimitsView, 0, len(teams))}
	for _, tm := range teams {
		out.Teams = append(out.Teams, teamLimitsView{ID: tm.ID, Slug: tm.Slug, Name: tm.Name, Limits: tm.EntranceLimits})
	}
	res, err := jsonResult(out)
	return res, nil, err
}

func updateEntranceSettings(ctx context.Context, t *apiclient.Target, in updateEntranceSettingsInput) (*sdk.CallToolResult, any, error) {
	c, err := adminRelay(t)
	if err != nil {
		return nil, nil, err
	}
	req := model.EntranceSettingsRequest{RoutesURL: in.RoutesURL, RelayPorts: in.RelayPorts}
	if in.Modes != nil {
		for _, m := range in.Modes {
			if !slices.Contains(model.EntranceModes, m) {
				return nil, nil, fmt.Errorf("mode %q: want team, link, public, port or connect", m)
			}
		}
		req.Modes = &in.Modes
	}
	if in.Limits != nil {
		cur, err := c.AdminEntrances(ctx)
		if err != nil {
			return nil, nil, err
		}
		l := in.Limits.apply(cur.Limits)
		req.Limits = &l
	}
	if req == (model.EntranceSettingsRequest{}) {
		return nil, nil, errors.New("nothing to change: give modes, routes_url, relay_ports or limits")
	}
	s, err := c.SetAdminEntrances(ctx, req)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(s)
	return res, nil, err
}

func setTeamEntranceLimits(ctx context.Context, t *apiclient.Target, in teamLimitsInput) (*sdk.CallToolResult, any, error) {
	c, err := adminRelay(t)
	if err != nil {
		return nil, nil, err
	}
	if in.Default == (in.Limits != nil) {
		return nil, nil, errors.New("give limits, or default true")
	}
	var l *model.EntranceLimits
	if in.Limits != nil {
		teams, err := c.AdminTeams(ctx)
		if err != nil {
			return nil, nil, err
		}
		i := slices.IndexFunc(teams, func(tm model.AdminTeam) bool { return tm.ID == in.Team || tm.Slug == in.Team })
		if i < 0 {
			return nil, nil, fmt.Errorf("no team %s", in.Team)
		}
		var base model.EntranceLimits
		if teams[i].EntranceLimits != nil {
			base = *teams[i].EntranceLimits
		}
		next := in.Limits.apply(base)
		l = &next
	}
	tm, err := c.AdminSetTeamLimits(ctx, in.Team, l)
	if err != nil {
		return nil, nil, err
	}
	res, err := jsonResult(teamLimitsView{ID: tm.ID, Slug: tm.Slug, Name: tm.Name, Limits: tm.EntranceLimits})
	return res, nil, err
}
