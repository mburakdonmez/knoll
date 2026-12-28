package runner

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// awayErr is the error of a call to an engine that is proven to be away.
func awayErr(text string) error {
	return backend.WithProof(fmt.Errorf("%w: %s", backend.ErrUnavailable, text), backend.ErrAway)
}

// noSocketErr is awayErr for a socket that does not exist.
func noSocketErr() error { return backend.WithProof(backend.ErrUnavailable, backend.ErrNoSocket) }

// fakeBackend is an in-memory engine for runner state tests.
type fakeBackend struct {
	mu         sync.Mutex
	info       backend.EngineInfo
	infoErr    error
	images     map[string]bool
	builds     int
	conts      map[string]*fakeContainer
	volumes    map[string]map[string]string // name -> labels
	seq        int
	startBlock chan struct{} // when set, Start waits for it to close
	stopBlock  chan struct{} // when set, Stop waits for it to close
	calls      []string      // the Start ("start") and Stop ("stop") calls, in order
	stopErr    error         // when set, Stop fails and changes nothing
	inspectErr error         // when set, Inspect fails: the engine does not answer
	onRemove   func()        // when set, runs in each Remove before the container goes
	// Image ops: buildLines are the build output; with imageBlock set, a
	// load or build sends its name to imageWaiting and waits for imageBlock
	// to close or for its context. A blocked load has tagged its image.
	buildLines   []string
	imageBlock   chan struct{}
	imageWaiting chan string
	loads        int
	// loadDelay > 0: a load reads the whole stream, sends "loaded" to
	// imageWaiting, then tags after the delay whatever its context says.
	loadDelay time.Duration
	// A build adds buildMakes (refs, or "sha256:" ids of untagged layers) and buildConts before it blocks, names the
	// layers and the containers in its output, then fails with buildErr when set. The containers go soon after its end.
	buildMakes []string
	children   map[string]string // image id -> the image built on it
	buildConts []backend.Container
	buildErr   error
	untagged   map[string]time.Time // untagged image id -> created
	created    map[string]time.Time // tagged ref -> created (zero when missing)
	// execHook, when set, runs the execs of running containers.
	execHook func(ctx context.Context, opts backend.ExecOptions) (backend.ExecResult, error)
	// ports maps a container port to a local TCP address that Forward dials.
	ports map[int]string
	// udpPorts maps a container UDP port to a local UDP address that
	// ForwardUDP sends to; noUDPRelay makes ForwardUDP fail like an image
	// without perl and python3.
	udpPorts   map[int]string
	noUDPRelay bool
	// streamHook answers Stream; nil: ErrNotFound.
	streamHook func(opts backend.StreamOptions) (backend.Conn, string, error)
	// statsHook, when set, answers Stats of running containers. Without it
	// Stats returns a sample of the time of the call and zero counters.
	statsHook func(id string) (backend.ContainerStats, error)
	lists     int // List calls
	disk      backend.DiskUsage
	// listeners are the entrance listeners that run, by container/proto/port.
	// busyPorts are ports that another program uses in every container.
	listeners map[string]*fakeListener
	busyPorts map[int]bool
	// listenHook, when set, runs at the start of each Listen.
	listenHook func()
	// Files for clone tests: image trees by ref, volume trees by name;
	// container trees live in fakeContainer. imageArch defaults to info.Arch.
	imageFiles map[string]fakeTree
	imageArch  map[string]string
	volFiles   map[string]fakeTree
	commits    []fakeCommit
	// cloneErr fails an op: "commit", "save", "inspect-image", "copy-from", "copy-to".
	cloneErr    map[string]error
	commitBlock chan struct{} // when set, Commit waits for it to close
	// ids gives a tag another image id than "sha256:<tag>"; TagImage sets it.
	ids map[string]string
	// loadHook runs under mu after the load of a SaveImage archive: an
	// engine that reads more names from the archive than the runner checks.
	loadHook func(f *fakeBackend)
	// loadGate runs outside mu when a load starts; the func it returns runs when the load ends.
	loadGate     func() func()
	infos        int // Info calls
	encoderLists int // lists of the encoder containers, see waitStarted
	// newIdentity gives another identity at each Info call, as Podman does.
	newIdentity bool
	// listed, stopped and removed run outside mu at the end of a List, and of a Stop and a Remove that worked.
	listed, stopped, removed func()
	// imagesListed runs outside mu at the end of the next ListImages of a repository, before its caller has the answer.
	imagesListed map[string]func()
	cutRemoval   bool // RemoveImage removes the tag, but its caller gets an error
}

type fakeContainer struct {
	backend.Container
	spec  backend.Spec
	files fakeTree // root file system; paths under a volume target live in the volume
	// restart: the engine restarts the container when its main process ends.
	restart bool
}

// fakeEntry is one entry of a fakeTree.
type fakeEntry struct {
	Data     string
	Mode     int64 // permission bits
	Dir      bool
	Link     string // hard link: the tree key of the target
	UID, GID int
}

// fakeTree maps a path relative to the tree root ("." is the root) to its entry.
type fakeTree map[string]fakeEntry

// fakeCommit is one Commit call.
type fakeCommit struct {
	Container, Ref string
	Changes        []string
	Pause, Running bool
}

