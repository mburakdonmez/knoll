package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const msgSecretUseNoGrant = "The relay sent no secret use grant. Using a secret in a running den needs Knoll 0.2.12 on the relay."

// secretTypeWait bounds the wait of a typed secret for the other typing actions of the den. The web UI ends the call
// after 60 s, and the typing must fit too. Tests shorten it.
var secretTypeWait = 30 * time.Second

type secretUseKey struct{}

// WithSecretUse carries the one-time relay grant (X-Knoll-Secret-Use) of a
// link-scoped request. The Node API sets it only on link-scoped requests.
func WithSecretUse(ctx context.Context, grant string) context.Context {
	return context.WithValue(ctx, secretUseKey{}, grant)
}

// The scripts of a secret use. The value comes on stdin, never on argv.
const (
	// secretUseWrite writes stdin to $1 for user $2 (mode 0600) as root. $3 is
	// "run" for /run/knoll/secrets. $4 > 0 deletes the file after $4 seconds
	// when it is still the same file.
	secretUseWrite = `set -e
p=$1 u=$2 d=${1%/*}
if [ "$3" = run ]; then
  tmpfs=
  while read -r _ m t _; do
    if [ "$m" = /run/knoll ] && [ "$t" = tmpfs ]; then tmpfs=1; fi
  done < /proc/mounts
  [ -n "$tmpfs" ] || exit 4
  if [ ! -d "$d" ]; then mkdir -m 0700 "$d"; chown "$u" "$d"; fi
fi
[ -d "$d" ] || exit 3
[ ! -d "$p" ] || exit 5
umask 077
t=$(mktemp "$d/.knoll-secret-XXXXXX")
trap 'rm -f "$t"' EXIT
cat > "$t"
chown "$u:" "$t" 2>/dev/null || chown "$u" "$t"
chmod 0600 "$t"
mv -f "$t" "$p"
i=$(stat -c %i "$p")
if [ "$4" -gt 0 ]; then
  ( sleep "$4"; [ "$(stat -c %i "$p" 2>/dev/null)" = "$i" ] && rm -f "$p" ) </dev/null >/dev/null 2>&1 &
fi
printf '%s\n' "$i"`
	// secretUseSweep deletes file $1 when it still has inode $2: at once when
	// $3 is 0, else after $3 seconds.
	secretUseSweep = `if [ "$3" -gt 0 ]; then
  ( sleep "$3"; [ "$(stat -c %i "$1" 2>/dev/null)" = "$2" ] && rm -f "$1" ) </dev/null >/dev/null 2>&1 &
  exit 0
fi
if [ "$(stat -c %i "$1" 2>/dev/null)" = "$2" ]; then rm -f "$1"; fi
true`
	// secretTmpfsProbe succeeds when /run/knoll is a memory file system.
	secretTmpfsProbe = `while read -r _ m t _; do
  if [ "$m" = /run/knoll ] && [ "$t" = tmpfs ]; then exit 0; fi
done < /proc/mounts
exit 1`
	// secretUseClipboard puts stdin in the X clipboard. The VNC server does not
	// send this change to its clients. $1 > 0 clears the clipboard after $1
	// seconds when it still holds the value.
	secretUseClipboard = `command -v xclip >/dev/null 2>&1 || exit 3
quiet() { c=; if [ "$(vncconfig -display :1 -get SendCutText 2>/dev/null)" = 1 ] && vncconfig -display :1 -set SendCutText=0 >/dev/null 2>&1; then c=1; fi; }
loud() { if [ -n "$c" ]; then sleep 0.5; vncconfig -display :1 -set SendCutText=1 >/dev/null 2>&1; fi; }
quiet
xclip -selection clipboard -i >/dev/null 2>&1
rc=$?
loud
[ $rc = 0 ] || exit 6
[ "$1" -gt 0 ] || exit 0
h=$(xclip -o -selection clipboard 2>/dev/null | sha256sum)
( sleep "$1"
  [ "$(xclip -o -selection clipboard 2>/dev/null | sha256sum)" = "$h" ] || exit 0
  quiet
  xclip -selection clipboard -i </dev/null >/dev/null 2>&1
  loud ) </dev/null >/dev/null 2>&1 &`
)

