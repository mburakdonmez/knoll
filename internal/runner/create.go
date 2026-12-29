package runner

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/images"
	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

const (
	defaultWidth  = 1280
	defaultHeight = 800

	envVNCPassword = "KNOLL_VNC_PASSWORD"
	envDisplay     = "KNOLL_DISPLAY"

	vncPort     = 5900
	desktopShm  = 1 << 30
	minMemoryMB = 64
	maxLabelLen = 256
	maxLabels   = 64
	maxEnvVars  = 256
	knollUser   = "knoll"
	knollHome   = "/home/knoll"
)

// How long a den has to become ready. Tests make them shorter.
var (
	readyDesktop = 3 * time.Minute
	readyShell   = time.Minute
)

// keepAlive idles a custom shell image so exec and terminals work.
const keepAlive = `trap 'exit 0' TERM INT; while :; do sleep 3600 & wait $!; done`

// validated is a create request after validation and defaulting.
type validated struct {
	rec   store.Record
	image string
}

func (r *Runner) validateCreate(ctx context.Context, req model.CreateDenRequest, info backend.EngineInfo, isolation string) (validated, error) {
	var v validated
	if req.Kind != model.KindDesktop && req.Kind != model.KindShell {
		return v, badRequest("kind must be %q or %q (got %q)", model.KindDesktop, model.KindShell, req.Kind)
	}
	if info.OS != "" && info.OS != "linux" {
		return v, badRequest("the runtime runs %s containers; dens need Linux containers", info.OS)
	}
	if req.Name != "" && !model.ValidDenName(req.Name) {
		return v, badRequest("name must match [a-z0-9-]{1,40} (got %q)", req.Name)
	}
	rt, err := selectIsolation(req.Isolation, isolation, info)
	if err != nil {
		return v, err
	}
	res, err := validateResources(req.Kind, req.Resources, info)
	if err != nil {
		return v, err
	}
	if err := validateEnv(req.Env); err != nil {
		return v, err
	}
	if err := validateLabels(req.Labels); err != nil {
		return v, err
	}
	image, managed := req.Image, false
	if image == "" {
		image, managed = images.Tag(string(req.Kind)), true
	} else if err := validateImageRef(image); err != nil {
		return v, err
	}
	var display *model.Display
	if req.Kind == model.KindDesktop {
		display = &model.Display{Width: defaultWidth, Height: defaultHeight}
		if req.Display != nil {
			if err := validateDisplay(*req.Display); err != nil {
				return v, err
			}
			display = &model.Display{Width: req.Display.Width, Height: req.Display.Height}
		}
	}
	v.image = image
	v.rec = store.Record{
		Den: model.Den{
			ID: newID(), Name: req.Name, NodeID: r.nodeID, Kind: req.Kind, Isolation: rt, Image: image,
			State: model.StateCreating, Resources: res, Display: display,
			CreatedAt: time.Now().UTC(), Labels: req.Labels, DeleteOnStop: req.DeleteOnStop,
		},
		Env:     req.Env,
		Managed: managed,
	}
	if len(v.rec.Labels) == 0 {
		v.rec.Labels = nil
	}
	if req.Kind == model.KindDesktop {
		v.rec.VNCPassword = newVNCPassword()
	}
	return v, nil
}

// validateResources fills zero fields with the kind default and checks the
// result against the engine capacity.
func validateResources(kind model.DenKind, res model.Resources, info backend.EngineInfo) (model.Resources, error) {
	if res.CPUs < 0 || res.MemoryMB < 0 {
		return res, badRequest("resources must not be negative")
	}
	def := defaultResources(kind, engineCapacity(info))
	if res.CPUs == 0 {
		res.CPUs = def.CPUs
	}
	if res.MemoryMB == 0 {
		res.MemoryMB = def.MemoryMB
	}
	if info.NCPU > 0 && res.CPUs > float64(info.NCPU) {
		return res, badRequest("cpus %g is more than the %d CPUs of this node", res.CPUs, info.NCPU)
	}
	if res.CPUs < 0.01 {
		return res, badRequest("cpus must be at least 0.01")
	}
	if res.MemoryMB < minMemoryMB {
		return res, badRequest("memory_mb must be at least %d", minMemoryMB)
	}
	if info.MemoryBytes > 0 && int64(res.MemoryMB)<<20 > info.MemoryBytes {
		return res, badRequest("memory_mb %d is more than the %d MB of this node", res.MemoryMB, info.MemoryBytes>>20)
	}
	return res, nil
}

