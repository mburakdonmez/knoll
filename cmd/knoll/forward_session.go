package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/apiclient"
	"github.com/mburakdonmez/knoll/internal/model"
)

// Times of `den forward` while its hub is away. Tests shorten them.
var (
	// forwardWatch is how often `den forward` reads its forwards from the
	// hub. The wait between two tries of an outage grows to 5 times this.
	forwardWatch = time.Second
	// forwardRetryLimit ends the command when its forwards do not come back.
	forwardRetryLimit = 2 * time.Minute
	// forwardStartGrace is how long a refusal can come from a node that still
	// starts: it shows a den as stopped until the containers run, and an old
	// listener in a den can hold its port.
	forwardStartGrace = 15 * time.Second
	forwardReadLimit  = 10 * time.Second // one read
	// forwardCreateLimit is for one create or hold. The hub waits up to 15 s
	// for the node of a forward, and a node up to 30 s for a listener in a den.
	forwardCreateLimit = 45 * time.Second
	// forwardHoldWait is how long the end of a hold can come after the 404 of its entrance.
	forwardHoldWait = 2 * time.Second
	// forwardNow is the clock of forwardStartGrace.
	forwardNow = time.Now
)

// notReady is a refusal that can change while the hub, the node or the den
// starts. With grace, it is definite after forwardStartGrace.
type notReady struct {
	error
	grace bool
}

func (e notReady) Unwrap() error { return e.error }

// Who answers an API call of `den forward`.
const (
	theHub  = "the Knoll hub"
	theNode = "the node" // through the hub
)

// callError is a failed API call: who did not answer, or answered err.
type callError struct {
	who    string
	silent bool // no answer
	err    error
}

func (e callError) Unwrap() error { return e.err }

func (e callError) Error() string {
	switch {
	case e.silent:
		return e.who + " did not answer" + suffix(e.cause())
	case isAway(e):
		return e.cause()
	}
	return e.err.Error()
}

// cause is the text of an answer, or the last cause of a missing answer: ""
// for a time limit.
func (e callError) cause() string {
	err := e.err
	if a, ok := errors.AsType[*apiclient.Error](err); ok && a.Message != "" {
		// The hub adds the network error to "relay did not answer".
		if who, _, ok := strings.Cut(a.Message, " did not answer: "); ok {
			return who + " did not answer"
		}
		return strings.TrimSuffix(a.Message, ".")
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return ""
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection closed"
	}
	for u := errors.Unwrap(err); u != nil; u = errors.Unwrap(err) {
		err = u
	}
	return strings.TrimSuffix(err.Error(), ".")
}

// isAway reports whether err is a call without an answer, or the answer of a
// hub, relay or node that is not ready.
func isAway(err error) bool {
	c, _ := errors.AsType[callError](err)
	a, ok := errors.AsType[*apiclient.Error](err)
	return c.silent || ok && a.Status >= http.StatusInternalServerError
}

// hubSession keeps the ephemeral forwards of one `den forward` in the local
// hub: it tries again while the hub or the node does not answer.
type hubSession struct {
	target *apiclient.Target
	out    io.Writer
	// current is the hub process that answered last, "" for a hub that does
	// not report it (0.3.1).
	current string
	down    time.Time // start of the outage; zero: none
	back    string    // the line at the end of the outage
	grace   time.Time // start of forwardStartGrace; zero: not started
	renewed bool      // this outage made a forward again
}

func (s *hubSession) client() *apiclient.Client { return s.target.Client }

// identify reads which hub process answers.
func (s *hubSession) identify(ctx context.Context) error {
	me, err := limited(ctx, s, theHub, forwardReadLimit, s.client().Me)
	if _, answer := errors.AsType[*apiclient.Error](err); answer && !isAway(err) && !apiclient.IsUnauthorized(err) {
		return fmt.Errorf("the program at %s does not answer as a Knoll hub: %w", s.host(), err)
	}
	if err != nil {
		return err
	}
	s.current = me.Instance
	s.startGrace()
	return nil
}

func (s *hubSession) startGrace() {
	if s.grace.IsZero() {
		s.grace = forwardNow()
	}
}

// starting reports whether the hub, the node or the runtime came back a short time ago.
func (s *hubSession) starting() bool { return forwardNow().Sub(s.grace) < forwardStartGrace }