// UseSecret is POST /api/v1/dens/{id}/secrets/use: it gets the value of
// one secret from the relay with the grant of the request, and puts it into
// the running den. The value never goes back to the caller. The result has a
// Version when the node got the value, also with an error.
func (r *Runner) UseSecret(ctx context.Context, id string, req model.SecretUseRequest) (model.SecretUseResult, error) {
	out := model.SecretUseResult{Secret: req.Secret, Action: req.Action}
	if err := checkSecretUse(req); err != nil {
		return out, err
	}
	if link, ok := LinkFromContext(ctx); !ok || link == "" {
		return out, conflict(msgSecretsLocal)
	}
	grant, _ := ctx.Value(secretUseKey{}).(string)
	if grant == "" {
		return out, conflict(msgSecretUseNoGrant)
	}
	if r.cfg.Secrets == nil {
		return out, conflict("This node cannot get secrets from a relay.")
	}
	rec, err := r.get(ctx, id)
	if err != nil {
		return out, err
	}
	if req.Action != model.SecretUseFile && rec.Kind != model.KindDesktop {
		return out, conflict("den %s is a %s den without a display. Write the secret to a file.", rec.Name, rec.Kind)
	}
	if req.Action == model.SecretUseType {
		// Before the relay gives the value: a secret that somebody deletes during the wait is not typed.
		waitCtx, cancel := context.WithTimeout(ctx, secretTypeWait)
		unlock, err := r.lockInput(waitCtx, id)
		cancel()
		if err != nil && ctx.Err() == nil {
			return out, conflict("another typing action in this den did not end in %s. The secret was not typed. Try again later.", secretTypeWait)
		}
		if err != nil {
			return out, err
		}
		defer unlock()
	}
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return out, err
	}
	var file string
	if req.Action == model.SecretUseFile {
		if file, err = secretUsePath(req, rec.Managed); err != nil {
			return out, err
		}
		// A file in memory is gone when the den stops: prefer it.
		if req.Path == "" && rootExec(ctx, be, rec.ContainerID, nil, nil, secretTmpfsProbe) == nil {
			file = model.SecretsDir + "/" + req.Secret
		}
		out.Path = file
	}
	res, err := r.cfg.Secrets.UseSecret(ctx, rec.LinkID, model.SecretUseResolveRequest{
		DenID: rec.ID, Grant: grant, Secret: req.Secret, Action: req.Action, Path: file})
	defer clear(res.Value)
	if err != nil {
		return out, err
	}
	out.Secret, out.Version, out.Value = res.Secret, res.Version, res.Kind
	deleteAfter, clearAfter := req.DeleteAfterSec, req.ClearAfterSec
	if res.Kind == model.SecretValueOTP && res.ExpiresIn > 0 {
		t := time.Now().UTC().Add(time.Duration(res.ExpiresIn) * time.Second).Truncate(time.Second)
		out.ExpiresAt = &t
		deleteAfter, clearAfter = codeDelay(deleteAfter, res.ExpiresIn), codeDelay(clearAfter, res.ExpiresIn)
	}
	value := res.Value
	if req.Action != model.SecretUseFile {
		if res.Binary || !utf8.Valid(value) || bytes.IndexByte(value, 0) >= 0 {
			return out, conflict("secret %s is not text. Write it to a file.", req.Secret)
		}
		value = trimNewline(value)
	}
	r.touch(rec.ID)
	switch req.Action {
	case model.SecretUseFile:
		err = r.writeSecretFile(ctx, be, rec, file, value, deleteAfter, &out)
	case model.SecretUseClipboard:
		err = r.secretToClipboard(ctx, be, rec, value, clearAfter, &out)
	case model.SecretUseType:
		err = r.typeSecret(ctx, id, value, &out)
	}
	if err != nil {
		return out, err
	}
	r.log.Info("secret used in a den", "den", rec.ID, "secret", out.Secret, "version", out.Version, "action", req.Action, "path", file)
	return out, nil
}

// codeDelay is the clear or delete delay of a code: its expiry, unless the
// request keeps it (0) or asks for less time.
func codeDelay(requested, expiresIn int) int {
	if requested == 0 {
		return 0
	}
	return min(requested, expiresIn)
}

// checkSecretUse checks a request like the relay does.
func checkSecretUse(req model.SecretUseRequest) error {
	if req.Value != "" && req.Value != model.SecretValueOTP && req.Value != model.SecretValueSecret {
		return badRequest("value must be otp or secret")
	}
	switch req.Action {
	case model.SecretUseClipboard, model.SecretUseFile, model.SecretUseType:
	default:
		return badRequest("action must be clipboard, file or type")
	}
	if !authz.ValidSecretName(req.Secret) {
		return badRequest("invalid secret name %q", req.Secret)
	}
	if req.Path != "" && req.Action != model.SecretUseFile {
		return badRequest("path is only for the file action")
	}
	for _, d := range []struct {
		name string
		v    int
		ok   bool
	}{{"delete_after_sec", req.DeleteAfterSec, req.Action == model.SecretUseFile}, {"clear_after_sec", req.ClearAfterSec, req.Action == model.SecretUseClipboard}} {
		switch {
		case d.v == 0:
		case !d.ok:
			return badRequest("%s does not apply to the %s action", d.name, req.Action)
		case d.v < model.SecretUseMinDelay || d.v > model.SecretUseMaxDelay:
			return badRequest("%s must be 0, or %d to %d seconds", d.name, model.SecretUseMinDelay, model.SecretUseMaxDelay)
		}
	}
	return nil
}

