// Package nodeapi serves the Node API of docs/ARCHITECTURE.md for one runner.
// Authentication is the job of the layer that mounts this handler.
package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/mburakdonmez/knoll/internal/activity"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/runner"
)

const (
	maxJSONBody = 32 << 20 // exec stdin travels in JSON
	maxFileBody = 64 << 30
	maxWSFrame  = 1 << 20
	maxDatagram = 65507 // backend.MaxDatagram: one UDP message
)

type api struct {
	r   *runner.Runner
	log *slog.Logger
}

// New returns the Node API handler, rooted at "/".
func New(r *runner.Runner) http.Handler {
	a := &api{r: r, log: slog.Default().With("component", "nodeapi")}
	mux := http.NewServeMux()
	mux.Handle("/api/v1/node", methods{http.MethodGet: a.node})
	mux.Handle("/api/v1/engines", methods{http.MethodGet: a.engines})
	mux.Handle("/api/v1/engines/{id}", methods{http.MethodPost: a.engineAction})
	mux.Handle("/api/v1/images", methods{http.MethodGet: a.images})
	mux.Handle("/api/v1/images/{kind}", methods{http.MethodPost: a.imageAction})
	mux.Handle("/api/v1/prepare", methods{http.MethodPost: a.prepare})
	mux.Handle("/api/v1/jobs", methods{http.MethodGet: a.jobs})
	mux.Handle("/api/v1/jobs/{id}", methods{http.MethodDelete: a.cancelJob})
	mux.Handle("/api/v1/jobs/{id}/retry", methods{http.MethodPost: a.retryJob})
	mux.Handle("/api/v1/upgrade", methods{http.MethodPost: a.upgrade})
	mux.Handle("/api/v1/dens", methods{http.MethodGet: a.list, http.MethodPost: a.create})
	mux.Handle("/api/v1/dens/{id}", methods{http.MethodGet: a.get, http.MethodPatch: a.update, http.MethodDelete: a.delete})
	mux.Handle("/api/v1/dens/{id}/start", methods{http.MethodPost: a.start})
	mux.Handle("/api/v1/dens/{id}/stop", methods{http.MethodPost: a.stop})
	mux.Handle("/api/v1/dens/{id}/restart", methods{http.MethodPost: a.restart})
	mux.Handle("/api/v1/dens/{id}/secrets", methods{http.MethodPut: a.putSecrets})
	mux.Handle("/api/v1/dens/{id}/secrets/use", methods{http.MethodPost: a.useSecret})
	mux.Handle("/api/v1/dens/{id}/exec", methods{http.MethodPost: a.exec})
	mux.Handle("/api/v1/dens/{id}/files", methods{http.MethodGet: a.readFile, http.MethodPut: a.writeFile})
	a.fsRoutes(mux)
	a.recordRoutes(mux)
	mux.Handle("/api/v1/dens/{id}/input", methods{http.MethodPost: a.input})
	mux.Handle("/api/v1/dens/{id}/terminal", methods{http.MethodGet: a.terminal})
	mux.Handle("/api/v1/dens/{id}/vnc", methods{http.MethodGet: a.vnc})
	mux.Handle("/api/v1/dens/{id}/logs", methods{http.MethodGet: a.logs})
	ps := newPorts(r, a.fail)
	ps.logEvent = a.r.LogEvent
	ps.mount(mux)
	(&entrances{r: r, fail: a.fail}).mount(mux)
	a.activityRoutes(mux)
	a.metricsRoutes(mux)
	a.cloneRoutes(mux)
	a.archiveRoutes(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "no such endpoint: "+req.Method+" "+req.URL.Path)
	})
	return withCaller(mux)
}

// methods dispatches by HTTP method and answers 405 with a JSON error.
type methods map[string]http.HandlerFunc

func (m methods) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if h, ok := m[req.Method]; ok {
		h(w, req)
		return
	}
	if req.Method == http.MethodHead {
		if h, ok := m[http.MethodGet]; ok {
			h(w, req)
			return
		}
	}
	allow := make([]string, 0, len(m))
	for k := range m {
		allow = append(allow, k)
	}
	w.Header().Set("Allow", strings.Join(allow, ", "))
	writeError(w, http.StatusMethodNotAllowed, model.ErrBadRequest, "method "+req.Method+" is not allowed")
}

