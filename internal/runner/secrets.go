package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// SecretResolver gets the values of the team secrets of a den from the
// relay that granted them. The server implements it.
type SecretResolver interface {
	// ResolveSecrets asks the relay of linkID for the values of a den start.
	ResolveSecrets(ctx context.Context, linkID string, req model.SecretResolveRequest) (model.SecretResolveResponse, error)
	// UseSecret asks the relay of linkID for the value of one secret use in a running den.
	UseSecret(ctx context.Context, linkID string, req model.SecretUseResolveRequest) (model.SecretUseResolveResponse, error)
}

const (
	// secretsTmpfs is the memory file system of new dens that holds the secrets.
	secretsTmpfs     = "/run/knoll"
	secretsTmpfsOpts = "rw,nosuid,nodev,noexec,size=16m,mode=0755"

	msgSecretsLocal   = "Secrets come from a team on a relay. This den is local."
	msgSecretsNoGrant = "The relay sent no secrets grant. The relay needs Knoll 0.2.4 or later."
	msgNotInjected    = "secrets were not injected: "

	secretExecTimeout = 30 * time.Second
)

// Times of a re-injection. Tests shorten them.
var (
	reinjectFor   = 5 * time.Minute  // for all attempts
	reinjectLast  = 30 * time.Second // the last attempt has at least this time
	reinjectPause = 2 * time.Second  // after the first attempt
)

var secretEnvRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

type secretsGrantKey struct{}

type secretsGrant struct{ grant, user string }

// WithSecretsGrant carries the relay grant (X-Knoll-Secrets-Grant) and the
// relay user (X-Knoll-User) of a link-scoped request. The Node API sets it
// only on link-scoped requests.
func WithSecretsGrant(ctx context.Context, grant, user string) context.Context {
	return context.WithValue(ctx, secretsGrantKey{}, secretsGrant{grant: grant, user: user})
}

// secretsScope checks that ctx may attach refs and returns the grant and
// the user. Secrets need a link scope and a grant of the relay.
func secretsScope(ctx context.Context, refs []model.SecretRef) (grant, user string, err error) {
	if len(refs) == 0 {
		return "", "", nil
	}
	if link, ok := LinkFromContext(ctx); !ok || link == "" {
		return "", "", badRequest(msgSecretsLocal)
	}
	g, _ := ctx.Value(secretsGrantKey{}).(secretsGrant)
	if g.grant == "" {
		return "", "", badRequest(msgSecretsNoGrant)
	}
	return g.grant, g.user, nil
}

// validateSecretRefs checks refs like the relay does.
func validateSecretRefs(refs []model.SecretRef) error {
	if len(refs) > model.SecretMaxRefs {
		return badRequest("a den takes at most %d secrets (got %d)", model.SecretMaxRefs, len(refs))
	}
	envs, files := map[string]bool{}, map[string]bool{}
	for _, ref := range refs {
		if !authz.ValidSecretName(ref.Secret) {
			return badRequest("invalid secret name %q", ref.Secret)
		}
		if ref.Version < 0 {
			return badRequest("secret %s: the version must be 0 or more", ref.Secret)
		}
		if (ref.Env == "") == (ref.File == "") {
			return badRequest("secret %s: set exactly one of env or file", ref.Secret)
		}
		if ref.Env != "" {
			if !secretEnvRe.MatchString(ref.Env) || strings.HasPrefix(ref.Env, "KNOLL_") {
				return badRequest("secret %s: %q is not a valid variable name (KNOLL_ names are reserved)", ref.Secret, ref.Env)
			}
			if envs[ref.Env] {
				return badRequest("the variable %s is in the list two times", ref.Env)
			}
			envs[ref.Env] = true
		} else {
			if !authz.ValidSecretName(ref.File) || ref.File == "." || ref.File == ".." {
				return badRequest("secret %s: %q is not a valid file name", ref.Secret, ref.File)
			}
			if files[ref.File] {
				return badRequest("the file %s is in the list two times", ref.File)
			}
			files[ref.File] = true
		}
	}
	return nil
}