// lost explains a forward that the hub does not know. instance is the hub
// process that made it. lost is true when that hub restarted, false when a
// user stopped or removed the forward.
func (s *hubSession) lost(ctx context.Context, instance string) (bool, error) {
	if err := s.identify(ctx); err != nil {
		return false, err
	}
	if s.current == "" && instance == "" {
		if !s.down.IsZero() {
			return true, nil
		}
		// A 0.3.1 hub forgets its forwards a moment before it stops to answer.
		if !sleep(ctx, forwardWatch) {
			return false, ctx.Err()
		}
		if err := s.identify(ctx); err != nil {
			return false, err
		}
	}
	return s.current != instance, nil
}

// watch runs pass, which returns how many forwards are left, until Ctrl-C (nil),
// a definite error, or an outage of forwardRetryLimit.
func (s *hubSession) watch(ctx context.Context, pass func(context.Context) (int, error)) error {
	wait := forwardWatch
	for sleep(ctx, wait) {
		left, err := s.try(ctx, pass)
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil:
			if !s.down.IsZero() && !s.renewed {
				sayln(s.out, s.back)
			}
			s.down, s.grace, s.renewed = time.Time{}, time.Time{}, false
			wait = forwardWatch
			if left == 0 {
				return errors.New("no forwarded port is left")
			}
			continue
		case s.definite(err):
			s.down = time.Time{} // the hub answers: it can remove the other forwards
			if c := s.source(ctx, err); c.who == theHub && apiclient.IsUnauthorized(c.err) {
				return fmt.Errorf("the Knoll hub at %s refused the token, so the forward ended. Run the command again with the token of the hub. "+
					"It is in the file `local-token` in the home folder of the hub", s.host())
			}
			return err
		}
		if isAway(err) {
			s.grace = time.Time{} // it starts when the hub and the node answer again
		}
		if s.down.IsZero() {
			s.down = time.Now()
			line := s.outage(ctx, err)
			if ctx.Err() != nil {
				return nil
			}
			sayln(s.out, line)
			continue
		}
		rest := forwardRetryLimit - time.Since(s.down)
		if rest <= 0 {
			return fmt.Errorf("the forward did not come back in %s: %w", limitText(forwardRetryLimit), err)
		}
		wait = min(2*wait, 5*forwardWatch, rest)
	}
	return nil
}

// host is the address of the hub without its scheme.
func (s *hubSession) host() string {
	_, host, _ := strings.Cut(s.client().BaseURL(), "://")
	return host
}

// source returns the failed call of err. A call to the node goes through the
// hub, so source asks the hub itself: its own failure is then the cause.
func (s *hubSession) source(ctx context.Context, err error) callError {
	c, _ := errors.AsType[callError](err)
	if c.who == theNode && (c.silent || apiclient.IsUnauthorized(c.err)) {
		_, herr := limited(ctx, s, theHub, min(forwardReadLimit, 2*time.Second), s.client().Me)
		if h, ok := errors.AsType[callError](herr); ok {
			return h
		}
	}
	return c
}

// outage returns the line at the start of an outage: what is not ready after
// err, and how long the command tries again. It keeps the line for the end.
func (s *hubSession) outage(ctx context.Context, err error) string {
	line, limit := "", forwardRetryLimit
	s.back = "The node is available again."
	refusal, refused := errors.AsType[notReady](err)
	c := s.source(ctx, err)
	switch {
	case refused:
		if refusal.grace {
			limit = min(limit, forwardStartGrace)
		}
		text := err.Error() // "cannot forward ..."
		line = strings.ToUpper(text[:1]) + strings.TrimSuffix(text[1:], ".")
	case c.who == theHub && c.silent:
		line, s.back = "The Knoll hub at "+s.host()+" does not answer"+suffix(c.cause()), "The Knoll hub answers again."
	case c.who == theHub:
		line, s.back = "The Knoll hub is not ready: "+c.cause(), "The Knoll hub answers again."
	default:
		line = "The node is not available" + suffix(c.cause())
	}
	return line + ". Trying again for " + limitText(limit) + "."
}

func (s *hubSession) try(ctx context.Context, pass func(context.Context) (int, error)) (int, error) {
	if !s.down.IsZero() {
		if err := s.target.Refresh(); err != nil {
			return 0, notReady{error: err}
		}
		if err := s.identify(ctx); err != nil {
			return 0, err
		}
	}
	return pass(ctx)
}

// definite reports whether err is a refusal that a new try cannot change.
func (s *hubSession) definite(err error) bool {
	if _, ok := errors.AsType[notReady](err); ok || isAway(err) {
		return false
	}
	e, ok := errors.AsType[*apiclient.Error](err)
	switch {
	case !ok:
		return true
	case e.Status == http.StatusRequestTimeout || e.Status == http.StatusTooManyRequests ||
		e.Detail == model.DetailEngineNotReady:
		return false
	case e.Status == http.StatusUnauthorized:
		// A restarted hub can have a new token in its home folder.
		old := s.client().Token()
		return s.target.Refresh() == nil && s.client().Token() == old
	}
	return true
}