// Status maps a model.Err* code to an HTTP status.
func Status(code string) int {
	switch code {
	case model.ErrNotFound:
		return http.StatusNotFound
	case model.ErrBadRequest:
		return http.StatusBadRequest
	case model.ErrConflict:
		return http.StatusConflict
	case model.ErrQuotaExceeded, model.ErrForbidden:
		return http.StatusForbidden
	case model.ErrUnauthorized:
		return http.StatusUnauthorized
	case model.ErrUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	writeErrorDetail(w, status, model.ErrorDetail{Code: code, Message: msg})
}

func writeErrorDetail(w http.ResponseWriter, status int, d model.ErrorDetail) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(model.ErrorBody{Error: d})
}

func (a *api) fail(w http.ResponseWriter, req *http.Request, err error) {
	if req.Context().Err() != nil {
		return // the client is gone
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		writeError(w, http.StatusRequestEntityTooLarge, model.ErrBadRequest, fmt.Sprintf("body is larger than %d bytes", mbe.Limit))
		return
	}
	var de interface{ ErrorDetail() model.ErrorDetail }
	if errors.As(err, &de) {
		d := de.ErrorDetail()
		writeErrorDetail(w, Status(d.Code), d)
		return
	}
	var se interface {
		HTTPStatus() int
		ErrorCode() string
	}
	if errors.As(err, &se) {
		writeError(w, se.HTTPStatus(), se.ErrorCode(), err.Error())
		return
	}
	d := runner.ErrorDetail(err)
	if d.Code == model.ErrInternal {
		a.log.Error("request failed", "method", req.Method, "path", req.URL.Path, "err", err)
		if a.r.Closed() { // the store of the runner is closed: the error is only the effect
			d = runner.ErrorDetail(runner.ErrClosed)
		}
	}
	status := Status(d.Code)
	if d.Detail == model.DetailModified {
		status = http.StatusPreconditionFailed
	}
	writeErrorDetail(w, status, d)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decode(w http.ResponseWriter, req *http.Request, v any) error {
	if err := model.DecodeJSON(http.MaxBytesReader(w, req.Body, maxJSONBody), v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return err
		}
		if errors.Is(err, io.EOF) {
			return &runner.Error{Code: model.ErrBadRequest, Message: "request body is empty"}
		}
		return &runner.Error{Code: model.ErrBadRequest, Message: "invalid JSON body: " + err.Error()}
	}
	return nil
}

func (a *api) node(w http.ResponseWriter, req *http.Request) {
	info, err := a.r.Info(req.Context())
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, info)
}

func (a *api) engines(w http.ResponseWriter, req *http.Request) {
	es, err := a.r.Engines(req.Context())
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, es)
}