// secretUsePath is the file of a file action: the default path, a file in
// /run/knoll/secrets, or a path in /tmp or the home folder of knoll.
func secretUsePath(req model.SecretUseRequest, managed bool) (string, error) {
	if req.Path == "" {
		return model.SecretUseFilePrefix + req.Secret, nil
	}
	if len(req.Path) > model.SecretUseMaxPath || strings.ContainsAny(req.Path, "\x00\n\r") {
		return "", badRequest("path must be at most %d bytes without control characters", model.SecretUseMaxPath)
	}
	if !strings.HasPrefix(req.Path, "/") {
		return "", badRequest("path must be absolute")
	}
	p := path.Clean(req.Path)
	dir, name := path.Split(p)
	switch {
	case p == model.SecretsDir+"/"+name && authz.ValidSecretName(name) && name != "." && name != "..":
	case strings.HasPrefix(p, "/tmp/"):
	case managed && strings.HasPrefix(p, knollHome+"/"):
	default:
		where := "/tmp"
		if managed {
			where += " or " + knollHome
		}
		return "", badRequest("path must be in %s, or %s/<name>", where, model.SecretsDir)
	}
	if strings.HasPrefix(name, ".knoll-secret-") || dir == "" {
		return "", badRequest("path %s is not a valid file name", p)
	}
	return p, nil
}

// trimNewline drops one final new line: a copied or typed value must not
// press Enter.
func trimNewline(v []byte) []byte {
	v = bytes.TrimSuffix(v, []byte("\n"))
	return bytes.TrimSuffix(v, []byte("\r"))
}

func (r *Runner) writeSecretFile(ctx context.Context, be backend.Backend, rec store.Record, file string, value []byte, deleteAfter int, out *model.SecretUseResult) error {
	user, err := secretsUser(ctx, be, rec)
	if err != nil {
		return err
	}
	run := ""
	if path.Dir(file) == model.SecretsDir {
		run = "run"
	}
	var stdout bytes.Buffer
	err = rootExec(ctx, be, rec.ContainerID, bytes.NewReader(value), &stdout, secretUseWrite, file, user, run, strconv.Itoa(deleteAfter))
	var ee *exitError
	switch {
	case errors.As(err, &ee) && ee.code == 3:
		return conflict("the folder %s does not exist in the den", path.Dir(file))
	case errors.As(err, &ee) && ee.code == 4:
		return conflict("this den has no memory file system at /run/knoll. Write the secret to /tmp, or make the den again.")
	case errors.As(err, &ee) && ee.code == 5:
		return conflict("%s is a folder", file)
	case err != nil:
		return errorf(model.ErrInternal, "write the secret file: %s", err)
	}
	out.Mode, out.Owner = "0600", user
	if deleteAfter > 0 {
		t := time.Now().UTC().Add(time.Duration(deleteAfter) * time.Second).Truncate(time.Second)
		out.DeleteAt = &t
		// The in-den timer dies with the den: the node deletes the file at a stop, start or node start.
		pending := store.SecretFile{DenID: rec.ID, Path: file, Inode: strings.TrimSpace(stdout.String()), DeleteAt: t}
		if err := r.store.PutSecretFile(ctx, pending); err != nil {
			r.log.Warn("record a secret file delete", "den", rec.ID, "path", file, "err", err)
		}
	}
	return nil
}

func (r *Runner) secretToClipboard(ctx context.Context, be backend.Backend, rec store.Record, value []byte, clearAfter int, out *model.SecretUseResult) error {
	res, err := be.Exec(ctx, rec.ContainerID, backend.ExecOptions{
		Cmd:   []string{"/bin/sh", "-c", secretUseClipboard, "knoll-secret", strconv.Itoa(clearAfter)},
		User:  r.displayUser(rec),
		Env:   map[string]string{"DISPLAY": ":1"},
		Stdin: bytes.NewReader(value), Timeout: secretExecTimeout,
	})
	switch {
	case err != nil:
		return err
	case res.TimedOut:
		return errorf(model.ErrUnavailable, "setting the den clipboard timed out")
	case res.ExitCode == 3:
		return conflict("this den has no xclip. Install xclip in the den, or write the secret to a file.")
	case res.ExitCode != 0:
		return errorf(model.ErrInternal, "setting the den clipboard failed (exit %d)", res.ExitCode)
	}
	if clearAfter > 0 {
		t := time.Now().UTC().Add(time.Duration(clearAfter) * time.Second).Truncate(time.Second)
		out.ClearAt = &t
	}
	return nil
}