// newFake is an engine with its own identity.
func newFake() *fakeBackend {
	return &fakeBackend{
		info: backend.EngineInfo{Engine: "fake", OS: "linux", Arch: "amd64", Runtimes: []string{"runc", "runsc"}, NCPU: 4, MemoryBytes: 8 << 30,
			Identity: "engine-" + randomHex(4)},
		images:     map[string]bool{},
		conts:      map[string]*fakeContainer{},
		volumes:    map[string]map[string]string{},
		untagged:   map[string]time.Time{},
		children:   map[string]string{},
		created:    map[string]time.Time{},
		imageFiles: map[string]fakeTree{},
		imageArch:  map[string]string{},
		volFiles:   map[string]fakeTree{},
	}
}

func (f *fakeBackend) Name() string { return "fake" }

func (f *fakeBackend) Info(context.Context) (backend.EngineInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.infos++
	if f.infoErr != nil {
		return backend.EngineInfo{}, f.infoErr
	}
	info := f.info
	if f.newIdentity {
		info.Identity = "engine-" + randomHex(4)
	}
	return info, nil
}

func (f *fakeBackend) ImageExists(_ context.Context, ref string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[ref], nil
}

// fakeImageSize is the size of every image of the fake.
const fakeImageSize = 100 << 20

func (f *fakeBackend) ListImages(_ context.Context, repository string) ([]backend.Image, error) {
	f.mu.Lock()
	defer func() {
		hook := f.imagesListed[repository]
		delete(f.imagesListed, repository)
		f.mu.Unlock()
		if hook != nil {
			hook()
		}
	}()
	var out []backend.Image
	for ref, ok := range f.images {
		if ok && strings.HasPrefix(ref, repository+":") {
			out = append(out, backend.Image{ID: f.idLocked(ref), Tags: []string{ref}, Size: fakeImageSize, Created: f.created[ref]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tags[0] < out[j].Tags[0] })
	return out, nil
}

func (f *fakeBackend) AllImages(context.Context) ([]backend.Image, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []backend.Image
	seen := map[string]bool{}
	for ref, ok := range f.images {
		if id := f.idLocked(ref); ok && !seen[id] {
			seen[id] = true
			out = append(out, backend.Image{ID: id, Tags: f.tagsLocked(id), Size: fakeImageSize, Created: f.created[ref]})
		}
	}
	for id, at := range f.untagged {
		if !seen[id] {
			out = append(out, backend.Image{ID: id, Created: at})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeBackend) idLocked(ref string) string {
	return cmp.Or(f.ids[ref], "sha256:"+ref)
}

// tagsLocked are the tags of image id.
func (f *fakeBackend) tagsLocked(id string) []string {
	var out []string
	for ref, ok := range f.images {
		if ok && f.idLocked(ref) == id {
			out = append(out, ref)
		}
	}
	sort.Strings(out)
	return out
}

func (f *fakeBackend) TagImage(_ context.Context, source, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.images[source] {
		source = f.idLocked(source)
	}
	if source == "sha256:"+ref {
		delete(f.ids, ref)
	} else {
		if f.ids == nil {
			f.ids = map[string]string{}
		}
		f.ids[ref] = source
	}
	f.images[ref] = true
	// docker tag: the new tag names the same files.
	if src := strings.TrimPrefix(source, "sha256:"); src != ref {
		if files, ok := f.imageFiles[src]; ok {
			f.imageFiles[ref] = files.clone()
		}
		if arch, ok := f.imageArch[src]; ok {
			f.imageArch[ref] = arch
		}
	}
	return nil
}

// usedLocked reports the container that uses image id or ref.
func (f *fakeBackend) usedLocked(id, ref string) string {
	for _, c := range f.conts {
		if c.ImageID == id || (ref != "" && c.Image == ref) {
			return c.ID
		}
	}
	return ""
}

// RemoveImageID refuses an image with more than one tag, with a container or with a child, as docker does without force.
func (f *fakeBackend) RemoveImageID(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	tags := f.tagsLocked(id)
	if _, ok := f.untagged[id]; !ok && len(tags) == 0 {
		return fmt.Errorf("%w: image %s", backend.ErrNotFound, id)
	}
	if c := f.usedLocked(id, strings.Join(tags, " ")); c != "" || len(tags) > 1 {
		return fmt.Errorf("%w: image %s has the tags %v and the container %q", backend.ErrConflict, id, tags, c)
	}
	if child := f.children[id]; child != "" && (len(f.tagsLocked(child)) > 0 || !f.untagged[child].IsZero()) {
		return fmt.Errorf("%w: image %s has the child %s", backend.ErrConflict, id, child)
	}
	delete(f.untagged, id)
	for _, ref := range tags {
		delete(f.images, ref)
		delete(f.ids, ref)
	}
	return nil
}

// RemoveImage removes only the tag of an image that has another one.
func (f *fakeBackend) RemoveImage(_ context.Context, ref string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.images[ref] {
		return fmt.Errorf("%w: image %s", backend.ErrNotFound, ref)
	}
	id := f.idLocked(ref)
	if c := f.usedLocked(id, ref); c != "" && len(f.tagsLocked(id)) == 1 {
		return fmt.Errorf("%w: image %s is used by container %s", backend.ErrConflict, ref, c)
	}
	delete(f.images, ref)
	delete(f.ids, ref)
	if f.cutRemoval {
		return context.Canceled
	}
	return nil
}

func (f *fakeBackend) PullImage(_ context.Context, ref string, progress func(backend.ImageProgress)) error {
	if strings.Contains(ref, "missing") {
		return fmt.Errorf("pull access denied for %s", ref)
	}
	if progress != nil {
		progress(backend.ImageProgress{ID: "layer1", Status: "Pulling fs layer"})
		progress(backend.ImageProgress{ID: "layer1", Status: "Downloading", Current: 50, Total: 100})
		progress(backend.ImageProgress{ID: "layer1", Status: "Pull complete"})
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.images[ref] = true
	return nil
}

// waitImage blocks a load or build while imageBlock is set.
func (f *fakeBackend) waitImage(ctx context.Context, name string) error {
	f.mu.Lock()
	block, waiting := f.imageBlock, f.imageWaiting
	f.mu.Unlock()
	if block == nil {
		return nil
	}
	if waiting != nil {
		waiting <- name
	}
	select {
	case <-block:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeBackend) BuildImage(ctx context.Context, ref string, ctxTar io.Reader, progress func(backend.ImageProgress)) error {
	if _, err := io.Copy(io.Discard, ctxTar); err != nil {
		return err
	}
	f.mu.Lock()
	lines := slices.Clone(f.buildLines)
	parent := ""
	for _, m := range f.buildMakes {
		id := m
		if hex, ok := strings.CutPrefix(m, "sha256:"); ok {
			f.untagged[m] = time.Now()
			lines = append(lines, "---> "+hex[:12])
		} else {
			f.images[m] = true
			id = f.idLocked(m)
		}
		f.children[parent] = id
		parent = id
	}
	conts := f.buildConts
	for _, c := range conts {
		f.conts[c.ID] = &fakeContainer{Container: c}
		lines = append(lines, "---> Running in "+c.ID[:12])
	}
	buildErr := f.buildErr
	f.mu.Unlock()
	defer time.AfterFunc(50*time.Millisecond, func() { // ForceRemove of dockerd, also after a cancel
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range conts {
			delete(f.conts, c.ID)
		}
	})
	for _, l := range lines {
		if progress != nil {
			progress(backend.ImageProgress{Status: l})
		}
	}
	if err := f.waitImage(ctx, "build"); err != nil {
		return err
	}
	if buildErr != nil {
		return buildErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.builds++
	f.images[ref] = true
	return nil
}

// LoadImage takes a SaveImage archive (a tar that starts with "./"), or a
// fake archive: the image ref on the first line, then any bytes. A blocked
// load has tagged its image, like a load cut halfway; it stops when the
// reader fails, as dockerd does when the upload breaks.
func (f *fakeBackend) LoadImage(ctx context.Context, archive io.Reader, progress func(backend.ImageProgress)) error {
	named := func(line string) {
		if progress != nil {
			progress(backend.ImageProgress{Status: line})
		}
	}
	f.mu.Lock()
	gate := f.loadGate
	f.mu.Unlock()
	if gate != nil {
		defer gate()()
	}
	br := bufio.NewReaderSize(archive, 16) // small: a read soon reaches the reader and sees its error
	if head, _ := br.Peek(2); string(head) == "./" {
		return f.loadSaved(br)
	}
	ref, err := br.ReadString('\n')
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}
	if ref = strings.TrimSuffix(ref, "\n"); ref == "" {
		return fmt.Errorf("load: invalid archive")
	}
	f.mu.Lock()
	block, waiting, delay := f.imageBlock, f.imageWaiting, f.loadDelay
	f.loads++
	if delay == 0 {
		f.images[ref] = true
	}
	f.mu.Unlock()
	if block != nil {
		if waiting != nil {
			waiting <- "load"
		}
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
	wait:
		for {
			select {
			case <-block:
				break wait
			case <-ctx.Done():
				return ctx.Err()
			case <-tick.C:
				if _, err := br.Read(make([]byte, 1)); err != nil && err != io.EOF {
					return err
				}
			}
		}
	}
	if _, err := io.Copy(io.Discard, br); err != nil {
		return err
	}
	if delay > 0 {
		if waiting != nil {
			waiting <- "loaded"
		}
		time.Sleep(delay) // the engine imports after the client went away
		f.mu.Lock()
		f.images[ref] = true
		f.untagged["sha256:loadlayer"] = time.Now()
		f.mu.Unlock()
		named("Loaded image ID: sha256:loadlayer")
	}
	named("Loaded image: " + ref)
	return nil
}

func (f *fakeBackend) Create(_ context.Context, spec backend.Spec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.images[spec.Image] {
		return "", fmt.Errorf("%w: image %s", backend.ErrNotFound, spec.Image)
	}
	f.seq++
	id := fmt.Sprintf("c%063d", f.seq)
	files := f.imageFiles[spec.Image].clone()
	var vols []string
	for _, v := range spec.Volumes {
		if _, ok := f.volumes[v.Name]; !ok {
			f.volumes[v.Name] = spec.Labels
		}
		if _, ok := f.volFiles[v.Name]; !ok {
			t := fakeTree{}
			if !v.NoCopy {
				t = files.sub(treeKey("/", v.Target))
			}
			f.volFiles[v.Name] = t
		}
		vols = append(vols, v.Name)
	}
	f.conts[id] = &fakeContainer{
		Container: backend.Container{ID: id, Name: spec.Name, Image: spec.Image, ImageID: f.idLocked(spec.Image), Labels: spec.Labels,
			Env: spec.Env, Runtime: spec.Runtime, Status: "created", CreatedAt: time.Now(), Volumes: vols},
		spec:    spec,
		files:   files,
		restart: !spec.NoRestart && !spec.Helper,
	}
	return id, nil
}

func (f *fakeBackend) SetRestart(_ context.Context, id string, restart bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.conts[id]
	if !ok {
		return backend.ErrNotFound
	}
	c.restart = restart
	return nil
}

// exit ends the main process of the container of den id, as a crash or
// "kill 1" does. A container with a restart policy runs again at once.
func (f *fakeBackend) exit(den string) {
	f.mu.Lock()
	var ids []string
	for id, c := range f.conts {
		if c.Labels[backend.LabelDen] == den && c.Running && !c.restart {
			c.Running, c.Status = false, "exited"
			ids = append(ids, id)
		}
	}
	f.mu.Unlock()
	for _, id := range ids {
		f.killListeners(id)
	}
}

// waitCall waits while block is open. A canceled call fails, as an HTTP call to a real engine does.
func waitCall(ctx context.Context, block chan struct{}) error {
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
		}
	}
	return ctx.Err()
}

func (f *fakeBackend) Start(ctx context.Context, id string) error {
	f.mu.Lock()
	block := f.startBlock
	f.mu.Unlock()
	if err := waitCall(ctx, block); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "start")
	c, ok := f.conts[id]
	if !ok {
		return backend.ErrNotFound
	}
	if !c.Running { // the engine ignores the start of a running container
		c.Running, c.Status, c.StartedAt = true, "running", time.Now()
	}
	return nil
}

func (f *fakeBackend) Stop(ctx context.Context, id string, _ time.Duration) error {
	f.mu.Lock()
	f.calls = append(f.calls, "stop")
	block := f.stopBlock
	f.mu.Unlock()
	if err := waitCall(ctx, block); err != nil {
		return err
	}
	f.mu.Lock()
	if err := f.stopErr; err != nil {
		f.mu.Unlock()
		return err
	}
	c, ok := f.conts[id]
	if !ok {
		f.mu.Unlock()
		return backend.ErrNotFound
	}
	c.Running, c.Status = false, "exited"
	stopped := f.stopped
	f.mu.Unlock()
	f.killListeners(id)
	if stopped != nil {
		stopped()
	}
	return nil
}

func (f *fakeBackend) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	onRemove := f.onRemove
	f.mu.Unlock()
	if onRemove != nil {
		onRemove()
	}
	f.mu.Lock()
	if _, ok := f.conts[id]; !ok {
		f.mu.Unlock()
		return backend.ErrNotFound
	}
	delete(f.conts, id)
	removed := f.removed
	f.mu.Unlock()
	f.killListeners(id)
	if removed != nil {
		removed()
	}
	return nil
}

func (f *fakeBackend) Inspect(_ context.Context, id string) (backend.Container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inspectErr != nil {
		return backend.Container{}, f.inspectErr
	}
	c, ok := f.conts[id]
	if !ok {
		return backend.Container{}, backend.ErrNotFound
	}
	out := c.Container
	if c.spec.Name != "" { // created by the runner, not addContainer
		out.RestartPolicy = "no"
		if c.restart {
			out.RestartPolicy = "unless-stopped"
		}
	}
	return out, nil
}

func (f *fakeBackend) List(_ context.Context, labels map[string]string) ([]backend.Container, error) {
	f.mu.Lock()
	if f.listed != nil {
		defer f.listed() // after the unlock
	}
	defer f.mu.Unlock()
	f.lists++
	if labels[labelRecorder] != "" {
		f.encoderLists++
	}
	var out []backend.Container
	for _, c := range f.conts {
		match := true
		for k, v := range labels {
			if c.Labels[k] != v {
				match = false
			}
		}
		if match {
			cc := c.Container
			cc.Env, cc.Runtime, cc.Volumes = nil, "", nil
			out = append(out, cc)
		}
	}
	return out, nil
}

func (f *fakeBackend) RemoveVolumes(ctx context.Context, labels map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err // as the client of a real engine
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for name, l := range f.volumes {
		match := true
		for k, v := range labels {
			if l[k] != v {
				match = false
			}
		}
		if match {
			delete(f.volumes, name)
			delete(f.volFiles, name)
		}
	}
	return nil
}

func (f *fakeBackend) Exec(ctx context.Context, id string, opts backend.ExecOptions) (backend.ExecResult, error) {
	f.mu.Lock()
	c, ok := f.conts[id]
	running := ok && c.Running
	hook := f.execHook
	f.mu.Unlock()
	if !ok {
		return backend.ExecResult{}, backend.ErrNotFound
	}
	if !running {
		return backend.ExecResult{}, backend.ErrNotRunning
	}
	if hook != nil {
		return hook(ctx, opts)
	}
	return backend.ExecResult{}, nil
}

func (f *fakeBackend) PTY(context.Context, string, backend.PTYOptions) (backend.PTY, error) {
	return nil, fmt.Errorf("fake: no pty")
}

// Dial answers with an RFB banner, like Xvnc.
func (f *fakeBackend) Dial(_ context.Context, id string, _ int) (net.Conn, error) {
	f.mu.Lock()
	c, ok := f.conts[id]
	running := ok && c.Running
	f.mu.Unlock()
	if !running {
		return nil, backend.ErrNotRunning
	}
	a, b := net.Pipe()
	go func() {
		_, _ = b.Write([]byte("RFB 003.008\n"))
		_, _ = io.Copy(io.Discard, b)
	}()
	return a, nil
}

func (f *fakeBackend) Forward(ctx context.Context, id string, port int) (backend.Conn, error) {
	f.mu.Lock()
	c, ok := f.conts[id]
	running := ok && c.Running
	addr, listening := f.ports[port]
	f.mu.Unlock()
	if !running {
		return nil, backend.ErrNotRunning
	}
	if !listening {
		return nil, fmt.Errorf("%w: port %d", backend.ErrRefused, port)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", backend.ErrRefused, err)
	}
	return conn.(*net.TCPConn), nil
}

func (f *fakeBackend) ForwardUDP(ctx context.Context, id string, port int) (backend.DatagramConn, error) {
	f.mu.Lock()
	c, ok := f.conts[id]
	running := ok && c.Running
	addr := f.udpPorts[port]
	noRelay := f.noUDPRelay
	f.mu.Unlock()
	if !running {
		return nil, backend.ErrNotRunning
	}
	if noRelay {
		return nil, backend.ErrNoUDPRelay
	}
	if addr == "" {
		addr = "127.0.0.1:9" // discard: datagrams go nowhere, like a UDP port nobody reads
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp", addr)
	if err != nil {
		return nil, err
	}
	return fakeDatagram{conn}, nil
}

func (f *fakeBackend) Stream(_ context.Context, id string, opts backend.StreamOptions) (backend.Conn, string, error) {
	f.mu.Lock()
	c, ok := f.conts[id]
	running := ok && c.Running
	hook := f.streamHook
	f.mu.Unlock()
	if !running {
		return nil, "", backend.ErrNotRunning
	}
	if hook == nil {
		return nil, "", backend.ErrNotFound
	}
	return hook(opts)
}

type fakeDatagram struct{ net.Conn }

func (d fakeDatagram) ReadDatagram(p []byte) (int, error) { return d.Read(p) }
func (d fakeDatagram) WriteDatagram(p []byte) error {
	_, err := d.Write(p)
	return err
}

func (f *fakeBackend) Logs(context.Context, string, int) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func (f *fakeBackend) Close() error { return nil }

func (f *fakeBackend) Stats(_ context.Context, id string) (backend.ContainerStats, error) {
	f.mu.Lock()
	c, ok := f.conts[id]
	running := ok && c.Running
	hook := f.statsHook
	f.mu.Unlock()
	if !ok {
		return backend.ContainerStats{}, backend.ErrNotFound
	}
	if !running {
		return backend.ContainerStats{}, backend.ErrNotRunning
	}
	if hook != nil {
		return hook(id)
	}
	return backend.ContainerStats{Read: time.Now(), OnlineCPUs: 4, MemLimit: 1 << 30}, nil
}

func (f *fakeBackend) DiskUsage(context.Context) (backend.DiskUsage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.disk, nil
}

// addContainer puts a container in the engine as if created outside this runner.
func (f *fakeBackend) addContainer(c backend.Container) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conts[c.ID] = &fakeContainer{Container: c}
}

func (f *fakeBackend) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.conts)
}