func validateEnv(env map[string]string) error {
	if len(env) > maxEnvVars {
		return badRequest("at most %d environment variables", maxEnvVars)
	}
	for k, v := range env {
		if !envKeyRE.MatchString(k) {
			return badRequest("invalid environment variable name %q", k)
		}
		if strings.HasPrefix(k, "KNOLL_") {
			return badRequest("environment variable %s is reserved (KNOLL_ prefix)", k)
		}
		if strings.ContainsRune(v, 0) {
			return badRequest("environment variable %s contains a NUL byte", k)
		}
	}
	return nil
}

func validateLabels(labels map[string]string) error {
	if len(labels) > maxLabels {
		return badRequest("at most %d labels", maxLabels)
	}
	for k, v := range labels {
		if k == "" || len(k) > maxLabelLen || len(v) > maxLabelLen {
			return badRequest("label keys must be 1-%d bytes and values at most %d bytes", maxLabelLen, maxLabelLen)
		}
		if strings.HasPrefix(k, "knoll.") {
			return badRequest("label %s is reserved (knoll. prefix)", k)
		}
	}
	return nil
}

func validateImageRef(image string) error {
	if strings.ContainsAny(image, " \t\n") || len(image) > 512 {
		return badRequest("invalid image reference %q", image)
	}
	return nil
}

func validateDisplay(d model.Display) error {
	if d.Width < 640 || d.Width > 7680 || d.Height < 480 || d.Height > 4320 {
		return badRequest("display must be between 640x480 and 7680x4320 (got %dx%d)", d.Width, d.Height)
	}
	return nil
}

// uniqueName generates an unused "<adjective>-<animal>" name.
func (r *Runner) uniqueName(ctx context.Context) (string, error) {
	for i := range 50 {
		name := generateName()
		if i >= 20 {
			name += "-" + randomHex(2)
		}
		taken, err := r.store.NameExists(ctx, name)
		if err != nil {
			return "", err
		}
		if !taken {
			return name, nil
		}
	}
	return "", errorf(model.ErrInternal, "could not find a free den name")
}

// Create stores the den in state "creating" and provisions it in the background
// on the requested engine. An outdated knoll image starts from its newest older tag;
// a missing one fails with 409 image_missing.
func (r *Runner) Create(ctx context.Context, req model.CreateDenRequest) (model.Den, error) {
	if err := validateSecretRefs(req.Secrets); err != nil {
		return model.Den{}, err
	}
	grant, user, err := secretsScope(ctx, req.Secrets)
	if err != nil {
		return model.Den{}, err
	}
	engine, be, info, err := r.engineBackend(ctx, req.Engine)
	if err != nil {
		return model.Den{}, err
	}
	v, err := r.validateCreate(ctx, req, info, r.isolationDefault(engine))
	if err != nil {
		return model.Den{}, err
	}
	if len(req.Secrets) > 0 {
		v.rec.Secrets = append([]model.SecretRef(nil), req.Secrets...)
		v.rec.SecretsGrant, v.rec.SecretsBy = grant, user
	}
	if v.rec.Managed {
		state, imgs, err := engineState(ctx, be, v.rec.Kind)
		if err != nil {
			return model.Den{}, err
		}
		switch state {
		case model.ImageReady:
		case model.ImageOutdated:
			// Only older versions are there: start from the newest of them.
			v.image = newestOld(imgs, v.rec.Kind)
			v.rec.Image = v.image
		default:
			st, _ := r.imageStatus(ctx, engine, info.Identity, be, v.rec.Kind)
			return model.Den{}, imageMissing(engine, v.rec.Kind,
				"The %s image is not ready on the %s runtime (%s). Prepare it first: knoll image prepare %s",
				v.rec.Kind, engineName(engine), st, v.rec.Kind)
		}
	}
	if v.rec.Name == "" {
		if v.rec.Name, err = r.uniqueName(ctx); err != nil {
			return model.Den{}, err
		}
	}
	v.rec.Engine, v.rec.HomeEngine = engine, homeNone
	setLink(ctx, &v.rec)
	pctx, cancel := context.WithCancel(r.ctx)
	op := &createOp{cancel: cancel, done: make(chan struct{})}
	ended := func() {
		cancel()
		r.mu.Lock()
		delete(r.creating, v.rec.ID)
		r.mu.Unlock()
		close(op.done)
	}
	r.mu.Lock()
	r.creating[v.rec.ID] = op // before the insert: each delete that sees the record ends the creation
	r.mu.Unlock()
	if err := r.cfg.LinkGate.Insert(v.rec.LinkID, func() error { return r.store.Insert(ctx, v.rec) }); err != nil {
		ended()
		if errors.Is(err, store.ErrNameTaken) {
			return model.Den{}, conflict("a den named %q exists on this node", v.rec.Name)
		}
		return model.Den{}, err
	}
	if err := r.act.Register(v.rec.ID, v.rec.Name, v.rec.LinkID, req.Activity); err != nil {
		r.log.Warn("cannot make the activity log of a den", "den", v.rec.ID, "err", err)
	}
	v.rec.Activity = r.act.Mode(v.rec.ID)
	r.touch(v.rec.ID)
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer ended()
		r.provision(pctx, be, v.rec)
	}()
	r.log.Info("creating den", "den", v.rec.ID, "name", v.rec.Name, "kind", v.rec.Kind, "engine", engine, "isolation", v.rec.Isolation, "image", v.rec.Image)
	return v.rec.Den, nil
}

