package docker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// The shell parts of a terminal. ptyProc defines two functions. st prints the start time of the process $1 (field 22 of
// its stat, after a program name that can have spaces). same tells if the process $1 still is the one that started at $2:
// a den can use a process id again.
const (
	ptyProc = `st() { read -r s </proc/$1/stat && s=${s##*) } && set -- $s && case $1 in Z|X) false ;; *) echo ${20} ;; esac; } 2>/dev/null; ` +
		`same() { [ -n "$2" ] && [ "$(st $1)" = "$2" ]; }; `
	ptyShell = `if [ -x /bin/bash ]; then exec /bin/bash -l; fi; exec /bin/sh -l`
)

// ptyEngine is a terminal on the pseudo terminal of the engine. Its first line is "knoll-pty ok <pid> <start time>".
const ptyEngine = ptyProc + `echo "knoll-pty ok $$ $(st $$)"; ` + ptyShell

// ptyScript is a terminal without a pseudo terminal of the engine: script of util-linux makes it in the den.
// $1 rows, $2 columns, $3 ptyInner. stderr: "knoll-pty ok <shell pid> <start time> <script pid> <start time> /dev/pts/<n>",
// or "knoll-pty noscript".
const ptyScript = `case $(script --version 2>/dev/null; script --help 2>/dev/null; command -v stty && command -v tty && echo tools) in
*util-linux*--command*--flush*--quiet*tools) ;; *) echo "knoll-pty noscript" >&2; exit 127 ;; esac
exec 3>&2; exec script -qfc "exec /bin/sh -c '$3' sh $$ $1 $2" /dev/null`

// ptyInner runs on the new pseudo terminal. It has no single quote, because ptyScript puts it between two. $1 is the
// process id of script. Some versions of script turn the echo off when their stdin is not a terminal.
const ptyInner = ptyProc + `stty rows $2 cols $3 echo && t=$(tty) || exit 1; ` +
	`echo "knoll-pty ok $$ $(st $$) $1 $(st $1) $t" >&3; exec 3>&-; ` + ptyShell

// ptyResize sets the size, but only while the shell of the terminal runs: a later terminal can get the same path.
// $1 and $2 are the shell, $3 is the path, $4 rows, $5 columns.
const ptyResize = ptyProc + `same $1 $2 && exec stty -F $3 rows $4 cols $5`

// ptyJobs defines jobs: it gives the hangup to the process group in front of the terminal of a shell. $1 is the stat of the
// shell, and its field 8 is that group. Some releases of gVisor write 0 there: then each group in the session gets the
// hangup, but not when the shell is bash, which does that itself and knows the jobs after disown. The group of the shell
// gets nothing here. The stat of a process of the group, read directly before the signal, shows that the group is in the
// session. A stat with more than one line does not count.
const ptyJobs = `jobs() {
  p=$1; set -- ${1##*) }; own=$3 sid=$4 g=$6 sent=
  [ "$g" = "$own" ] && return
  [ "$g" -gt 1 ] || case $p in *"(bash) "*) return ;; *) g= ;; esac
  for f in /proc/${g:-self}/stat /proc/[0-9]*/stat; do # the leader of the group can be gone
    { read -r s && ! read -r x; } <$f && set -- ${s##*) } && [ "$4" = "$sid" ] && [ "$3" = "${g:-$3}" ] && [ "$3" != "$own" ] && [ "$3" -gt 1 ] || continue
    case "$sent " in *" $3 "*) continue ;; esac
    kill -HUP -$3; kill -CONT -$3; sent="$sent $3" # dash takes no -- here
    [ -z "$g" ] || return
  done
} 2>/dev/null
`

// ptyHangup ends the shell ($1 $2) as a closed terminal window does, and waits for it and for script ($3 $4, or nothing).
// The jobs get the hangup after the shell, so that it starts no next command: dash and busybox sh leave that to the kernel,
// and gVisor does not do it. After about 3 s it ends a shell that ignores the hangup: script ends its shell itself. What
// still runs after that gets SIGKILL, for example script 2.31 under gVisor.
const ptyHangup = ptyProc + ptyJobs + `if { read -r stat </proc/$1/stat; } 2>/dev/null && same $1 $2; then
  kill -HUP $1; kill -CONT $1; jobs "$stat"
fi
n=0; while same $1 $2 || same "$3" "$4"; do
  case $n in
  30) if [ -n "$3" ]; then same $3 $4 && kill -TERM $3; else kill -KILL $1; fi ;;
  45) same "$3" "$4" && kill -KILL $3; same $1 $2 && kill -KILL $1 ;;
  60) exit 1 ;;
  esac
  n=$((n+1)); sleep 0.1 2>/dev/null || sleep 1
done`

const (
	ptyPrefix        = "knoll-pty "
	ptyResizeTimeout = 10 * time.Second
	ptyHangupTimeout = 10 * time.Second
	// ptyLate is the time limit of an open whose client left: until then, a late status line still gives a hangup.
	ptyLate = 2 * time.Minute
)