// fakeListener is an entrance listener of the fake engine. It listens on a
// loopback port of the test machine: tests reach the "port in the den"
// at addr (TCP) or udpAddr (UDP).
type fakeListener struct {
	f    *fakeBackend
	key  string
	spec backend.ListenSpec

	tcp     net.Listener
	udp     net.PacketConn
	accepts chan fakeAccept
	frames  chan fakeFrame
	done    chan struct{}
	once    sync.Once

	mu     sync.Mutex
	seq    int
	socks  map[int]net.Conn    // TCP: accepted connections that wait for ForwardUnix
	flows  map[string]uint32   // UDP: source address -> flow
	srcs   map[uint32]net.Addr // UDP: flow -> source address
	forgot []uint32            // UDP: forgotten flows
}

type fakeAccept struct {
	n    int
	peer string
}

type fakeFrame struct {
	flow uint32
	data []byte
	open string
}

func listenerKey(cid, proto string, port int) string {
	return fmt.Sprintf("%s/%s/%d", cid, proto, port)
}

func (f *fakeBackend) Listen(_ context.Context, id string, spec backend.ListenSpec) (backend.Listener, error) {
	if f.listenHook != nil {
		f.listenHook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.conts[id]
	if !ok || !c.Running {
		return nil, backend.ErrNotRunning
	}
	key := listenerKey(id, spec.Protocol, spec.Port)
	if f.busyPorts[spec.Port] || f.listeners[key] != nil {
		return nil, fmt.Errorf("%w: %s", backend.ErrAddrInUse, key)
	}
	l := &fakeListener{f: f, key: key, spec: spec, accepts: make(chan fakeAccept, 16), frames: make(chan fakeFrame, 64),
		done: make(chan struct{}), socks: map[int]net.Conn{}, flows: map[string]uint32{}, srcs: map[uint32]net.Addr{}}
	var err error
	if spec.Protocol == "udp" {
		l.udp, err = net.ListenPacket("udp", "127.0.0.1:0")
		if err == nil {
			go l.readUDP()
		}
	} else {
		l.tcp, err = net.Listen("tcp", "127.0.0.1:0")
		if err == nil {
			go l.acceptTCP()
		}
	}
	if err != nil {
		return nil, err
	}
	if f.listeners == nil {
		f.listeners = map[string]*fakeListener{}
	}
	f.listeners[key] = l
	return l, nil
}

// listener returns the running listener of container cid, or nil.
func (f *fakeBackend) listener(cid, proto string, port int) *fakeListener {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listeners[listenerKey(cid, proto, port)]
}

func (f *fakeBackend) killListeners(cid string) {
	f.mu.Lock()
	var ls []*fakeListener
	for _, l := range f.listeners {
		if strings.HasPrefix(l.key, cid+"/") {
			ls = append(ls, l)
		}
	}
	f.mu.Unlock()
	for _, l := range ls {
		l.Close()
	}
}

func (l *fakeListener) acceptTCP() {
	for {
		c, err := l.tcp.Accept()
		if err != nil {
			return
		}
		l.mu.Lock()
		l.seq++
		n := l.seq
		l.socks[n] = c
		l.mu.Unlock()
		select {
		case l.accepts <- fakeAccept{n: n, peer: "10.0.0.9 40000"}:
		case <-l.done:
			c.Close()
			return
		}
	}
}

func (l *fakeListener) readUDP() {
	buf := make([]byte, backend.MaxDatagram)
	for {
		n, src, err := l.udp.ReadFrom(buf)
		if err != nil {
			return
		}
		l.mu.Lock()
		flow, ok := l.flows[src.String()]
		if !ok {
			l.seq++
			flow = uint32(l.seq)
			l.flows[src.String()], l.srcs[flow] = flow, src
		}
		l.mu.Unlock()
		if !ok {
			select {
			case l.frames <- fakeFrame{flow: flow, open: "127.0.0.1 " + strings.TrimPrefix(src.String(), "127.0.0.1:")}:
			case <-l.done:
				return
			}
		}
		select {
		case l.frames <- fakeFrame{flow: flow, data: append([]byte(nil), buf[:n]...)}:
		case <-l.done:
			return
		}
	}
}

func (l *fakeListener) Accept() (int, string, error) {
	select {
	case a := <-l.accepts:
		return a.n, a.peer, nil
	case <-l.done:
		return 0, "", io.EOF
	}
}

func (l *fakeListener) Path(n int) string {
	return fmt.Sprintf("/run/knoll-lsn/%s/%d", l.spec.ID, n)
}

func (l *fakeListener) ReadFlow() (uint32, []byte, string, error) {
	select {
	case fr := <-l.frames:
		return fr.flow, fr.data, fr.open, nil
	case <-l.done:
		return 0, nil, "", io.EOF
	}
}

func (l *fakeListener) WriteFlow(flow uint32, typ byte, data []byte) error {
	select {
	case <-l.done:
		return net.ErrClosed
	default:
	}
	l.mu.Lock()
	src := l.srcs[flow]
	if typ == backend.FlowForget && src != nil {
		delete(l.srcs, flow)
		delete(l.flows, src.String())
		l.forgot = append(l.forgot, flow)
	}
	l.mu.Unlock()
	if typ == backend.FlowData && src != nil {
		_, err := l.udp.WriteTo(data, src)
		return err
	}
	return nil
}

func (l *fakeListener) forgotten() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.forgot)
}