// typeSecret types the value with fixed typing. The caller has the lock of
// lockInput. Errors never quote a program in the den, which can name a key of
// the value.
func (r *Runner) typeSecret(ctx context.Context, id string, value []byte, out *model.SecretUseResult) error {
	if len(value) == 0 {
		return conflict("the secret is empty")
	}
	const tooLong = "the secret is too long to type. Use the clipboard or a file."
	req := model.InputRequest{Action: model.InputType, Text: string(value), Typing: &model.TypingOptions{Mode: model.TypingFixed}}
	if _, err := req.ResolveTyping(); err != nil { // the options are correct, so it is the time
		return conflict(tooLong)
	}
	res, err := r.input(ctx, id, req, true)
	out.Keys = res.Keys
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("the typing stopped, and the app can have a part of the secret: %w", ctx.Err())
	}
	var e *Error
	if errors.As(err, &e) && e.tooLong {
		return conflict(tooLong)
	}
	switch Code(err) {
	case model.ErrBadRequest:
		return conflict("the secret has characters that cannot be typed. Use the clipboard or a file.")
	case model.ErrConflict, model.ErrNotFound:
		return err
	}
	return errorf(Code(err), "typing the secret failed")
}

// sweepSecretFiles handles the pending secret file deletes of a running
// den. all deletes every file (before a stop). Else due files go now, and
// the other files get a new in-den timer (after a start or a node start).
func (r *Runner) sweepSecretFiles(ctx context.Context, be backend.Backend, rec store.Record, all bool) {
	files, err := r.store.SecretFiles(ctx, rec.ID)
	if err != nil || len(files) == 0 || rec.ContainerID == "" {
		return
	}
	now := time.Now()
	for _, f := range files {
		wait := 0
		if !all && f.DeleteAt.After(now) {
			wait = max(1, int(f.DeleteAt.Sub(now).Round(time.Second)/time.Second))
		}
		if err := rootExec(ctx, be, rec.ContainerID, nil, nil, secretUseSweep, f.Path, f.Inode, strconv.Itoa(wait)); err != nil {
			r.log.Warn("delete a secret file", "den", rec.ID, "path", f.Path, "err", err)
			if ctx.Err() != nil {
				return // the other files stay in the list too
			}
			continue
		}
		if wait == 0 {
			if err := r.store.DeleteSecretFile(ctx, rec.ID, f.Path); err != nil {
				r.log.Warn("forget a secret file delete", "den", rec.ID, "path", f.Path, "err", err)
			}
			r.log.Info("secret file deleted", "den", rec.ID, "path", f.Path)
		}
	}
}

// scheduleSecretSweep sweeps the running dens of recs after a node or
// engine start. Stopped dens wait for their next start.
func (r *Runner) scheduleSecretSweep(be backend.Backend, recs []store.Record) {
	for _, rec := range recs {
		if rec.State == model.StateRunning && rec.ContainerID != "" {
			r.sweepSecretsSoon(be, rec)
		}
	}
}

// sweepSecretsSoon deletes the due secret files of a den in the background. A stop or a delete ends this, but it can fail
// or go away: then the work starts again after it.
func (r *Runner) sweepSecretsSoon(be backend.Backend, rec store.Record) {
	done, ok := r.track()
	if !ok {
		return
	}
	go func() {
		defer done()
		for r.sweepSecretsOnce(be, rec) {
		}
	}()
}

// sweepSecretsOnce reports whether a stop or a delete ended it.
func (r *Runner) sweepSecretsOnce(be backend.Backend, rec store.Record) (ended bool) {
	if files, err := r.store.SecretFiles(r.ctx, rec.ID); err != nil || len(files) == 0 {
		return false // most dens: no reason to hold up a delete or a move
	}
	unlock, err := r.lockQuiet(r.ctx, rec.ID)
	if err != nil {
		return false
	}
	defer unlock()
	ctx, cancel := r.whileAnswers(r.ctx, be)
	defer cancel()
	ctx, end := r.denLock(rec.ID).untilStop(ctx)
	defer end()
	r.sweepSecretFiles(ctx, be, rec, false)
	return endedBy(ctx) != nil
}