func (a *api) engineAction(w http.ResponseWriter, req *http.Request) {
	var body model.EngineActionRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	e, err := a.r.EngineAction(req.Context(), req.PathValue("id"), body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (a *api) images(w http.ResponseWriter, req *http.Request) {
	st, err := a.r.Images(req.Context(), req.URL.Query().Get("engine"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *api) imageAction(w http.ResponseWriter, req *http.Request) {
	var body model.ImageActionRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	st, err := a.r.ImageAction(req.Context(), model.DenKind(req.PathValue("kind")), body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (a *api) prepare(w http.ResponseWriter, req *http.Request) {
	var body model.PrepareRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	st, err := a.r.Prepare(req.Context(), body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusAccepted, st)
}

func (a *api) upgrade(w http.ResponseWriter, req *http.Request) {
	var body model.UpgradeRequest
	if req.ContentLength != 0 {
		if err := decode(w, req, &body); err != nil {
			a.fail(w, req, err)
			return
		}
	}
	res, err := a.r.Upgrade(req.Context(), body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (a *api) jobs(w http.ResponseWriter, req *http.Request) {
	writeJSON(w, http.StatusOK, a.r.VisibleJobs(req.Context()))
}

func (a *api) cancelJob(w http.ResponseWriter, req *http.Request) {
	if err := a.r.CheckJob(req.Context(), req.PathValue("id")); err != nil {
		a.fail(w, req, err)
		return
	}
	j, err := a.r.Jobs().Cancel(req.Context(), req.PathValue("id"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (a *api) retryJob(w http.ResponseWriter, req *http.Request) {
	j, err := a.r.Jobs().Retry(req.PathValue("id"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (a *api) list(w http.ResponseWriter, req *http.Request) {
	bs, err := a.r.List(req.Context())
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, bs)
}

func (a *api) create(w http.ResponseWriter, req *http.Request) {
	var body model.CreateDenRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	b, err := a.r.Create(secretsContext(req), body)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	e := event(req, b.ID, model.ActivityGroupLifecycle, "den.create")
	e.Target, e.Text = b.Name, "Created the den "+b.Name
	e.Details = map[string]any{"kind": b.Kind, "image": b.Image, "engine": b.Engine, "isolation": b.Isolation,
		"cpus": b.Resources.CPUs, "memory_mb": b.Resources.MemoryMB, "activity": b.Activity}
	if len(b.Secrets) > 0 {
		e.Details["secrets"] = secretNames(b.Secrets)
	}
	a.done(e, nil)
	writeJSON(w, http.StatusCreated, b)
}

// HeaderSecretsGrant carries the relay grant of the secrets of a request.
const HeaderSecretsGrant = "X-Knoll-Secrets-Grant"

// secretsContext passes the secrets grant and the user of the relay to the
// runner. Only a link-scoped request carries them: the relay sets these
// headers and drops any client copy. A local request never has a grant.
func secretsContext(req *http.Request) context.Context {
	ctx := req.Context()
	if _, linked := runner.LinkFromContext(ctx); !linked {
		return ctx
	}
	return runner.WithSecretsGrant(ctx, req.Header.Get(HeaderSecretsGrant), req.Header.Get("X-Knoll-User"))
}

func (a *api) putSecrets(w http.ResponseWriter, req *http.Request) {
	var body model.DenSecretsRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	b, err := a.r.SetSecrets(secretsContext(req), req.PathValue("id"), body)
	e := event(req, req.PathValue("id"), model.ActivityGroupSecrets, "secrets.attach")
	names := secretNames(body.Secrets)
	e.Target, e.Details = strings.Join(names, ", "), map[string]any{"secrets": names}
	e.Text = "Attached secrets: " + e.Target
	if len(names) == 0 {
		e.Text = "Removed the attached secrets"
	}
	a.done(e, err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

// useSecret passes the one-time grant of the relay only on a link-scoped
// request: the relay sets the header and drops any client copy.
func (a *api) useSecret(w http.ResponseWriter, req *http.Request) {
	var body model.SecretUseRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	ctx := req.Context()
	if _, linked := runner.LinkFromContext(ctx); linked {
		ctx = runner.WithSecretUse(ctx, req.Header.Get(model.SecretUseHeader))
	}
	res, err := a.r.UseSecret(ctx, req.PathValue("id"), body)
	if e := secretUseEvent(req, req.PathValue("id"), body, res); res.Version > 0 {
		a.r.LogEvent(e, err) // the node got the value: the den can have it, also after a cancel
	} else {
		a.done(e, err)
	}
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// secretUseEvent is the activity entry of a secret use. For a TOTP secret it
// names what went in (value otp: a code, or secret), never the code.
func secretUseEvent(req *http.Request, id string, body model.SecretUseRequest, res model.SecretUseResult) model.ActivityEvent {
	e := event(req, id, model.ActivityGroupSecrets, "secret.use")
	e.Target, e.Text = body.Secret, "Used the secret "+body.Secret+" ("+body.Action+")"
	e.Details = map[string]any{"secret": body.Secret, "action": body.Action}
	if body.Path != "" {
		e.Details["path"] = body.Path
	}
	if res.Value != "" {
		what := "secret"
		if res.Value == model.SecretValueOTP {
			what = "code"
		}
		e.Details["value"] = res.Value
		e.Text = "Used the secret " + body.Secret + " (" + body.Action + ", " + what + ")"
	}
	return e
}

func (a *api) get(w http.ResponseWriter, req *http.Request) {
	b, err := a.r.Get(req.Context(), req.PathValue("id"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (a *api) delete(w http.ResponseWriter, req *http.Request) {
	id := req.PathValue("id")
	forget := false
	if v := req.URL.Query().Get("forget"); v != "" {
		var err error
		if forget, err = strconv.ParseBool(v); err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "forget must be true or false")
			return
		}
	}
	_, name, _ := a.r.Activity().Scope(id)
	e := event(req, id, model.ActivityGroupLifecycle, "den.delete")
	e.Target, e.Text = name, "Deleted the den "+name
	var err error
	if forget {
		e.Text = "Removed the den " + name + " from Knoll only: nothing in its engine is deleted"
		e.Details = map[string]any{"forget": true}
		err = a.r.Forget(req.Context(), id)
	} else {
		err = a.r.Delete(req.Context(), id)
	}
	a.done(e, err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) start(w http.ResponseWriter, req *http.Request) {
	b, err := a.r.Start(req.Context(), req.PathValue("id"))
	e := event(req, req.PathValue("id"), model.ActivityGroupLifecycle, "den.start")
	e.Text = "Started the den"
	a.done(e, err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (a *api) stop(w http.ResponseWriter, req *http.Request) {
	b, err := a.r.Stop(req.Context(), req.PathValue("id"))
	e := event(req, req.PathValue("id"), model.ActivityGroupLifecycle, "den.stop")
	e.Text = "Stopped the den"
	if b.Deleted {
		e.Text = "Stopped and deleted the den (Delete when stopped)"
		e.Details = map[string]any{"deleted": true}
	}
	a.done(e, err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (a *api) restart(w http.ResponseWriter, req *http.Request) {
	b, err := a.r.Restart(req.Context(), req.PathValue("id"))
	e := event(req, req.PathValue("id"), model.ActivityGroupLifecycle, "den.restart")
	e.Text = "Restarted the den"
	a.done(e, err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (a *api) update(w http.ResponseWriter, req *http.Request) {
	var body model.UpdateDenRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	id := req.PathValue("id")
	b, changed, err := a.r.Update(req.Context(), id, body)
	if body.DeleteOnStop != nil && (err != nil || changed) {
		e := event(req, id, model.ActivityGroupLifecycle, "den.settings")
		e.Text = "Turned off Delete when stopped: the den stays when it stops"
		if *body.DeleteOnStop {
			e.Text = "Turned on Delete when stopped: the den is deleted when it stops"
		}
		e.Details = map[string]any{"delete_on_stop": *body.DeleteOnStop}
		a.done(e, err)
	}
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (a *api) exec(w http.ResponseWriter, req *http.Request) {
	var body model.ExecRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	id := req.PathValue("id")
	res, err := a.r.Exec(req.Context(), id, body)
	a.done(execEvent(req, id, body, res, a.r.Activity().Detailed(id)), err)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *api) screenshot(w http.ResponseWriter, req *http.Request) {
	png, err := a.r.Screenshot(req.Context(), req.PathValue("id"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(png)))
	_, _ = w.Write(png)
}

func (a *api) input(w http.ResponseWriter, req *http.Request) {
	var body model.InputRequest
	if err := decode(w, req, &body); err != nil {
		a.fail(w, req, err)
		return
	}
	id := req.PathValue("id")
	res, err := a.r.Input(req.Context(), id, body)
	if a.r.Activity().Detailed(id) {
		a.done(inputEvent(req, id, body, res), err)
	}
	if err != nil {
		a.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (a *api) logs(w http.ResponseWriter, req *http.Request) {
	tail := 0
	if s := req.URL.Query().Get("tail"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "tail must be a number")
			return
		}
		tail = n
	}
	rc, err := a.r.Logs(req.Context(), req.PathValue("id"), tail)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

// sizeParam reads a terminal dimension; missing means def.
func sizeParam(req *http.Request, name string, def int) (int, error) {
	s := req.URL.Query().Get(name)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 1000 {
		return 0, &runner.Error{Code: model.ErrBadRequest, Message: name + " must be a number from 1 to 1000"}
	}
	return n, nil
}

type resizeMsg struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

func (a *api) terminal(w http.ResponseWriter, req *http.Request) {
	cols, err := sizeParam(req, "cols", 80)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	rows, err := sizeParam(req, "rows", 24)
	if err != nil {
		a.fail(w, req, err)
		return
	}
	// The PTY opens before the upgrade so errors are plain HTTP errors.
	pty, err := a.r.Terminal(req.Context(), req.PathValue("id"), cols, rows)
	if errors.Is(err, runner.ErrNoTerminal) && activity.CallerFrom(req.Context()).Actor.Client == "ui" {
		a.refuseTerminal(w, req, err)
		return
	}
	if err != nil {
		a.fail(w, req, err)
		return
	}
	defer pty.Close()
	c, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(maxWSFrame)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	term := a.r.Activity().OpenTerminal(req.PathValue("id"), activity.CallerFrom(req.Context()), cols, rows)
	defer term.Close()

	go func() {
		defer pty.Close() // ends a Write that waits: the loop below does not see the end of the output then
		defer cancel()
		buf := make([]byte, 32<<10)
		for {
			n, err := pty.Read(buf)
			if n > 0 {
				term.Output(n)
				if werr := c.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				c.Close(websocket.StatusNormalClosure, "terminal closed")
				return
			}
		}
	}()
	for {
		typ, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		switch typ {
		case websocket.MessageBinary:
			term.Input(data)
			if _, err := pty.Write(data); err != nil {
				return
			}
		case websocket.MessageText:
			var m resizeMsg
			if json.Unmarshal(data, &m) == nil && m.Type == "resize" && m.Cols > 0 && m.Rows > 0 && m.Cols <= 1000 && m.Rows <= 1000 {
				rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
				if err := pty.Resize(rctx, m.Cols, m.Rows); err != nil {
					a.log.Debug("terminal resize", "err", err)
				}
				rcancel()
			}
		}
	}
}

// refuseTerminal shows err in the terminal of a browser: a page cannot read the HTTP error of a WebSocket.
// It accepts each Origin, as the terminal does: the API takes only a token from the header or the query, never a cookie.
// Thus a page of another origin cannot use the login of the user.
func (a *api) refuseTerminal(w http.ResponseWriter, req *http.Request, err error) {
	c, aerr := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if aerr != nil {
		return
	}
	defer c.CloseNow()
	if c.Write(req.Context(), websocket.MessageBinary, []byte(err.Error()+"\r\n")) == nil {
		_ = c.Close(websocket.StatusPolicyViolation, runner.ErrNoTerminal.Error())
	}
}

func (a *api) vnc(w http.ResponseWriter, req *http.Request) {
	conn, err := a.r.DialVNC(req.Context(), req.PathValue("id"))
	if err != nil {
		a.fail(w, req, err)
		return
	}
	defer conn.Close()
	c, err := websocket.Accept(w, req, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{"binary"}})
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(maxWSFrame)
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	disp := a.r.Activity().OpenDisplay(req.PathValue("id"), activity.CallerFrom(req.Context()))
	defer disp.Close()
	ws := websocket.NetConn(ctx, c, websocket.MessageBinary)
	defer ws.Close()
	tap := tapConn{Conn: conn, d: disp}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(ws, tap); done <- struct{}{} }()
	go func() { _, _ = io.Copy(tap, ws); done <- struct{}{} }()
	<-done
	cancel()
	conn.Close()
	ws.Close()
	<-done
}

// tapConn shows the RFB bytes of a VNC connection to its activity recorder.
type tapConn struct {
	net.Conn
	d *activity.Display
}

func (t tapConn) Read(p []byte) (int, error) {
	n, err := t.Conn.Read(p)
	if n > 0 {
		t.d.Server(p[:n])
	}
	return n, err
}

func (t tapConn) Write(p []byte) (int, error) {
	t.d.Client(p)
	return t.Conn.Write(p)
}