// Close ends the listener and the connections that wait for a handoff.
func (l *fakeListener) Close() error {
	l.once.Do(func() {
		close(l.done)
		if l.tcp != nil {
			l.tcp.Close()
		}
		if l.udp != nil {
			l.udp.Close()
		}
		l.mu.Lock()
		for n, c := range l.socks {
			c.Close()
			delete(l.socks, n)
		}
		l.mu.Unlock()
		l.f.mu.Lock()
		if l.f.listeners[l.key] == l {
			delete(l.f.listeners, l.key)
		}
		l.f.mu.Unlock()
	})
	return nil
}

func (l *fakeListener) addr() string { return l.tcp.Addr().String() }

func (l *fakeListener) udpAddr() string { return l.udp.LocalAddr().String() }

// ForwardUnix takes the connection that waits at the handoff socket path.
func (f *fakeBackend) ForwardUnix(_ context.Context, id, path string) (backend.Conn, error) {
	f.mu.Lock()
	c, ok := f.conts[id]
	running := ok && c.Running
	var ls []*fakeListener
	for _, l := range f.listeners {
		if strings.HasPrefix(l.key, id+"/") {
			ls = append(ls, l)
		}
	}
	f.mu.Unlock()
	if !running {
		return nil, backend.ErrNotRunning
	}
	for _, l := range ls {
		var n int
		if _, err := fmt.Sscanf(path, "/run/knoll-lsn/"+l.spec.ID+"/%d", &n); err != nil {
			continue
		}
		l.mu.Lock()
		conn := l.socks[n]
		delete(l.socks, n)
		l.mu.Unlock()
		if conn != nil {
			return conn.(*net.TCPConn), nil
		}
	}
	return nil, fmt.Errorf("%w: socket %s", backend.ErrRefused, path)
}

