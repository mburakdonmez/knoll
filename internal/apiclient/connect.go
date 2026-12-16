package apiclient

import (
	"context"
	"fmt"
	"net/url"

	"github.com/mburakdonmez/knoll/internal/model"
)

func (c *Client) connectErr(ctx context.Context, err error) error {
	return c.relayFeatureErr(ctx, err, model.RelayFeatureConnect, "knoll connect needs")
}

// ConnectEntrance finds the connect entrance name of team (relay API).
func (c *Client) ConnectEntrance(ctx context.Context, team, name string) (*model.Entrance, error) {
	l, err := c.TeamEntrances(ctx, team)
	if err != nil {
		return nil, err
	}
	for _, e := range l.Entrances {
		if e.Name == name && e.Kind == model.EntranceConnect {
			return &e, nil
		}
	}
	for _, e := range l.Entrances {
		if e.Name == name {
			return nil, &Error{Status: 400, Code: model.ErrBadRequest,
				Message: fmt.Sprintf("the entrance %s of team %s is a %s, not a connect entrance", name, team, e.Kind)}
		}
	}
	return nil, &Error{Status: 404, Code: model.ErrNotFound, Message: fmt.Sprintf("no connect entrance %s in team %s", name, team)}
}

func connectPath(team, name string) string {
	return teamEntrancesPath(team) + "/" + url.PathEscape(name) + "/connect"
}

// DialConnect opens one TCP connection through the connect entrance name of
// team (relay API, relay feature connect).
func (c *Client) DialConnect(ctx context.Context, team, name string) (*PortConn, error) {
	conn, addr, err := c.dialWS(ctx, connectPath(team, name), "connect", 0)
	if err != nil {
		return nil, c.connectErr(ctx, err)
	}
	return newPortConn(conn, addr), nil
}

// DialConnectUDP opens one UDP flow through the connect entrance name of team.
func (c *Client) DialConnectUDP(ctx context.Context, team, name string) (*UDPConn, error) {
	conn, _, err := c.dialWS(ctx, connectPath(team, name), "connect", 0)
	if err != nil {
		return nil, c.connectErr(ctx, err)
	}
	return newUDPConn(conn), nil
}