// SetSecrets is PUT /api/v1/dens/{id}/secrets: it replaces the attached
// secrets. They apply on the next start. An empty list detaches them all. A den elsewhere allows only a detach.
func (r *Runner) SetSecrets(ctx context.Context, id string, req model.DenSecretsRequest) (model.Den, error) {
	if _, err := r.saved(ctx, id); err != nil {
		return model.Den{}, err
	}
	if err := validateSecretRefs(req.Secrets); err != nil {
		return model.Den{}, err
	}
	grant, user, err := secretsScope(ctx, req.Secrets)
	if err != nil {
		return model.Den{}, err
	}
	unlock, err := r.lockFor(ctx, id)
	if err != nil {
		return model.Den{}, err
	}
	defer unlock()
	rec, err := r.get(ctx, id)
	if err != nil {
		return model.Den{}, err
	}
	attaches := slices.ContainsFunc(req.Secrets, func(ref model.SecretRef) bool { return !slices.Contains(rec.Secrets, ref) })
	if rec.EngineOther && attaches {
		return model.Den{}, engineOther(rec)
	}
	if len(req.Secrets) == 0 {
		rec.Secrets, rec.SecretsGrant, rec.SecretsBy = nil, "", ""
	} else {
		rec.Secrets = append([]model.SecretRef(nil), req.Secrets...)
		rec.SecretsGrant, rec.SecretsBy = grant, user
	}
	if err := r.store.SetSecrets(ctx, id, rec.Secrets, rec.SecretsGrant, rec.SecretsBy); err != nil {
		return model.Den{}, err
	}
	r.log.Info("den secrets changed", "den", rec.ID, "secrets", len(rec.Secrets))
	return rec.Den, nil
}

// resolveSecrets asks the relay for the values of rec. It returns nil when
// rec has no secrets. The caller must call wipeSecrets on the result.
func (r *Runner) resolveSecrets(ctx context.Context, rec store.Record) ([]model.ResolvedSecret, error) {
	if len(rec.Secrets) == 0 {
		return nil, nil
	}
	if rec.LinkID == "" || rec.SecretsGrant == "" {
		return nil, errors.New("secrets: the den has no relay grant; attach the secrets again")
	}
	if r.cfg.Secrets == nil {
		return nil, errors.New("secrets: this node cannot get secrets from a relay")
	}
	resp, err := r.cfg.Secrets.ResolveSecrets(ctx, rec.LinkID, model.SecretResolveRequest{DenID: rec.ID, Grant: rec.SecretsGrant})
	if err != nil {
		wipeSecrets(resp.Secrets)
		return nil, fmt.Errorf("secrets: %w", err)
	}
	if err := validateResolved(resp.Secrets); err != nil {
		wipeSecrets(resp.Secrets)
		return nil, err
	}
	return resp.Secrets, nil
}

// validateResolved checks the targets the relay sent: they become paths
// and shell variable names.
func validateResolved(vals []model.ResolvedSecret) error {
	refs := make([]model.SecretRef, len(vals))
	for i, v := range vals {
		refs[i] = v.Ref
		if v.Ref.Env != "" && bytes.IndexByte(v.Value, 0) >= 0 {
			return fmt.Errorf("secrets: secret %s has a NUL byte and cannot be a variable", v.Ref.Secret)
		}
	}
	if err := validateSecretRefs(refs); err != nil {
		return fmt.Errorf("secrets: the relay sent an invalid target: %w", err)
	}
	return nil
}

// wipeSecrets zeros the values.
func wipeSecrets(vals []model.ResolvedSecret) {
	for i := range vals {
		clear(vals[i].Value)
	}
}

// The injection scripts. Values never appear on argv: only paths and the
// user. Each runs as root with sh -c.
const (
	// secretsSetup clears old files and prints the secrets dir and env file.
	// Old dens without the tmpfs use /dev/shm and symlinks.
	secretsSetup = `set -e
tmpfs=
while read -r _ m t _; do
  if [ "$m" = /run/knoll ] && [ "$t" = tmpfs ]; then tmpfs=1; fi
done < /proc/mounts
mkdir -p /run/knoll
if [ -n "$tmpfs" ]; then
  d=/run/knoll/secrets e=/run/knoll/secrets.env m=/run/knoll/.secrets-injected
  if [ -L "$d" ]; then rm -f "$d"; fi
  if [ -L "$e" ]; then rm -f "$e"; fi
else
  d=/dev/shm/knoll-secrets e=/dev/shm/knoll-secrets.env m=/dev/shm/knoll-secrets.injected
  rm -rf /run/knoll/secrets /run/knoll/secrets.env
  ln -s "$d" /run/knoll/secrets
  ln -s "$e" /run/knoll/secrets.env
fi
rm -rf "$d" "$e" "$m"
mkdir -m 0700 "$d"
printf '%s\n%s\n%s\n' "$d" "$e" "$m"`
	// secretsWrite writes stdin to $1 as user $2, mode 0400 (temp + mv).
	secretsWrite = `set -e
umask 077
t="${1%/*}/.knoll-tmp-$$"
cat > "$t"
chown "$2" "$t"
chmod 0400 "$t"
mv -f "$t" "$1"`
	// secretsFinish closes the dir ($1) for user $2, writes the shell hooks
	// and the marker ($3).
	secretsFinish = `set -e
chown "$2" "$1"
chmod 0500 "$1"
mkdir -p /etc/profile.d
printf '%s\n' '[ -r /run/knoll/secrets.env ] && . /run/knoll/secrets.env' > /etc/profile.d/knoll-secrets.sh
chmod 0644 /etc/profile.d/knoll-secrets.sh
if [ -f /etc/bash.bashrc ] && ! grep -q '# knoll-secrets' /etc/bash.bashrc; then
  printf '%s\n' '[ -r /run/knoll/secrets.env ] && . /run/knoll/secrets.env # knoll-secrets' >> /etc/bash.bashrc
fi
: > "$3"`
	// secretsInjected succeeds when the secrets of this container start are in place.
	secretsInjected = `[ -e /run/knoll/.secrets-injected ] || [ -e /dev/shm/knoll-secrets.injected ]`
)