// ptyStatus is the status line after its prefix. The den is not trusted: nothing else passes.
var ptyStatus = regexp.MustCompile(`^ok ([2-9]|[1-9][0-9]{1,9}) ([0-9]{1,20})(?: ([2-9]|[1-9][0-9]{1,9}) ([0-9]{1,20}) (/dev/pts/[0-9]{1,10}))?$`)

// errNoScript: the den has no script of util-linux that can start a terminal.
var errNoScript = errors.New("no script of util-linux")

// PTY waits for the terminal at most forwardHandshake and only while ctx lives. The open itself goes on after that: only
// the status line tells which process gets the hangup.
func (b *Backend) PTY(ctx context.Context, id string, opts backend.PTYOptions) (backend.PTY, error) {
	if opts.Rows <= 0 || opts.Cols <= 0 {
		opts.Cols, opts.Rows = 80, 24
	}
	asked, cancel := context.WithTimeoutCause(ctx, forwardHandshake, fmt.Errorf("terminal: no answer in %s", forwardHandshake))
	defer cancel()
	type result struct {
		p   *pty
		err error
	}
	done := make(chan result)
	go func() {
		open, stop := context.WithTimeout(context.WithoutCancel(ctx), ptyLate)
		defer stop()
		p, err := b.openPTY(open, asked, id, opts)
		select {
		case done <- result{p, err}:
		case <-asked.Done(): // nobody waits
			if err == nil {
				_ = p.Close()
			}
		}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return nil, r.err
		}
		return r.p, nil
	case <-asked.Done():
		return nil, context.Cause(asked)
	}
}

// openPTY opens the terminal until ctx ends. asked ends when nobody waits for it any more.
func (b *Backend) openPTY(ctx, asked context.Context, id string, opts backend.PTYOptions) (*pty, error) {
	if opts.GVisor {
		p, err := b.scriptPTY(ctx, id, opts)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, errNoScript) && !errors.Is(err, errEnded) {
			return nil, err
		}
		cause := err
		// An exec with a TTY in a gVisor container can block OrbStack 2.3.2, so it never starts there.
		info, err := b.Info(ctx)
		if err != nil {
			return nil, err
		}
		if info.OperatingSystem == "OrbStack" {
			if !errors.Is(cause, errNoScript) {
				return nil, fmt.Errorf("%w: %w", backend.ErrNoTerminal, cause)
			}
			return nil, fmt.Errorf("%w: on OrbStack, the terminal of a gVisor den needs the program script of util-linux, and this den has none that works. "+
				"Install util-linux in the den, use knoll den exec, or clone the den to the built-in runtime (knoll den clone <den> --runtime builtin)", backend.ErrNoTerminal)
		}
	}
	if asked.Err() != nil {
		return nil, context.Cause(asked)
	}
	return b.enginePTY(ctx, id, opts)
}

func (b *Backend) scriptPTY(ctx context.Context, id string, opts backend.PTYOptions) (*pty, error) {
	c, status, err := b.execStatus(ctx, id, "terminal", "", ptyPrefix, client.ExecCreateOptions{
		User: opts.User, WorkingDir: opts.Workdir, Env: envList(opts.Env),
		Cmd: []string{"/bin/sh", "-c", ptyScript, "sh", strconv.Itoa(opts.Rows), strconv.Itoa(opts.Cols), ptyInner},
	})
	if err != nil {
		return nil, err
	}
	m := ptyStatus.FindStringSubmatch(status)
	if m == nil || m[5] == "" {
		c.hj.Close()
		if status == "noscript" {
			return nil, errNoScript
		}
		return nil, fmt.Errorf("terminal: unexpected answer %.100q", status)
	}
	p := b.newPTY(id, opts, c.hj, &c.dm)
	p.shell, p.script, p.path = m[1:3], m[3:5], m[5]
	return p, nil
}