// creationSaved is for tests: a creation saved the state of its den and did not end yet.
var creationSaved = func(context.Context, string) {}

// provision makes a den. The state is its last write to the store: from then on, a den list and a sweep change the den.
func (r *Runner) provision(ctx context.Context, be backend.Backend, rec store.Record) {
	start := time.Now()
	err := r.provisionSteps(ctx, be, &rec)
	if ctx.Err() != nil {
		// Deleted, or the runner is closing; the next start reconciles.
		return
	}
	var unsure error // the engine of the den did not say what happened to the container
	switch {
	case err == nil || rec.ContainerID == "":
	case isSilent(err):
		unsure = err
	case errors.Is(err, backend.ErrNotFound):
		unsure = r.provenGone(ctx, be, rec)
	}
	if unsure != nil {
		// That engine gives the state of the container later.
		r.log.Warn("den creation not checked to its end", "den", rec.ID, "name", rec.Name, "err", unsure)
		if serr := r.store.SetState(r.ctx, rec.ID, model.StateStopped, ""); serr != nil {
			r.log.Error("store den state", "den", rec.ID, "err", serr)
		}
		r.logProvision(rec, unsure, "")
		return
	}
	if err != nil {
		r.log.Warn("den creation failed", "den", rec.ID, "name", rec.Name, "err", err)
		unlock := r.lock(rec.ID) // no sweep deletes a temporary den before the end
		defer unlock()
		if serr := r.store.SetState(r.ctx, rec.ID, model.StateError, err.Error()); serr != nil {
			r.log.Error("store den error", "den", rec.ID, "err", serr)
		}
		creationSaved(ctx, rec.ID)
		r.logProvision(rec, err, "")
		if rec.DeleteOnStop {
			// It never ran: delete it. Get tells why for goneKeep.
			_, _ = r.deleteStopped(r.ctx, be, rec, "its creation failed: "+err.Error(), true)
		}
		return
	}
	if err := r.store.SetState(r.ctx, rec.ID, model.StateRunning, ""); err != nil {
		r.log.Error("store den state", "den", rec.ID, "err", err)
		return
	}
	creationSaved(ctx, rec.ID)
	r.log.Info("den running", "den", rec.ID, "name", rec.Name, "took", time.Since(start).Round(time.Millisecond))
	r.logProvision(rec, nil, time.Since(start).Round(time.Second).String())
}

