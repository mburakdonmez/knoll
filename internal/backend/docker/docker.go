// Package docker is the Docker Engine backend of the runner.
package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/build"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/jsonstream"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// Backend implements backend.Backend with the Docker Engine API.
type Backend struct {
	cli     *client.Client
	host    string
	cgroups cgroupReader
}

var _ backend.Backend = (*Backend)(nil)

// New makes a client for host ("" uses ResolveHost). It does not contact the
// engine: calls on a dead engine return errors wrapping backend.ErrUnavailable.
func New(host string) (*Backend, error) {
	return newClient(host, nil)
}

// NewTLS makes a client for host with mutual TLS from certDir (ca.pem,
// cert.pem, key.pem: the DOCKER_CERT_PATH layout). It does not read DOCKER_CERT_PATH.
func NewTLS(host, certDir string) (*Backend, error) {
	return newClient(host, client.WithTLSClientConfig(
		filepath.Join(certDir, "ca.pem"), filepath.Join(certDir, "cert.pem"), filepath.Join(certDir, "key.pem")))
}

// newClient makes a client for host. tls sets the certificates, nil: those of DOCKER_CERT_PATH for a TCP endpoint. A
// socket or a pipe never needs them. DOCKER_HOST counts only in ResolveHost: a bad value must not stop other endpoints.
func newClient(host string, tls client.Opt) (*Backend, error) {
	source := "explicit"
	if host == "" {
		host, source = ResolveHost()
	}
	local := host == "" || strings.HasPrefix(host, "unix://") || strings.HasPrefix(host, "npipe://")
	if tls == nil && !local {
		tls = client.WithTLSClientConfigFromEnv()
	}
	opts := []client.Opt{tls, client.WithAPIVersionFromEnv()} // New skips a nil option
	if host != "" {
		opts = append(opts, client.WithHost(host))
	}
	cli, err := client.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("docker client for %s (%s): %w", host, source, err)
	}
	return &Backend{cli: cli, host: cli.DaemonHost()}, nil
}

// Host is the engine endpoint in use.
func (b *Backend) Host() string { return b.host }

func (b *Backend) Name() string { return "docker" }

func (b *Backend) Close() error { return b.cli.Close() }

// Info also tells in its error what this proves about the engine (backend.Proof).
func (b *Backend) Info(ctx context.Context) (backend.EngineInfo, error) {
	ctx, dials := traceDials(ctx)
	res, err := b.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return backend.EngineInfo{}, backend.WithProof(mapErr(err), dials.proof(err))
	}
	info := res.Info
	runtimes := make([]string, 0, len(info.Runtimes))
	for name := range info.Runtimes {
		runtimes = append(runtimes, name)
	}
	sort.Strings(runtimes)
	desktop := strings.Contains(info.OperatingSystem, "Docker Desktop")
	engine := "docker " + info.ServerVersion
	if info.OperatingSystem != "" {
		engine += " (" + info.OperatingSystem + ")"
	}
	return backend.EngineInfo{
		Engine:          engine,
		OS:              info.OSType,
		Arch:            normalizeArch(info.Architecture),
		Runtimes:        runtimes,
		DefaultRuntime:  info.DefaultRuntime,
		DockerDesktop:   desktop,
		OperatingSystem: info.OperatingSystem,
		Name:            info.Name,
		KernelVersion:   info.KernelVersion,
		Labels:          info.Labels,
		Rootless:        slices.ContainsFunc(info.SecurityOptions, func(s string) bool { return strings.Contains(s, "name=rootless") }),
		NCPU:            info.NCPU,
		MemoryBytes:     info.MemTotal,
		RootDir:         info.DockerRootDir,
		Identity:        identity(info.ID, info.Driver),
	}, nil
}

// identity joins the ID of an engine and its storage driver: dockerd loads only the containers of the storage
// driver in use, so another driver (for example the containerd image store) is another set of containers.
func identity(id, driver string) string {
	if id == "" {
		return ""
	}
	return id + "/" + driver
}

func normalizeArch(a string) string {
	switch a {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	case "armv7l", "armhf":
		return "arm"
	}
	return a
}

func (b *Backend) ImageExists(ctx context.Context, ref string) (bool, error) {
	_, err := b.cli.ImageInspect(ctx, ref)
	if err == nil {
		return true, nil
	}
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	return false, mapErr(err)
}

func (b *Backend) ListImages(ctx context.Context, repository string) ([]backend.Image, error) {
	f := client.Filters{}
	f.Add("reference", repository)
	res, err := b.cli.ImageList(ctx, client.ImageListOptions{Filters: f})
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]backend.Image, 0, len(res.Items))
	for _, s := range res.Items {
		var tags []string
		for _, t := range s.RepoTags {
			if strings.HasPrefix(t, repository+":") {
				tags = append(tags, t)
			}
		}
		if len(tags) == 0 {
			continue
		}
		sort.Strings(tags)
		out = append(out, backend.Image{ID: s.ID, Tags: tags, Size: s.Size, Created: time.Unix(s.Created, 0).UTC()})
	}
	return out, nil
}

