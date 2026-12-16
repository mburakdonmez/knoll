package apiclient

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// ActivityQuery filters GET /api/v1/dens/{id}/activity. Zero fields are
// not sent.
type ActivityQuery struct {
	Before   int64     // older entries than this seq
	After    int64     // newer entries than this seq; sent with Wait also when 0
	Limit    int       // node default 100, max 1000
	Since    time.Time // entries at or after
	Until    time.Time // entries at or before
	Groups   []string  // model.ActivityGroup* values
	Actor    string    // substring of the actor label, email or id
	Query    string    // substring of action, target, text or details
	Session  string    // one terminal or display session
	Detailed bool      // include detailed entries (needs manage)
	Wait     int       // with After: long poll up to this many seconds (max 30)
}

func (q ActivityQuery) values() url.Values {
	v := url.Values{}
	setInt := func(k string, n int64) {
		if n > 0 {
			v.Set(k, strconv.FormatInt(n, 10))
		}
	}
	setInt("before", q.Before)
	if q.After > 0 || q.Wait > 0 {
		v.Set("after", strconv.FormatInt(q.After, 10))
	}
	setInt("limit", int64(q.Limit))
	setInt("wait", int64(q.Wait))
	setActivityRange(v, q.Since, q.Until, q.Groups, q.Detailed)
	for k, s := range map[string]string{"actor": q.Actor, "q": q.Query, "session": q.Session} {
		if s != "" {
			v.Set(k, s)
		}
	}
	return v
}

func setActivityRange(v url.Values, since, until time.Time, groups []string, detailed bool) {
	if !since.IsZero() {
		v.Set("since", since.UTC().Format(time.RFC3339))
	}
	if !until.IsZero() {
		v.Set("until", until.UTC().Format(time.RFC3339))
	}
	if len(groups) > 0 {
		v.Set("group", strings.Join(groups, ","))
	}
	if detailed {
		v.Set("detailed", "1")
	}
}

func activityPath(node, id string) string { return denPath(node, id) + "/activity" }

// Activity returns a page of the activity log of a den, newest first.
func (c *Client) Activity(ctx context.Context, node, id string, q ActivityQuery) (*model.ActivityPage, error) {
	var out model.ActivityPage
	if err := c.doJSON(ctx, http.MethodGet, activityPath(node, id), q.values(), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ActivityStatus returns the settings, size and state of the activity log of a den.
func (c *Client) ActivityStatus(ctx context.Context, node, id string) (*model.ActivityStatus, error) {
	return one[model.ActivityStatus](ctx, c, http.MethodGet, activityPath(node, id)+"/status", nil)
}

// SetActivitySettings changes the activity log settings of a den. It
// needs manage on the den.
func (c *Client) SetActivitySettings(ctx context.Context, node, id string, req model.ActivitySettingsRequest) (*model.ActivityStatus, error) {
	return one[model.ActivityStatus](ctx, c, http.MethodPut, activityPath(node, id)+"/settings", req)
}

// ActivityExportOptions select the entries of an export.
type ActivityExportOptions struct {
	Format   string // jsonl (default) or csv
	Detailed bool   // include detailed entries (needs manage)
	Since    time.Time
	Until    time.Time
	Groups   []string
}

// ActivityExport writes the activity log of a den to w, oldest first, and
// returns the file name that the node suggests.
func (c *Client) ActivityExport(ctx context.Context, node, id string, o ActivityExportOptions, w io.Writer) (string, error) {
	q := url.Values{}
	if o.Format != "" {
		q.Set("format", o.Format)
	}
	setActivityRange(q, o.Since, o.Until, o.Groups, o.Detailed)
	resp, err := c.send(ctx, request{method: http.MethodGet, path: activityPath(node, id) + "/export", query: q})
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(w, resp.Body); err != nil {
		return "", fmt.Errorf("read activity export: %w", err)
	}
	return attachmentName(resp.Header.Get("Content-Disposition")), nil
}

// attachmentName returns the filename of a Content-Disposition header, or "".
func attachmentName(cd string) string {
	_, p, err := mime.ParseMediaType(cd)
	if err != nil {
		return ""
	}
	return p["filename"]
}

// VerifyActivity checks the hash chains of the activity log of a den.
func (c *Client) VerifyActivity(ctx context.Context, node, id string) (*model.ActivityVerify, error) {
	return one[model.ActivityVerify](ctx, c, http.MethodGet, activityPath(node, id)+"/verify", nil)
}

// ReportActivity writes an action outside the node (a file saved on this
// machine) into the activity log of a den. It needs use.
func (c *Client) ReportActivity(ctx context.Context, node, id string, rep model.ActivityReport) error {
	return c.doJSON(ctx, http.MethodPost, activityPath(node, id)+"/events", nil, rep, nil)
}

// DeleteActivity deletes the activity log of a den, except the entries
// of the log itself. confirm must be the den name. It needs manage.
func (c *Client) DeleteActivity(ctx context.Context, node, id, confirm string) (*model.ActivityStatus, error) {
	return one[model.ActivityStatus](ctx, c, http.MethodPost, activityPath(node, id)+"/delete", model.ActivityDeleteRequest{Confirm: confirm})
}

// ActivityDefaults returns the activity settings that new dens of a node get.
func (c *Client) ActivityDefaults(ctx context.Context, node string) (*model.ActivitySettings, error) {
	return one[model.ActivitySettings](ctx, c, http.MethodGet, nodePath(node)+"/activity/defaults", nil)
}

// SetActivityDefaults changes the activity defaults of a node. It needs
// manage on the node.
func (c *Client) SetActivityDefaults(ctx context.Context, node string, req model.ActivitySettingsRequest) (*model.ActivitySettings, error) {
	return one[model.ActivitySettings](ctx, c, http.MethodPut, nodePath(node)+"/activity/defaults", req)
}

// ParseSince reads the start of a time range: a duration back from now
// (30m, 2h, 7d) or an RFC 3339 time. "" is the zero time.
func ParseSince(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 {
			return now.AddDate(0, 0, -n), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("since %q: give a duration (30m, 2h, 7d) or an RFC 3339 time", s)
}