// treeKey is p relative to root as a fakeTree key.
func treeKey(root, p string) string {
	rel := strings.TrimPrefix(strings.TrimPrefix(path.Clean(p), path.Clean(root)), "/")
	return cmp.Or(rel, ".")
}

func (t fakeTree) clone() fakeTree {
	out := make(fakeTree, len(t))
	maps.Copy(out, t)
	return out
}

func treeUnder(key, rel string) bool {
	return rel == "." || key == rel || strings.HasPrefix(key, rel+"/")
}

// sub is the part of t under rel, rooted at rel.
func (t fakeTree) sub(rel string) fakeTree {
	out := fakeTree{}
	for k, v := range t {
		if !treeUnder(k, rel) {
			continue
		}
		if rel != "." {
			k = cmp.Or(strings.TrimPrefix(strings.TrimPrefix(k, rel), "/"), ".")
		}
		if v.Link != "" && rel != "." {
			v.Link = strings.TrimPrefix(v.Link, rel+"/")
		}
		out[k] = v
	}
	return out
}

// treeLocked finds the tree that holds path p of container c (a volume or
// the root file system) and the key of p in it.
func (f *fakeBackend) treeLocked(c *fakeContainer, p string) (fakeTree, string) {
	p = path.Clean(p)
	for _, v := range c.spec.Volumes {
		if p == v.Target || strings.HasPrefix(p, v.Target+"/") {
			if f.volFiles[v.Name] == nil {
				f.volFiles[v.Name] = fakeTree{}
			}
			return f.volFiles[v.Name], treeKey(v.Target, p)
		}
	}
	if c.files == nil {
		c.files = fakeTree{}
	}
	return c.files, treeKey("/", p)
}