func (b *Backend) RemoveImage(ctx context.Context, ref string) error {
	_, err := b.cli.ImageRemove(ctx, ref, client.ImageRemoveOptions{PruneChildren: true})
	return mapErr(err)
}

func (b *Backend) AllImages(ctx context.Context) ([]backend.Image, error) {
	res, err := b.cli.ImageList(ctx, client.ImageListOptions{All: true})
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]backend.Image, 0, len(res.Items))
	for _, s := range res.Items {
		var tags []string
		for _, t := range s.RepoTags {
			if t != "<none>:<none>" {
				tags = append(tags, t)
			}
		}
		sort.Strings(tags)
		out = append(out, backend.Image{ID: s.ID, Tags: tags, Size: s.Size, Created: time.Unix(s.Created, 0).UTC()})
	}
	return out, nil
}

func (b *Backend) RemoveImageID(ctx context.Context, id string) error {
	_, err := b.cli.ImageRemove(ctx, id, client.ImageRemoveOptions{})
	return mapErr(err)
}

func (b *Backend) TagImage(ctx context.Context, source, ref string) error {
	_, err := b.cli.ImageTag(ctx, client.ImageTagOptions{Source: source, Target: ref})
	return mapErr(err)
}

func (b *Backend) PullImage(ctx context.Context, ref string, progress func(backend.ImageProgress)) error {
	resp, err := b.cli.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return mapErr(err)
	}
	defer resp.Close()
	if _, err := readMessages(ctx, resp, progress); err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	return nil
}

func (b *Backend) BuildImage(ctx context.Context, ref string, buildContext io.Reader, progress func(backend.ImageProgress)) error {
	resp, err := b.cli.ImageBuild(ctx, buildContext, client.ImageBuildOptions{
		Tags:        []string{ref},
		Dockerfile:  "Dockerfile",
		Remove:      true,
		ForceRemove: true,
		PullParent:  true,
		Version:     build.BuilderV1,
		Labels:      map[string]string{backend.LabelManaged: "true"},
	})
	if err != nil {
		return mapErr(err)
	}
	defer resp.Body.Close()
	last, err := readMessages(ctx, resp.Body, progress)
	if err != nil {
		return fmt.Errorf("build %s: %w", ref, err)
	}
	ok, err := b.ImageExists(ctx, ref)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("build %s: image missing after build (last output: %s)", ref, last)
	}
	return nil
}

func (b *Backend) LoadImage(ctx context.Context, archive io.Reader, progress func(backend.ImageProgress)) error {
	resp, err := b.cli.ImageLoad(ctx, archive, client.ImageLoadWithQuiet(false))
	if err != nil {
		return mapErr(err)
	}
	defer resp.Close()
	if _, err := readMessages(ctx, resp, progress); err != nil {
		return fmt.Errorf("load image: %w", err)
	}
	return nil
}

// readMessages reads a JSON message stream of a pull, build or load. Build
// output lines become messages with an empty ID; status messages keep their
// layer ID and bytes. It returns the last output line.
func readMessages(ctx context.Context, r io.Reader, progress func(backend.ImageProgress)) (string, error) {
	dec := json.NewDecoder(r)
	var last string
	for {
		var msg jsonstream.Message
		if err := dec.Decode(&msg); err != nil {
			if errors.Is(err, io.EOF) {
				return last, nil
			}
			if ctx.Err() != nil {
				return last, ctx.Err()
			}
			return last, fmt.Errorf("read progress: %w", err)
		}
		if msg.Error != nil {
			return last, errors.New(msg.Error.Message)
		}
		for _, line := range strings.Split(msg.Stream, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				last = line
				if progress != nil {
					progress(backend.ImageProgress{Status: line})
				}
			}
		}
		if msg.Status == "" {
			continue
		}
		p := backend.ImageProgress{ID: msg.ID, Status: msg.Status}
		if msg.Progress != nil {
			p.Current, p.Total = msg.Progress.Current, msg.Progress.Total
		}
		if msg.ID == "" {
			last = msg.Status
		}
		if progress != nil {
			progress(p)
		}
	}
}