// readDen reads a den before a new registration. A den in the state error lost
// its container: that is a refusal.
func (s *hubSession) readDen(ctx context.Context, node, id string) (*model.Den, error) {
	b, err := limited(ctx, s, theNode, forwardReadLimit, func(ctx context.Context) (*model.Den, error) {
		return s.client().Den(ctx, node, id)
	})
	if err == nil && b.State == model.StateError {
		return nil, fmt.Errorf("den %s has an error: %s", b.Name, dash(b.Error))
	}
	return b, err
}

// checkRunning refuses a den that does not run. The refusal can change while
// the node starts.
func (s *hubSession) checkRunning(b *model.Den) error {
	text := fmt.Sprintf("den %s is %s", b.Name, b.State)
	switch {
	case b.State == model.StateRunning:
		return nil
	case b.Error != "":
		// Its runtime does not run. The den can stay stopped for a moment after the runtime starts.
		s.grace = forwardNow()
		return notReady{error: errors.New(text + ". " + b.Error)}
	case s.starting():
		return notReady{error: errors.New(text), grace: true}
	}
	return errors.New(text + ": start it first")
}

// checkEnabled refuses a den port that somebody disabled or removed: a new
// registration must not enable it.
func checkEnabled(b *model.Den, port int, proto string) error {
	ports := b.Ports
	if proto == model.PortProtocolUDP {
		ports = b.UDPPorts
	}
	if slices.Contains(ports, port) {
		return nil
	}
	return fmt.Errorf("port %d%s of den %s is not enabled: somebody disabled or removed it. Enable it with `knoll den ports enable %s %d%s%s`",
		port, protoSuffix(proto), b.Name, model.CommandArg(b.Name, b.ID), port, protoSuffix(proto), nodeFlag())
}

// refused marks the create error err as notReady when it can change while the
// node starts. unsure becomes true when the create can have worked. With
// portFrees, the old listener can still hold the port.
func (s *hubSession) refused(err error, unsure *bool, portFrees bool) error {
	e, ok := errors.AsType[*apiclient.Error](err)
	switch {
	case !ok || e.Status >= http.StatusInternalServerError:
		*unsure = true
	case e.Status == http.StatusConflict && (e.Detail == "" || e.Detail == model.DetailPortInUse && portFrees) && s.starting():
		return notReady{error: errors.New(e.Message), grace: true}
	}
	return err
}

// stopContext bounds the removal of the forwards at the end of the command.
func (s *hubSession) stopContext() (context.Context, context.CancelFunc) {
	limit := 5 * time.Second
	if !s.down.IsZero() {
		limit = min(time.Second, forwardReadLimit) // the hub ends them itself when this process is gone
	}
	return context.WithTimeout(context.Background(), limit)
}

// limited runs one API call to who with its own time limit, which does not go
// past the end of an outage by more than a second.
func limited[T any](ctx context.Context, s *hubSession, who string, limit time.Duration, call func(context.Context) (T, error)) (T, error) {
	if !s.down.IsZero() {
		limit = min(limit, max(forwardRetryLimit-time.Since(s.down), time.Second))
	}
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	v, err := call(cctx)
	if err == nil || ctx.Err() != nil {
		return v, err
	}
	_, answer := errors.AsType[*apiclient.Error](err)
	return v, callError{who: who, silent: !answer, err: err}
}

// limitText is d in words, for example "2 minutes".
func limitText(d time.Duration) string {
	switch {
	case d >= time.Minute && d%time.Minute == 0:
		return plural(int(d/time.Minute), "minute")
	case d >= time.Second && d%time.Second == 0:
		return plural(int(d/time.Second), "second")
	}
	return d.String()
}

// eachForward runs check on each item, drops the items that it does not keep,
// and returns how many are left. It stops at the first error.
func eachForward[T any](items *[]*T, check func(*T) (keep bool, err error)) (int, error) {
	for i := 0; i < len(*items); {
		keep, err := check((*items)[i])
		switch {
		case err != nil:
			return len(*items), err
		case keep:
			i++
		default:
			*items = slices.Delete(*items, i, i+1)
		}
	}
	return len(*items), nil
}

// sleep waits for d. It returns false when ctx ends first.
func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