func (b *Backend) enginePTY(ctx context.Context, id string, opts backend.PTYOptions) (*pty, error) {
	size := client.ConsoleSize{Height: uint(opts.Rows), Width: uint(opts.Cols)}
	cr, err := b.cli.ExecCreate(ctx, id, client.ExecCreateOptions{
		User: opts.User, WorkingDir: opts.Workdir, Env: envList(opts.Env),
		Cmd: []string{"/bin/sh", "-c", ptyEngine},
		TTY: true, ConsoleSize: size,
		AttachStdin: true, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		return nil, mapErr(err)
	}
	att, err := b.cli.ExecAttach(ctx, cr.ID, client.ExecAttachOptions{TTY: true, ConsoleSize: size})
	if err != nil {
		return nil, mapErr(err)
	}
	p := b.newPTY(id, opts, att.HijackedResponse, att.Reader)
	p.execID = cr.ID

	stop := context.AfterFunc(ctx, func() { _ = att.Conn.SetReadDeadline(time.Unix(1, 0)) })
	raw, err := att.Reader.ReadSlice('\n') // at most the buffer of the reader: the den is not trusted
	line := string(raw)
	if !stop() {
		att.Close()
		return nil, ctx.Err()
	}
	full := errors.Is(err, bufio.ErrBufferFull)
	if err != nil && !full && !errors.Is(err, io.EOF) {
		att.Close()
		return nil, fmt.Errorf("terminal: %w", err)
	}
	status, ok := strings.CutPrefix(strings.TrimRight(line, "\r\n"), ptyPrefix)
	if !ok || full { // for example the error of an engine that could not start the shell
		p.r = io.MultiReader(strings.NewReader(line), att.Reader)
	} else if m := ptyStatus.FindStringSubmatch(status); m != nil {
		p.shell = m[1:3]
	}
	return p, nil
}

// pty is one open terminal.
type pty struct {
	b    *Backend
	id   string // container
	user string
	hj   client.HijackedResponse

	execID string   // the exec with a TTY; "" when script made the pseudo terminal
	shell  []string // process id and start time of the login shell; nil when not known
	script []string // the same of script
	path   string   // the pseudo terminal that script made

	readMu sync.Mutex
	r      io.Reader // terminal output

	ctx       context.Context // ends at Close
	cancel    context.CancelFunc
	closeOnce sync.Once

	mu       sync.Mutex
	ended    bool   // the stream ended: the shell is gone
	size     [2]int // the last size that somebody asked for: columns, rows
	resizing bool   // resizeLoop runs
}

func (b *Backend) newPTY(id string, opts backend.PTYOptions, hj client.HijackedResponse, r io.Reader) *pty {
	ctx, cancel := context.WithCancel(context.Background())
	return &pty{b: b, id: id, user: opts.User, hj: hj, r: r, ctx: ctx, cancel: cancel, size: [2]int{opts.Cols, opts.Rows}}
}

func (p *pty) Read(buf []byte) (int, error) {
	p.readMu.Lock()
	defer p.readMu.Unlock()
	if p.ctx.Err() != nil {
		return 0, net.ErrClosed
	}
	n, err := p.r.Read(buf)
	if errors.Is(err, io.EOF) {
		p.mu.Lock()
		p.ended = true
		p.mu.Unlock()
	}
	return n, err
}

func (p *pty) Write(buf []byte) (int, error) { return p.hj.Conn.Write(buf) }

// Close gives the shell a hangup, waits until it ended (at most ptyHangupTimeout) and ends the stream. The stream ends
// last: script writes Ctrl-D into the terminal when its stdin ends, and an engine keeps the shell of a TTY that lost its
// client. The output that comes until then goes away, so that script does not wait for a reader.
func (p *pty) Close() error {
	p.closeOnce.Do(func() {
		p.cancel()
		defer p.hj.Close()
		_ = p.hj.Conn.SetDeadline(time.Unix(1, 0)) // ends a Read and a Write that wait
		p.readMu.Lock()
		defer p.readMu.Unlock()
		p.mu.Lock()
		ended := p.ended
		p.mu.Unlock()
		if ended || p.shell == nil {
			return
		}
		_ = p.hj.Conn.SetReadDeadline(time.Time{})
		go func() { _, _ = io.Copy(io.Discard, p.hj.Reader) }()
		ctx, cancel := context.WithTimeout(context.Background(), ptyHangupTimeout)
		defer cancel()
		if err := p.exec(ctx, ptyHangup, append(p.shell[:2:2], p.script...)...); err != nil {
			slog.Debug("terminal hangup", "container", p.id, "err", err)
		}
	})
	return nil
}

// Resize of a terminal of script returns at once. resizeLoop sets the size.
func (p *pty) Resize(ctx context.Context, cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("invalid terminal size %dx%d", cols, rows)
	}
	if p.execID != "" {
		_, err := p.b.cli.ExecResize(ctx, p.execID, client.ExecResizeOptions{Height: uint(rows), Width: uint(cols)})
		return mapErr(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	size := [2]int{cols, rows}
	if p.size == size {
		return nil
	}
	p.size = size
	if !p.resizing {
		p.resizing = true
		go p.resizeLoop()
	}
	return nil
}

// resizeLoop runs one exec at a time until the terminal has the last size that Resize got.
func (p *pty) resizeLoop() {
	var set [2]int
	for {
		p.mu.Lock()
		size := p.size
		if size == set || p.ended || p.ctx.Err() != nil {
			p.resizing = false
			p.mu.Unlock()
			return
		}
		p.mu.Unlock()
		ctx, cancel := context.WithTimeout(p.ctx, ptyResizeTimeout)
		err := p.exec(ctx, ptyResize, p.shell[0], p.shell[1], p.path, strconv.Itoa(size[1]), strconv.Itoa(size[0]))
		cancel()
		set = size
		if err != nil {
			slog.Debug("terminal resize", "container", p.id, "err", err)
			p.mu.Lock()
			if p.size == size { // the same size can come again
				p.size, set = [2]int{}, [2]int{}
			}
			p.mu.Unlock()
		}
	}
}

// exec runs a shell script in the den as the user of the terminal, never as root for the terminal of another user.
func (p *pty) exec(ctx context.Context, script string, args ...string) error {
	res, err := p.b.Exec(ctx, p.id, backend.ExecOptions{Cmd: append([]string{"/bin/sh", "-c", script, "sh"}, args...), User: p.user})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit code %d", res.ExitCode)
	}
	return err
}