func (b *Backend) Create(ctx context.Context, spec backend.Spec) (string, error) {
	cfg := &container.Config{
		Image:    spec.Image,
		Hostname: spec.Hostname,
		Env:      envList(spec.Env),
		Labels:   spec.Labels,
	}
	if spec.Cmd != nil {
		cfg.Cmd = spec.Cmd
	}
	if spec.Entrypoint != nil {
		cfg.Entrypoint = spec.Entrypoint
	}
	hc := &container.HostConfig{
		Runtime:       spec.Runtime,
		ShmSize:       spec.ShmSizeBytes,
		Tmpfs:         spec.Tmpfs,
		RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		Init:          &spec.Init,
		Resources: container.Resources{
			NanoCPUs: int64(spec.CPUs * 1e9),
			Memory:   spec.MemoryBytes,
		},
	}
	if spec.Helper || spec.NoRestart {
		hc.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
	}
	if spec.Helper {
		hc.NetworkMode = "none"
	}
	for _, v := range spec.Volumes {
		hc.Mounts = append(hc.Mounts, mount.Mount{
			Type: mount.TypeVolume, Source: v.Name, Target: v.Target,
			VolumeOptions: &mount.VolumeOptions{Labels: spec.Labels, NoCopy: v.NoCopy},
		})
	}
	if len(spec.LoopbackPorts) > 0 {
		cfg.ExposedPorts = network.PortSet{}
		hc.PortBindings = network.PortMap{}
		for _, p := range spec.LoopbackPorts {
			port, ok := network.PortFrom(uint16(p), network.TCP)
			if !ok {
				return "", fmt.Errorf("invalid port %d", p)
			}
			cfg.ExposedPorts[port] = struct{}{}
			hc.PortBindings[port] = []network.PortBinding{{HostIP: netip.MustParseAddr("127.0.0.1")}}
		}
	}
	res, err := b.cli.ContainerCreate(ctx, client.ContainerCreateOptions{Name: spec.Name, Config: cfg, HostConfig: hc})
	if err != nil {
		return "", callErr(err)
	}
	for _, w := range res.Warnings {
		slog.Warn("docker create", "container", spec.Name, "warning", w)
	}
	return res.ID, nil
}

func (b *Backend) Start(ctx context.Context, id string) error {
	_, err := b.cli.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return callErr(err)
}

func (b *Backend) Stop(ctx context.Context, id string, grace time.Duration) error {
	secs := int(grace / time.Second)
	_, err := b.cli.ContainerStop(ctx, id, client.ContainerStopOptions{Timeout: &secs})
	return mapErr(err)
}

func (b *Backend) SetRestart(ctx context.Context, id string, restart bool) error {
	p := container.RestartPolicy{Name: container.RestartPolicyDisabled}
	if restart {
		p.Name = container.RestartPolicyUnlessStopped
	}
	_, err := b.cli.ContainerUpdate(ctx, id, client.ContainerUpdateOptions{RestartPolicy: &p})
	return mapErr(err)
}

func (b *Backend) Remove(ctx context.Context, id string) error {
	b.cgroups.forget(id)
	_, err := b.cli.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
	return mapErr(err)
}

func (b *Backend) Inspect(ctx context.Context, id string) (backend.Container, error) {
	res, err := b.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return backend.Container{}, mapErr(err)
	}
	c := res.Container
	out := backend.Container{ID: c.ID, Name: strings.TrimPrefix(c.Name, "/"), ImageID: c.Image}
	if c.Config != nil {
		out.Image = c.Config.Image
		out.Labels = c.Config.Labels
		out.Env = envMap(c.Config.Env)
	}
	if c.HostConfig != nil {
		out.Runtime = c.HostConfig.Runtime
		out.RestartPolicy = string(c.HostConfig.RestartPolicy.Name)
	}
	if c.State != nil {
		out.Running = c.State.Running
		out.Status = string(c.State.Status)
		out.ExitCode = c.State.ExitCode
		out.OOMKilled = c.State.OOMKilled
		out.Error = c.State.Error
		out.StartedAt, _ = time.Parse(time.RFC3339Nano, c.State.StartedAt)
	}
	if t, err := time.Parse(time.RFC3339Nano, c.Created); err == nil {
		out.CreatedAt = t
	}
	for _, m := range c.Mounts {
		if m.Type == mount.TypeVolume {
			out.Volumes = append(out.Volumes, m.Name)
		}
	}
	return out, nil
}

func (b *Backend) List(ctx context.Context, labels map[string]string) ([]backend.Container, error) {
	f := client.Filters{}
	for k, v := range labels {
		f.Add("label", k+"="+v)
	}
	res, err := b.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]backend.Container, 0, len(res.Items))
	for _, s := range res.Items {
		name := ""
		if len(s.Names) > 0 {
			name = strings.TrimPrefix(s.Names[0], "/")
		}
		out = append(out, backend.Container{
			ID:        s.ID,
			Name:      name,
			Image:     s.Image,
			ImageID:   s.ImageID,
			Labels:    s.Labels,
			Running:   s.State == container.StateRunning,
			Status:    string(s.State),
			CreatedAt: time.Unix(s.Created, 0).UTC(),
		})
	}
	return out, nil
}