// injectSecrets writes vals into the running container of rec.
func (r *Runner) injectSecrets(ctx context.Context, be backend.Backend, rec store.Record, vals []model.ResolvedSecret) error {
	if len(vals) == 0 && len(rec.Secrets) == 0 {
		return nil
	}
	user, err := secretsUser(ctx, be, rec)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := rootExec(ctx, be, rec.ContainerID, nil, &out, secretsSetup); err != nil {
		return fmt.Errorf("prepare the secrets folder: %w", err)
	}
	paths := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(paths) != 3 {
		return errors.New("prepare the secrets folder: unexpected answer")
	}
	dir, envFile, marker := paths[0], paths[1], paths[2]
	var env []byte
	defer func() { clear(env) }()
	for _, v := range vals {
		if v.Ref.File != "" {
			if err := rootExec(ctx, be, rec.ContainerID, bytes.NewReader(v.Value), nil, secretsWrite, dir+"/"+v.Ref.File, user); err != nil {
				return fmt.Errorf("write the file of secret %s: %w", v.Ref.Secret, err)
			}
			continue
		}
		env = appendEnvLine(env, v.Ref.Env, v.Value)
	}
	if env != nil {
		if err := rootExec(ctx, be, rec.ContainerID, bytes.NewReader(env), nil, secretsWrite, envFile, user); err != nil {
			return fmt.Errorf("write the secrets env file: %w", err)
		}
	}
	if err := rootExec(ctx, be, rec.ContainerID, nil, nil, secretsFinish, dir, user, marker); err != nil {
		return fmt.Errorf("finish the secrets folder: %w", err)
	}
	return nil
}

// appendEnvLine appends "export NAME='value'" and escapes single quotes. It grows
// buf by hand so that no copy of the value stays behind.
func appendEnvLine(buf []byte, name string, value []byte) []byte {
	need := len(buf) + len("export ='\n") + len(name) + len(value) + 3*bytes.Count(value, []byte("'"))
	if cap(buf) < need {
		grown := make([]byte, len(buf), need*2)
		copy(grown, buf)
		clear(buf)
		buf = grown
	}
	buf = append(buf, "export "...)
	buf = append(buf, name...)
	buf = append(buf, '=', '\'')
	for _, c := range value {
		if c == '\'' {
			buf = append(buf, `'\''`...)
			continue
		}
		buf = append(buf, c)
	}
	return append(buf, '\'', '\n')
}

// secretsUser is the owner of the secret files: knoll on knoll images,
// else the default user of the image.
func secretsUser(ctx context.Context, be backend.Backend, rec store.Record) (string, error) {
	if rec.Managed || hasKnollUser(ctx, be, rec.ContainerID) {
		return knollUser, nil
	}
	var out bytes.Buffer
	res, err := be.Exec(ctx, rec.ContainerID, backend.ExecOptions{Cmd: []string{"id", "-u"}, Stdout: &out, Timeout: secretExecTimeout})
	if err != nil {
		return "", fmt.Errorf("find the user of the image: %w", err)
	}
	uid := strings.TrimSpace(out.String())
	if res.ExitCode != 0 || uid == "" || strings.Trim(uid, "0123456789") != "" {
		return "", errors.New("find the user of the image: id -u failed")
	}
	return uid, nil
}

