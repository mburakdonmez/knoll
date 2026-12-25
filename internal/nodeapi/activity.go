package nodeapi

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

// withCaller puts the activity caller of each request into its context. A
// link-scoped request trusts the X-Knoll-* headers that the relay sets; a
// local one is the person at this machine.
func withCaller(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		next.ServeHTTP(w, req.WithContext(activity.WithCaller(req.Context(), callerOf(req))))
	})
}

func callerOf(req *http.Request) activity.Caller {
	h := req.Header
	client := activity.CleanClient(h.Get(model.HeaderClient))
	if client == "" {
		client = activity.ClientFromAgent(req.UserAgent())
	}
	agent := activity.CleanClient(h.Get(model.HeaderAgent))
	if _, linked := runner.LinkFromContext(req.Context()); !linked {
		ip, _, _ := net.SplitHostPort(req.RemoteAddr)
		return activity.Caller{Actor: model.ActivityActor{Kind: model.ActorLocal, Client: client, Agent: agent}, Via: "local", IP: ip}
	}
	return activity.Caller{
		Actor: model.ActivityActor{
			Kind: model.ActorUser, ID: h.Get("X-Knoll-User"), Email: h.Get(model.HeaderUserEmail),
			Token: h.Get(model.HeaderTokenName), Client: client, Agent: agent,
		},
		Via: "relay", Relay: h.Get(model.HeaderRelayHost), IP: h.Get(model.HeaderClientIP), RequestID: h.Get(model.HeaderRequestID),
	}
}

// event starts an entry of den id for the caller of req.
func event(req *http.Request, id, group, action string) model.ActivityEvent {
	return activity.CallerFrom(req.Context()).Event(id, group, action)
}

// done writes e with the result of err, unless no den was acted on.
func (a *api) done(e model.ActivityEvent, err error) {
	if runner.SkipEvent(err) {
		return
	}
	a.r.LogEvent(e, err)
}

func (a *api) activityRoutes(mux *http.ServeMux) {
	mux.Handle("/api/v1/activity/defaults", methods{http.MethodGet: a.activityDefaults, http.MethodPut: a.setActivityDefaults})
	mux.Handle("/api/v1/dens/{id}/activity", methods{http.MethodGet: a.activityList})
	mux.Handle("/api/v1/dens/{id}/activity/status", methods{http.MethodGet: a.activityStatus})
	mux.Handle("/api/v1/dens/{id}/activity/settings", methods{http.MethodPut: a.activitySettings})
	mux.Handle("/api/v1/dens/{id}/activity/export", methods{http.MethodGet: a.activityExport})
	mux.Handle("/api/v1/dens/{id}/activity/verify", methods{http.MethodGet: a.activityVerify})
	mux.Handle("/api/v1/dens/{id}/activity/delete", methods{http.MethodPost: a.activityDelete})
	mux.Handle("/api/v1/dens/{id}/activity/events", methods{http.MethodPost: a.activityReport})
}

// actFail maps activity errors to API errors.
func (a *api) actFail(w http.ResponseWriter, req *http.Request, err error) {
	var bad *activity.BadRequest
	switch {
	case errors.As(err, &bad):
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, bad.Msg)
	case errors.Is(err, activity.ErrUnknown):
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no activity log for den "+req.PathValue("id"))
	default:
		a.fail(w, req, err)
	}
}

func (a *api) activityDefaults(w http.ResponseWriter, req *http.Request) {
	writeJSON(w, http.StatusOK, a.r.Activity().Defaults())
}