func (b *Backend) RemoveVolumes(ctx context.Context, labels map[string]string) error {
	f := client.Filters{}
	for k, v := range labels {
		f.Add("label", k+"="+v)
	}
	res, err := b.cli.VolumeList(ctx, client.VolumeListOptions{Filters: f})
	if err != nil {
		return mapErr(err)
	}
	var errs []error
	for _, v := range res.Items {
		if _, err := b.cli.VolumeRemove(ctx, v.Name, client.VolumeRemoveOptions{Force: true}); err != nil && !cerrdefs.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("remove volume %s: %w", v.Name, mapErr(err)))
		}
	}
	return errors.Join(errs...)
}

func (b *Backend) Logs(ctx context.Context, id string, tail int) (io.ReadCloser, error) {
	opts := client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: "all"}
	if tail > 0 {
		opts.Tail = strconv.Itoa(tail)
	}
	rc, err := b.cli.ContainerLogs(ctx, id, opts)
	if err != nil {
		return nil, mapErr(err)
	}
	pr, pw := io.Pipe()
	go func() {
		_, err := stdcopy.StdCopy(pw, pw, rc)
		rc.Close()
		pw.CloseWithError(err)
	}()
	return pr, nil
}

// Dial connects to the loopback port the engine published for port. When that
// fails (the engine runs on another host or in another network namespace) it
// tries the container address on its networks.
func (b *Backend) Dial(ctx context.Context, id string, port int) (net.Conn, error) {
	res, err := b.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return nil, mapErr(err)
	}
	c := res.Container
	if c.State == nil || !c.State.Running {
		return nil, backend.ErrNotRunning
	}
	var addrs []string
	if c.NetworkSettings != nil {
		if p, ok := network.PortFrom(uint16(port), network.TCP); ok {
			for _, pb := range c.NetworkSettings.Ports[p] {
				if pb.HostPort == "" {
					continue
				}
				ip := "127.0.0.1"
				if pb.HostIP.IsValid() && !pb.HostIP.IsUnspecified() {
					ip = pb.HostIP.String()
				}
				addrs = append(addrs, net.JoinHostPort(ip, pb.HostPort))
			}
		}
		for _, ep := range c.NetworkSettings.Networks {
			if ep != nil && ep.IPAddress.IsValid() {
				addrs = append(addrs, net.JoinHostPort(ep.IPAddress.String(), strconv.Itoa(port)))
			}
		}
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("container port %d is not reachable: no published port and no address", port)
	}
	var errs []error
	for _, a := range addrs {
		d := net.Dialer{Timeout: 3 * time.Second}
		conn, err := d.DialContext(ctx, "tcp", a)
		if err == nil {
			return conn, nil
		}
		errs = append(errs, err)
	}
	return nil, fmt.Errorf("dial container port %d: %w", port, errors.Join(errs...))
}

func envList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func envMap(list []string) map[string]string {
	m := make(map[string]string, len(list))
	for _, kv := range list {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

// callErr is mapErr for a create or a start call, which the engine can finish later: an error without an answer of the
// engine wraps backend.ErrUnavailable. This is also an answer that ends in the middle, and a 503.
func callErr(err error) error {
	if mapped := mapErr(err); mapped == nil || errors.Is(mapped, backend.ErrUnavailable) || refused(err) {
		return mapped
	}
	return fmt.Errorf("%w: %w", backend.ErrUnavailable, err)
}

// refused reports whether err is a status of the engine that says that it does not do the call.
func refused(err error) bool {
	for _, is := range []func(error) bool{cerrdefs.IsInvalidArgument, cerrdefs.IsUnauthorized, cerrdefs.IsPermissionDenied, cerrdefs.IsNotFound,
		cerrdefs.IsConflict, cerrdefs.IsInternal, cerrdefs.IsNotImplemented, cerrdefs.IsResourceExhausted} {
		if is(err) {
			return true
		}
	}
	return false
}

// mapErr wraps engine errors into the backend sentinels, keeping the message.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case cerrdefs.IsNotFound(err):
		return fmt.Errorf("%w: %v", backend.ErrNotFound, err)
	case client.IsErrConnectionFailed(err):
		return fmt.Errorf("%w: %v", backend.ErrUnavailable, err)
	case cerrdefs.IsConflict(err):
		if strings.Contains(err.Error(), "is not running") || strings.Contains(err.Error(), "is paused") {
			return fmt.Errorf("%w: %v", backend.ErrNotRunning, err)
		}
		return fmt.Errorf("%w: %v", backend.ErrConflict, err)
	}
	return err
}