// rootExec runs script as root with args ($1...). stdin carries the value
// when there is one. Errors carry stderr, which never holds a value.
func rootExec(ctx context.Context, be backend.Backend, id string, stdin *bytes.Reader, stdout *bytes.Buffer, script string, args ...string) error {
	stderr := &capped{max: 512}
	opts := backend.ExecOptions{
		Cmd:     append([]string{"/bin/sh", "-c", script, "knoll-secrets"}, args...),
		User:    "0",
		Stderr:  stderr,
		Timeout: secretExecTimeout,
	}
	if stdin != nil {
		opts.Stdin = stdin
	}
	if stdout != nil {
		opts.Stdout = stdout
	}
	res, err := be.Exec(ctx, id, opts)
	if err != nil {
		return err
	}
	if res.TimedOut {
		return fmt.Errorf("timed out after %s", secretExecTimeout)
	}
	if res.ExitCode != 0 {
		return &exitError{code: res.ExitCode, stderr: strings.TrimSpace(stderr.String())}
	}
	return nil
}

// exitError is a script that exited with a code other than 0.
type exitError struct {
	code   int
	stderr string
}

func (e *exitError) Error() string {
	if e.stderr != "" {
		return fmt.Sprintf("exit %d: %s", e.code, e.stderr)
	}
	return fmt.Sprintf("exit %d", e.code)
}

// secretsInPlace reports whether the running container of rec has its secrets.
func secretsInPlace(ctx context.Context, be backend.Backend, rec store.Record) bool {
	return rootExec(ctx, be, rec.ContainerID, nil, nil, secretsInjected) == nil
}

// startWithSecrets resolves the secrets of rec, starts its container with
// start and injects them. A resolve failure never starts the container.
func (r *Runner) startWithSecrets(ctx context.Context, be backend.Backend, rec store.Record, start func() error) error {
	early, end := r.denLock(rec.ID).untilStop(ctx)
	vals, err := r.resolveSecrets(early, rec)
	if by := endedBy(early); by != nil {
		wipeSecrets(vals)
		err = by
	}
	end()
	if err != nil {
		return err
	}
	return r.startAndInject(ctx, be, rec, vals, start)
}

// startAndInject starts the container of rec with start, injects vals and wipes them. A stop or a delete that waits for
// the lock of the den ends the injection, and the start before it begins. It never ends the start itself.
func (r *Runner) startAndInject(ctx context.Context, be backend.Backend, rec store.Record, vals []model.ResolvedSecret, start func() error) error {
	defer wipeSecrets(vals)
	l := r.denLock(rec.ID)
	if err := l.step("starts its container", start); err != nil {
		return err
	}
	inject, end := l.untilStop(ctx)
	defer end()
	r.sweepSecretFiles(inject, be, rec, false)
	if endedBy(inject) != nil {
		r.sweepSecretsSoon(be, rec) // the stop deletes the files that are left, but it can fail or go away
	}
	if len(rec.Secrets) == 0 {
		return nil
	}
	err := endedBy(inject)
	if err == nil {
		err = r.injectSecrets(inject, be, rec, vals)
	}
	if err != nil {
		if by := endedBy(inject); by != nil {
			err = by
		}
		r.logSecretsInject(rec, err)
		return &injectError{err}
	}
	r.logSecretsInject(rec, nil)
	r.log.Info("secrets injected", "den", rec.ID, "secrets", len(vals))
	return nil
}

// injectError is an injection failure after the container started.
type injectError struct{ err error }

func (e *injectError) Error() string { return msgNotInjected + e.err.Error() }
func (e *injectError) Unwrap() error { return e.err }

// scheduleReinject puts the secrets of running dens back after a node or
// engine restart emptied their tmpfs. A den that has them is left alone. The container of a den in the state error can
// also run, or start late (startContainer).
func (r *Runner) scheduleReinject(be backend.Backend, recs []store.Record) {
	for _, rec := range recs {
		if rec.State == model.StateRunning || rec.State == model.StateError {
			r.reinjectSoon(be, rec)
		}
	}
}

// reinjectSoon puts the secrets of a den back in the background, when its container runs without them. One such injection
// runs for each den: while it does, it starts again.
func (r *Runner) reinjectSoon(be backend.Backend, rec store.Record) {
	if len(rec.Secrets) == 0 || rec.ContainerID == "" {
		return
	}
	l := r.denLock(rec.ID)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.injects {
		select {
		case l.again <- struct{}{}:
		default:
		}
		return
	}
	done, ok := r.track()
	if !ok {
		return
	}
	l.injects = true
	go func() {
		defer done()
		for {
			r.reinject(be, rec.ID)
			l.mu.Lock()
			if len(l.again) == 0 || r.ctx.Err() != nil {
				l.injects = false
				l.mu.Unlock()
				return
			}
			<-l.again
			l.mu.Unlock()
		}
	}()
}