func (f *fakeBackend) cloneOpLocked(op, id string) (*fakeContainer, error) {
	if err := f.cloneErr[op]; err != nil {
		return nil, err
	}
	if id == "" {
		return nil, nil
	}
	c, ok := f.conts[id]
	if !ok {
		return nil, fmt.Errorf("%w: container %s", backend.ErrNotFound, id)
	}
	return c, nil
}

func (f *fakeBackend) Commit(_ context.Context, containerID, ref string, changes []string, pause bool) (string, error) {
	f.mu.Lock()
	block := f.commitBlock
	f.mu.Unlock()
	if block != nil {
		<-block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.cloneOpLocked("commit", containerID)
	if err != nil {
		return "", err
	}
	f.images[ref] = true
	f.created[ref] = time.Now()
	f.imageFiles[ref] = c.files.clone()
	f.imageArch[ref] = cmp.Or(f.imageArch[c.Image], f.info.Arch)
	f.commits = append(f.commits, fakeCommit{Container: containerID, Ref: ref, Changes: slices.Clone(changes), Pause: pause, Running: c.Running})
	return "sha256:" + ref, nil
}

type fakeSaved struct {
	Arch  string
	Files fakeTree
}

// SaveImage writes a docker save archive (Docker 25 and later): the config
// blob holds the files of the image as fakeSaved JSON.
func (f *fakeBackend) SaveImage(_ context.Context, ref string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.cloneOpLocked("save", ""); err != nil {
		return nil, err
	}
	if !f.images[ref] {
		return nil, fmt.Errorf("%w: image %s", backend.ErrNotFound, ref)
	}
	b, err := json.Marshal(fakeSaved{Arch: cmp.Or(f.imageArch[ref], f.info.Arch), Files: f.imageFiles[ref]})
	if err != nil {
		return nil, err
	}
	_, tag, _ := strings.Cut(ref, ":")
	return io.NopCloser(bytes.NewReader(fakeSaveArchive(b, []string{ref},
		map[string]string{"io.containerd.image.name": "docker.io/" + ref, "org.opencontainers.image.ref.name": tag}))), nil
}

// fakeSaveArchive is a docker save archive of one image with config cfg,
// the RepoTags tags and the index.json annotations ann.
func fakeSaveArchive(cfg []byte, tags []string, ann map[string]string) []byte {
	sum := sha256.Sum256(cfg)
	blob := "blobs/sha256/" + hex.EncodeToString(sum[:])
	manifest, _ := json.Marshal([]map[string]any{{"Config": blob, "RepoTags": tags, "Layers": []string{}}})
	index, _ := json.Marshal(map[string]any{"schemaVersion": 2, "manifests": []map[string]any{{
		"mediaType": "application/vnd.oci.image.manifest.v1+json", "digest": "sha256:" + hex.EncodeToString(sum[:]), "annotations": ann}}})
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, d := range []string{"./", "blobs/", "blobs/sha256/"} {
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: d, Mode: 0o755})
	}
	for _, e := range []struct {
		name string
		data []byte
	}{{blob, cfg}, {"index.json", index}, {"manifest.json", manifest}, {"oci-layout", []byte(`{"imageLayoutVersion":"1.0.0"}`)}} {
		_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: e.name, Mode: 0o644, Size: int64(len(e.data))})
		_, _ = tw.Write(e.data)
	}
	_ = tw.Close()
	return buf.Bytes()
}