func (r *Runner) provisionSteps(ctx context.Context, be backend.Backend, rec *store.Record) error {
	ok, err := be.ImageExists(ctx, rec.Image)
	if err != nil {
		return err
	}
	if !ok {
		if rec.Managed {
			return fmt.Errorf("the image %s was removed from the %s runtime; prepare it again", rec.Image, engineName(rec.Engine))
		}
		r.log.Info("pulling image", "den", rec.ID, "image", rec.Image)
		if err := r.pullImage(ctx, be, rec.ID, rec.Image); err != nil {
			return fmt.Errorf("pull %s: %w", rec.Image, err)
		}
	}
	if err := r.createContainer(ctx, be, rec, r.containerSpec(*rec)); err != nil {
		return err
	}
	if err := r.firstStart(ctx, be, *rec); err != nil {
		return err
	}
	if err := r.waitReady(ctx, be, *rec); err != nil {
		return err
	}
	if !rec.Managed && hasKnollUser(ctx, be, rec.ContainerID) {
		rec.Managed = true
		return r.store.SetCreated(ctx, *rec)
	}
	return nil
}

// firstStart starts the container of a new den with the secrets that the den has now. A change of them waits for the
// injection (SetSecrets takes the lock), and then it counts for the next start.
func (r *Runner) firstStart(ctx context.Context, be backend.Backend, rec store.Record) error {
	unlock, err := r.lockQuiet(ctx, rec.ID)
	if err != nil {
		return err
	}
	defer unlock()
	now, err := r.store.Get(ctx, rec.ID)
	if err != nil {
		return err
	}
	rec.Secrets, rec.SecretsGrant, rec.SecretsBy = now.Secrets, now.SecretsGrant, now.SecretsBy
	err = r.startWithSecrets(ctx, be, rec, func() error {
		if err := be.Start(ctx, rec.ContainerID); err != nil {
			return fmt.Errorf("start container: %w", err)
		}
		return nil
	})
	var ie *injectError
	if errors.Is(err, backend.ErrUnavailable) || errors.As(err, &ie) && !didNotStart(err) {
		r.reinjectSoon(be, rec) // no answer: the container can run without its secrets
	}
	return err
}

// hasKnollUser reports whether a custom image follows the image contract
// (user knoll), so exec and terminals default to that user.
func hasKnollUser(ctx context.Context, be backend.Backend, containerID string) bool {
	res, err := be.Exec(ctx, containerID, backend.ExecOptions{Cmd: []string{"id", "-u", knollUser}, User: "0", Timeout: 10 * time.Second})
	return err == nil && res.ExitCode == 0
}

func (r *Runner) containerSpec(rec store.Record) backend.Spec {
	env := map[string]string{}
	for k, v := range rec.Env {
		env[k] = v
	}
	// A container inherits the labels of its image. An empty value hides each knoll.* label of a custom or
	// imported image that marks an encoder, a gVisor check, a clone or a link. knoll.image stays (adopt reads it).
	labels := map[string]string{}
	for _, k := range imageLabelsCleared {
		labels[k] = ""
	}
	for k, v := range rec.Labels {
		labels[k] = v
	}
	labels[backend.LabelManaged] = "true"
	labels[backend.LabelDen] = rec.ID
	labels[backend.LabelNode] = r.nodeID
	labels[backend.LabelKind] = string(rec.Kind)
	labels[backend.LabelName] = rec.Name
	if rec.DeleteOnStop {
		labels[backend.LabelDeleteOnStop] = "true"
	}
	spec := backend.Spec{
		Name:        "knoll-" + rec.ID,
		Hostname:    hostname(rec.Name),
		Image:       cmp.Or(rec.ContainerImage, rec.Image),
		Env:         env,
		Labels:      labels,
		Runtime:     rec.Isolation,
		CPUs:        rec.Resources.CPUs,
		MemoryBytes: int64(rec.Resources.MemoryMB) << 20,
		Tmpfs:       map[string]string{secretsTmpfs: secretsTmpfsOpts},
		NoRestart:   rec.DeleteOnStop,
	}
	if rec.Kind == model.KindDesktop {
		env[envVNCPassword] = rec.VNCPassword
		env[envDisplay] = fmt.Sprintf("%dx%d", rec.Display.Width, rec.Display.Height)
		spec.ShmSizeBytes = desktopShm
		spec.LoopbackPorts = []int{vncPort, soundPort}
	} else if !rec.Managed {
		spec.Init = true
		spec.Entrypoint = []string{"/bin/sh", "-c", keepAlive}
		spec.Cmd = []string{}
	}
	if rec.Managed {
		// Under gVisor root file system changes do not survive a stop; the home volume does.
		spec.Volumes = []backend.Volume{{Name: "knoll-" + rec.ID + "-home", Target: knollHome}}
	}
	return spec
}