// reinject retries for up to reinjectFor, for example while the link to the relay comes back. The wait for other work on
// the den is not part of this time. A final failure goes in the den error; the den stays running. A new reason
// (denLock.again) gives it the full time again, and the next attempt comes after reinjectPause: calls that fail do not make
// it ask the relay more often.
func (r *Runner) reinject(be backend.Backend, id string) {
	again := r.denLock(id).again
	left := reinjectFor
	for wait := reinjectPause; r.reinjectOnce(be, id, &left); wait = min(wait*2, 30*time.Second) {
		pause := max(0, min(wait, left))
		select {
		case <-r.ctx.Done():
			return
		case <-again:
			left, wait, pause = reinjectFor, reinjectPause, reinjectPause
			select {
			case <-r.ctx.Done():
				return
			case <-time.After(pause):
			}
		case <-time.After(pause):
		}
		left -= pause
	}
}

// reinjectOnce makes one attempt and takes its time from left. It reports whether a later attempt can help. A stop or a
// delete ends the attempt, but it can fail or go away: then a later one puts the secrets back.
func (r *Runner) reinjectOnce(be backend.Backend, id string, left *time.Duration) (again bool) {
	unlock, err := r.lockQuiet(r.ctx, id)
	if err != nil {
		return false
	}
	defer unlock()
	start := time.Now()
	ctx, cancel := context.WithTimeout(r.ctx, max(*left, reinjectLast))
	defer cancel()
	ctx, end := r.denLock(id).untilStop(ctx)
	defer end()
	ctx, endAnswers := r.whileAnswers(ctx, be)
	defer endAnswers()
	err = r.injectMissing(ctx, be, id)
	*left -= time.Since(start)
	switch {
	case err == nil || r.ctx.Err() != nil:
		return false
	case endedBy(ctx) != nil || *left > 0:
		return true
	}
	r.log.Warn("secrets were not injected", "den", id, "err", err)
	if !errors.Is(err, errNotSeen) { // else the secrets can be there
		_ = r.store.SetRunningError(r.ctx, id, msgNotInjected+err.Error())
	}
	return false
}

// errNotSeen: injectMissing does not see that the container runs, but it can run soon.
var errNotSeen = errors.New("Knoll does not see that the container runs")

// injectMissing puts the secrets of den id into its container when it runs without them.
func (r *Runner) injectMissing(ctx context.Context, be backend.Backend, id string) error {
	rec, err := r.store.Get(ctx, id)
	if err != nil || len(rec.Secrets) == 0 || rec.ContainerID == "" {
		return endedBy(ctx)
	}
	if rec.State == model.StateCreating {
		return errNotSeen // the first start had no answer (firstStart), and the creation ends now
	}
	c, err := inspect(ctx, be, rec.ContainerID)
	switch {
	case errors.Is(err, backend.ErrNotFound):
		return endedBy(ctx)
	case err != nil:
		return fmt.Errorf("%w: %w", errNotSeen, err)
	case !c.Running && rec.State == model.StateError && r.denLock(id).startOpen() == nil:
		return errNotSeen // a start call without an answer can still start it, and no list tells it in this state
	case !c.Running:
		return endedBy(ctx)
	}
	if secretsInPlace(ctx, be, rec) {
		return nil
	}
	vals, err := r.resolveSecrets(ctx, rec)
	defer wipeSecrets(vals)
	if err == nil {
		err = r.injectSecrets(ctx, be, rec, vals)
	}
	if err != nil {
		return err
	}
	if strings.HasPrefix(rec.Error, msgNotInjected) {
		_ = r.store.SetRunningError(ctx, id, "")
	}
	r.log.Info("secrets injected again", "den", id, "secrets", len(vals))
	return nil
}

// engineBack puts the secrets back into the dens of an engine that answers again after it was down or another one was
// in use (it may have restarted), and deletes the secret files whose time is over.
func (r *Runner) engineBack(ctx context.Context, engine, identity string, be backend.Backend) {
	recs, err := r.store.List(ctx)
	if err != nil {
		r.log.Warn("list dens for secrets", "engine", engine, "err", err)
		return
	}
	mine := recs[:0]
	for _, rec := range recs {
		if rec.Engine == engine && homeIdentity(rec) == identity {
			mine = append(mine, rec)
		}
	}
	r.scheduleReinject(be, mine)
	r.scheduleSecretSweep(be, mine)
}