func (a *api) setActivityDefaults(w http.ResponseWriter, req *http.Request) {
	var body model.ActivitySettingsRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	d, err := a.r.Activity().SetDefaults(body)
	if err != nil {
		a.actFail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// activityQuery reads the filters of GET activity and export.
func activityQuery(req *http.Request) (activity.Query, error) {
	v := req.URL.Query()
	q := activity.Query{Actor: v.Get("actor"), Text: v.Get("q"), Session: v.Get("session"), Detailed: v.Has("detailed") && v.Get("detailed") != "0"}
	num := func(name string) (int64, error) {
		s := v.Get(name)
		if s == "" {
			return 0, nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return 0, &activity.BadRequest{Msg: name + " must be a positive number"}
		}
		return n, nil
	}
	ts := func(name string) (time.Time, error) {
		s := v.Get(name)
		if s == "" {
			return time.Time{}, nil
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return t, &activity.BadRequest{Msg: name + " must be an RFC 3339 time"}
		}
		return t, nil
	}
	var err error
	var limit int64
	errs := []error{}
	q.Before, err = num("before")
	errs = append(errs, err)
	q.After, err = num("after")
	errs = append(errs, err)
	limit, err = num("limit")
	errs = append(errs, err)
	q.Limit = int(min(limit, 1000))
	q.Since, err = ts("since")
	errs = append(errs, err)
	q.Until, err = ts("until")
	errs = append(errs, err)
	for _, e := range errs {
		if e != nil {
			return q, e
		}
	}
	if g := v.Get("group"); g != "" {
		for _, s := range strings.Split(g, ",") {
			if s = strings.TrimSpace(s); s != "" {
				q.Groups = append(q.Groups, s)
			}
		}
	}
	return q, nil
}

func (a *api) activityList(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	if _, err := a.r.ActivityScope(req.Context(), id); err != nil {
		a.fail(w, req, err)
		return
	}
	q, err := activityQuery(req)
	if err != nil {
		a.actFail(w, req, err)
		return
	}
	q.Floor = a.r.ActivityAfter(req.Context(), id)
	if s := req.URL.Query().Get("wait"); s != "" && q.After > 0 {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 30 {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "wait must be a number from 0 to 30")
			return
		}
		a.r.Activity().Wait(req.Context(), id, q.After, time.Duration(n)*time.Second)
	}
	page, err := a.r.Activity().Query(req.Context(), id, q)
	if err != nil {
		a.actFail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (a *api) activityStatus(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	if _, err := a.r.ActivityScope(req.Context(), id); err != nil {
		a.fail(w, req, err)
		return
	}
	st, err := a.r.Activity().Status(id)
	if err != nil {
		a.actFail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// refuseMovedLog answers 409 when the log of den id has entries that the caller may not read, because the den came
// from another link. It guards each call that can remove entries: a delete, and the settings with their retention.
func (a *api) refuseMovedLog(w http.ResponseWriter, req *http.Request, id, name string) bool {
	if a.r.ActivityAfter(req.Context(), id) == 0 {
		return false
	}
	writeError(w, http.StatusConflict, model.ErrConflict, "den "+name+" came from another link, and its activity log has entries from before that. "+
		"Only a user of the machine of the den can delete the log or change its settings, in the local Knoll there")
	return true
}

func (a *api) activitySettings(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	name, err := a.r.ActivityScope(req.Context(), id)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	var body model.ActivitySettingsRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	if a.refuseMovedLog(w, req, id, name) {
		return
	}
	st, err := a.r.Activity().SetSettings(id, body, activity.CallerFrom(req.Context()))
	if err != nil {
		a.actFail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *api) activityExport(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	name, err := a.r.ActivityScope(req.Context(), id)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	q, err := activityQuery(req)
	if err != nil {
		a.actFail(w, req, err)
		return
	}
	q.Floor = a.r.ActivityAfter(req.Context(), id)
	format := req.URL.Query().Get("format")
	switch format {
	case "", "jsonl":
		format = "jsonl"
		w.Header().Set("Content-Type", "application/x-ndjson")
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	default:
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "format must be jsonl or csv")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-activity.%s"`, name, format))
	body := &startedWriter{w: w}
	if err := a.r.Activity().Export(req.Context(), id, q, format, body); err != nil {
		if !body.started {
			w.Header().Del("Content-Disposition")
			a.actFail(w, req, err)
			return
		}
		if req.Context().Err() == nil {
			a.log.Warn("activity export cut", "den", id, "err", err)
		}
		panic(http.ErrAbortHandler) // tell the client that the file is incomplete
	}
}

// startedWriter knows if the answer has a first byte.
type startedWriter struct {
	w       io.Writer
	started bool
}

func (s *startedWriter) Write(p []byte) (int, error) {
	s.started = true
	return s.w.Write(p)
}

func (a *api) activityVerify(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	if _, err := a.r.ActivityScope(req.Context(), id); err != nil {
		a.fail(w, req, err)
		return
	}
	v, err := a.r.Activity().Verify(req.Context(), id)
	if err != nil {
		a.actFail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *api) activityDelete(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	name, err := a.r.ActivityScope(req.Context(), id)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	var body model.ActivityDeleteRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	if body.Confirm != name {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "confirm must be the den name "+name)
		return
	}
	if a.refuseMovedLog(w, req, id, name) {
		return
	}
	st, err := a.r.Activity().Delete(req.Context(), id, activity.CallerFrom(req.Context()))
	if err != nil {
		a.actFail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// activityReport writes an action that a hub or relay did for the den.
func (a *api) activityReport(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	if _, err := a.r.ActivityScope(req.Context(), id); err != nil {
		a.fail(w, req, err)
		return
	}
	var body model.ActivityReport
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	group, ok := model.ActivityReportActions[body.Action]
	if !ok {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "unknown activity action "+strconv.Quote(body.Action))
		return
	}
	switch body.Result {
	case "", model.ActivityOK, model.ActivityFailed, model.ActivityDenied:
	default:
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "result must be ok, error or denied")
		return
	}
	e := event(req, id, group, body.Action)
	e.Target, e.Result, e.Error, e.Details = clip(body.Target, 512), body.Result, clip(body.Error, 1024), body.Details
	e.Text = clip(body.Text, 200)
	if e.Text == "" {
		e.Text = reportText(body)
	}
	if group == model.ActivityGroupInput || model.ActivityDetailedReports[body.Action] {
		if !a.r.Activity().Detailed(id) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		e.Detailed = true
	}
	a.r.LogEvent(e, nil)
	w.WriteHeader(http.StatusNoContent)
}

// clip cuts s to at most n bytes on a character boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// reportText is the text of a report that came without one, from its details.
func reportText(r model.ActivityReport) string {
	d := r.Details
	num := func(k string) string {
		if v, ok := d[k].(float64); ok {
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
		return ""
	}
	str := func(k string) string { s, _ := d[k].(string); return s }
	fwd := "the forward of port " + r.Target
	if lp := num("local_port"); lp != "" {
		bind := str("bind")
		if bind == "" {
			bind = "127.0.0.1"
		}
		fwd = fmt.Sprintf("the forward %s:%s → port %s", bind, lp, r.Target)
	}
	switch r.Action {
	case "forward.start":
		return "Started " + fwd
	case "forward.stop":
		if c := num("connections"); c != "" {
			return fmt.Sprintf("Stopped %s (connections: %s)", fwd, c)
		}
		return "Stopped " + fwd
	case "forward.error":
		if m := str("message"); m != "" {
			return clip(fmt.Sprintf("Error of %s: %s", fwd, m), 200)
		}
		return "Error of " + fwd
	case "port_link.create":
		return "Made a link to port " + num("port")
	case "den.tags":
		after, _ := d["after"].([]any)
		if len(after) == 0 {
			return "Removed all tags"
		}
		tags := make([]string, 0, len(after))
		for _, t := range after {
			if s, ok := t.(string); ok {
				tags = append(tags, s)
			}
		}
		return clip("Set the tags: "+strings.Join(tags, ", "), 200)
	case "recording.local.start":
		return clip("Started a recording on the local machine: "+r.Target, 200)
	case "recording.local.stop":
		return clip("Stopped a recording on the local machine: "+r.Target, 200)
	case "screenshot.local":
		return clip("Saved a screenshot on the local machine: "+r.Target, 200)
	case "file.download.local":
		return clip("Downloaded "+r.Target+" to the local machine", 200)
	case "display.clipboard.sync":
		return "Synced the clipboard"
	}
	return r.Action
}

func secretNames(refs []model.SecretRef) []string {
	names := make([]string, 0, len(refs))
	for _, r := range refs {
		names = append(names, r.Secret)
	}
	return names
}

// commandLine is the text of an exec: the shell script or the quoted arguments.
func commandLine(req model.ExecRequest) string {
	if req.Shell != "" {
		return req.Shell
	}
	parts := make([]string, len(req.Cmd))
	for i, a := range req.Cmd {
		if a == "" || strings.ContainsAny(a, " \t\n'\"\\$") {
			a = strconv.Quote(a)
		}
		parts[i] = a
	}
	return strings.Join(parts, " ")
}

func execEvent(req *http.Request, id string, body model.ExecRequest, res model.ExecResult, detailed bool) model.ActivityEvent {
	e := event(req, id, model.ActivityGroupCommands, "exec.run")
	e.Target = clip(commandLine(body), 2000)
	e.Text = "Ran: " + clip(strings.ReplaceAll(e.Target, "\n", " "), 120)
	e.Details = map[string]any{"exit_code": res.ExitCode, "duration_ms": res.DurationMS}
	if res.TimedOut {
		e.Details["timed_out"] = true
	}
	if body.User != "" {
		e.Details["user"] = body.User
	}
	if body.Workdir != "" {
		e.Details["workdir"] = body.Workdir
	}
	if detailed && body.Stdin != "" {
		e.Details["stdin_bytes"] = len(body.Stdin)
	}
	if res.ExitCode != 0 && e.Result == model.ActivityOK {
		e.Text += fmt.Sprintf(" (exit %d)", res.ExitCode)
	}
	return e
}

// inputEvent is the detailed entry of POST /input: the full text of typing.
// A pointer motion is one entry with its mode, time, steps and the final
// position, not one entry per step.
func inputEvent(req *http.Request, id string, body model.InputRequest, res model.InputResult) model.ActivityEvent {
	e := event(req, id, model.ActivityGroupInput, "input.api")
	e.Detailed, e.Target = true, body.Action
	d := map[string]any{"action": body.Action, "duration_ms": res.DurationMS}
	switch body.Action {
	case model.InputType:
		d["text"] = body.Text
		e.Text = "Typed through the input API: " + clip(strings.ReplaceAll(body.Text, "\n", "⏎"), 80)
	case model.InputKey:
		d["keys"] = body.Keys
		e.Text = "Pressed " + body.Keys
	default:
		d["x"], d["y"] = body.X, body.Y
		if body.Button != "" {
			d["button"] = body.Button
		}
		if body.Action == model.InputDrag {
			d["to_x"], d["to_y"] = body.ToX, body.ToY
		}
		if body.DX != 0 || body.DY != 0 {
			d["dx"], d["dy"] = body.DX, body.DY
		}
		e.Text = fmt.Sprintf("Input API: %s at %d,%d", body.Action, body.X, body.Y)
		if res.Steps > 0 {
			d["mode"], d["steps"], d["steps_per_sec"] = res.Mode, res.Steps, res.StepsPerSec
			e.Text += fmt.Sprintf(" (%s motion, %d steps in %d ms)", res.Mode, res.Steps, res.DurationMS)
		}
		if res.Final != nil {
			d["final_x"], d["final_y"] = res.Final.X, res.Final.Y
		}
	}
	e.Details = d
	return e
}