// loadSaved loads a SaveImage archive as docker load does: every name in
// manifest.json and index.json gets the image of the config blob.
func (f *fakeBackend) loadSaved(r io.Reader) error {
	tr := tar.NewReader(r)
	files := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("load: %w", err)
		}
		if h.Typeflag == tar.TypeReg {
			b, err := io.ReadAll(tr)
			if err != nil {
				return fmt.Errorf("load: %w", err)
			}
			files[path.Clean(h.Name)] = b
		}
	}
	var manifest []struct {
		Config   string
		RepoTags []string
	}
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil {
		return fmt.Errorf("load: manifest.json: %w", err)
	}
	var index struct {
		Manifests []struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"manifests"`
	}
	_ = json.Unmarshal(files["index.json"], &index)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loads++
	for _, m := range manifest {
		var s fakeSaved
		if err := json.Unmarshal(files[m.Config], &s); err != nil {
			return fmt.Errorf("load: config %s: %w", m.Config, err)
		}
		names := slices.Clone(m.RepoTags)
		for _, d := range index.Manifests {
			if n := d.Annotations["io.containerd.image.name"]; n != "" {
				names = append(names, strings.TrimPrefix(n, "docker.io/"))
			}
		}
		for _, ref := range names {
			f.images[ref] = true
			f.created[ref] = time.Now()
			f.imageFiles[ref] = s.Files
			f.imageArch[ref] = s.Arch
		}
	}
	if f.loadHook != nil {
		f.loadHook(f)
	}
	return nil
}

func (f *fakeBackend) InspectImage(_ context.Context, ref string) (backend.Image, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.cloneOpLocked("inspect-image", ""); err != nil {
		return backend.Image{}, err
	}
	ref = strings.TrimPrefix(ref, "sha256:")
	if !f.images[ref] {
		return backend.Image{}, fmt.Errorf("%w: image %s", backend.ErrNotFound, ref)
	}
	return backend.Image{ID: f.idLocked(ref), Tags: []string{ref}, Size: fakeImageSize, Created: f.created[ref],
		Arch: cmp.Or(f.imageArch[ref], f.info.Arch)}, nil
}

// CopyFrom writes the entries under p as docker does: the first entry is
// the base name of p, the others start with it.
func (f *fakeBackend) CopyFrom(_ context.Context, containerID, p string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, err := f.cloneOpLocked("copy-from", containerID)
	if err != nil {
		return nil, err
	}
	t, rel := f.treeLocked(c, p)
	var keys []string
	for k := range t {
		if treeUnder(k, rel) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: %s in container %s", backend.ErrNotFound, p, containerID)
	}
	sort.Strings(keys) // "." and the folder sort before their contents
	base := path.Base(path.Clean(p))
	name := func(k string) string {
		if k == rel {
			return base
		}
		if rel == "." {
			return base + "/" + k
		}
		return base + strings.TrimPrefix(k, rel)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if _, ok := t[rel]; !ok {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: base + "/", Mode: 0o755}); err != nil {
			return nil, err
		}
	}
	for _, k := range keys {
		e := t[k]
		h := &tar.Header{Name: name(k), Mode: e.Mode, Uid: e.UID, Gid: e.GID, Typeflag: tar.TypeReg, Size: int64(len(e.Data))}
		switch {
		case e.Dir:
			h.Typeflag, h.Name, h.Size = tar.TypeDir, h.Name+"/", 0
		case e.Link != "" && treeUnder(e.Link, rel):
			h.Typeflag, h.Linkname, h.Size = tar.TypeLink, name(e.Link), 0
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if h.Size > 0 {
			if _, err := io.WriteString(tw, e.Data); err != nil {
				return nil, err
			}
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return io.NopCloser(&buf), nil
}

// CopyTo extracts with the uid and gid of each entry, as CopyUIDGID false does.
func (f *fakeBackend) CopyTo(_ context.Context, containerID, dir string, r io.Reader) error {
	f.mu.Lock()
	_, err := f.cloneOpLocked("copy-to", containerID)
	f.mu.Unlock()
	if err != nil {
		return err
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return err
		}
		e := fakeEntry{Data: string(data), Mode: h.Mode & 0o7777, UID: h.Uid, GID: h.Gid}
		f.mu.Lock()
		c, ok := f.conts[containerID]
		if !ok {
			f.mu.Unlock()
			return fmt.Errorf("%w: container %s", backend.ErrNotFound, containerID)
		}
		t, key := f.treeLocked(c, path.Join(dir, h.Name))
		switch h.Typeflag {
		case tar.TypeDir:
			e.Dir = true
		case tar.TypeLink:
			lt, lkey := f.treeLocked(c, path.Join(dir, h.Linkname))
			target := lt[lkey]
			target.Link = lkey
			e = target
		}
		t[key] = e
		f.mu.Unlock()
	}
}

// putFile writes p in container cid (in its volume when p is under one).
func (f *fakeBackend) putFile(cid, p string, e fakeEntry) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, key := f.treeLocked(f.conts[cid], p)
	t[key] = e
}

// removeFile deletes p and everything under it in container cid.
func (f *fakeBackend) removeFile(cid, p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, key := f.treeLocked(f.conts[cid], p)
	for k := range t {
		if treeUnder(k, key) {
			delete(t, k)
		}
	}
}

// file reads p of container cid.
func (f *fakeBackend) file(cid, p string) (fakeEntry, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, key := f.treeLocked(f.conts[cid], p)
	e, ok := t[key]
	return e, ok
}

// setImage adds image ref with the root file system t (keys relative to /).
func (f *fakeBackend) setImage(ref string, t fakeTree) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.images[ref] = true
	f.imageFiles[ref] = t.clone()
}