// imageLabelsCleared are the knoll.* labels that a den container never takes from its image.
var imageLabelsCleared = []string{backend.LabelLink, backend.LabelDeleteOnStop, labelRecorder, labelRecording,
	labelGVisorCheck, labelClone, labelCloneFromName, labelCloneAutoName}

// waitReady waits until the den answers. An error is silent when the engine does not answer: the den can be ready.
func (r *Runner) waitReady(ctx context.Context, be backend.Backend, rec store.Record) error {
	err := r.untilReady(ctx, be, rec)
	if err != nil && ctx.Err() == nil {
		if _, ierr := ask(ctx, callWait, be.Info); isSilent(ierr) {
			return ierr
		}
	}
	return err
}

// untilReady waits for the answer of the den: desktop = the VNC port sends an
// RFB banner, shell = exec "true" succeeds.
func (r *Runner) untilReady(ctx context.Context, be backend.Backend, rec store.Record) error {
	timeout := readyShell
	if rec.Kind == model.KindDesktop {
		timeout = readyDesktop
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var lastErr error
	for {
		c, err := be.Inspect(ctx, rec.ContainerID)
		if err != nil {
			return fmt.Errorf("inspect container: %w", err)
		}
		if !c.Running {
			return &notStartedError{fmt.Errorf("container exited (code %d)%s", c.ExitCode, r.logTail(be, rec.ContainerID))}
		}
		if rec.Kind == model.KindDesktop {
			lastErr = probeRFB(ctx, be, rec.ContainerID)
		} else {
			lastErr = probeExec(ctx, be, rec)
		}
		if lastErr == nil {
			if rec.Kind == model.KindDesktop && rec.Managed {
				waitSession(ctx, be, rec)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return &notStartedError{fmt.Errorf("not ready after %s: %v%s", timeout, lastErr, r.logTail(be, rec.ContainerID))}
			}
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func probeRFB(ctx context.Context, be backend.Backend, containerID string) error {
	conn, err := be.Dial(ctx, containerID, vncPort)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	banner := make([]byte, 12)
	if _, err := io.ReadFull(conn, banner); err != nil {
		return fmt.Errorf("read VNC banner: %w", err)
	}
	if !bytes.HasPrefix(banner, []byte("RFB ")) {
		return fmt.Errorf("unexpected VNC banner %q", banner)
	}
	return nil
}

func probeExec(ctx context.Context, be backend.Backend, rec store.Record) error {
	res, err := be.Exec(ctx, rec.ContainerID, backend.ExecOptions{Cmd: []string{"true"}, Timeout: 10 * time.Second})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("exec true: exit %d", res.ExitCode)
	}
	return nil
}

// waitSession gives the XFCE session up to 30 s to draw the desktop, so the
// first screenshot is not black. It never fails the den.
func waitSession(ctx context.Context, be backend.Backend, rec store.Record) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		res, err := be.Exec(ctx, rec.ContainerID, backend.ExecOptions{
			Cmd: []string{"pgrep", "-u", knollUser, "-x", "xfdesktop"}, Timeout: 5 * time.Second,
		})
		if err == nil && res.ExitCode == 0 {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// logTail returns the last container log lines for error messages.
func (r *Runner) logTail(be backend.Backend, containerID string) string {
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	rc, err := be.Logs(ctx, containerID, 10)
	if err != nil {
		return ""
	}
	defer rc.Close()
	var lines []string
	sc := bufio.NewScanner(io.LimitReader(rc, 8<<10))
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "; last log lines: " + strings.Join(lines, " | ")
}
