package runner

import (
	"bytes"
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/hostinfo"
	"github.com/mburakdonmez/knoll/internal/model"
)

const (
	defaultProcesses = 20
	maxProcesses     = 200
	processesTimeout = 15 * time.Second
	maxProcessOutput = 8 << 20
	// procHZ is USER_HZ, the unit of the CPU ticks in /proc/[pid]/stat.
	procHZ = 100
)

// processScript reads the stat line of every process twice, 1 s apart,
// each time right after /proc/uptime, so both reads of a process are about
// 1 s apart. Then it reads the uid, resident memory and command line of each
// process, and /etc/passwd. It needs sh, cat and sleep (busybox has them).
const processScript = `snap() {
  read -r up _ < /proc/uptime && printf '#up %s\n' "$up"
  for d in /proc/[0-9]*; do
    { read -r st < "$d/stat"; } 2>/dev/null && printf '#s %s\n' "$st"
  done
}
printf '#self %s\n' "$$"
snap; sleep 1; printf '#next\n'; snap
for d in /proc/[0-9]*; do
  u= r=
  { while read -r k v _; do case $k in Uid:) u=$v;; VmRSS:) r=$v;; esac; done < "$d/status"; } 2>/dev/null
  printf '#u %s %s %s\n' "${d#/proc/}" "$u" "$r"
  printf '#c %s ' "${d#/proc/}"; cat "$d/cmdline" 2>/dev/null; echo
done
printf '#passwd\n'; cat /etc/passwd 2>/dev/null; exit 0`

// Processes is GET /api/v1/metrics/dens/{id}/processes: the processes of
// a running den by CPU, read with one exec as root. It is not a use of
// the den.
func (r *Runner) Processes(ctx context.Context, id string, limit int) (model.ProcessList, error) {
	if limit < 0 || limit > maxProcesses {
		return model.ProcessList{}, badRequest("limit must be between 1 and %d", maxProcesses)
	}
	if limit == 0 {
		limit = defaultProcesses
	}
	rec, be, err := r.running(ctx, id)
	if err != nil {
		return model.ProcessList{}, err
	}
	out := &capped{max: maxProcessOutput}
	res, err := be.Exec(ctx, rec.ContainerID, backend.ExecOptions{
		Cmd: []string{"/bin/sh", "-c", processScript}, User: "0", Stdout: out, Timeout: processesTimeout,
	})
	if err != nil {
		return model.ProcessList{}, err
	}
	if res.TimedOut {
		return model.ProcessList{}, errorf(model.ErrUnavailable, "the process list of den %s took longer than %s", rec.Name, processesTimeout)
	}
	list := parseProcesses(out.buf.Bytes())
	list.At = r.now().UTC()
	if len(list.Processes) > limit {
		list.Processes = list.Processes[:limit]
	}
	return list, nil
}

// parseProcesses turns the output of processScript into a list by CPU,
// then memory.
func parseProcesses(data []byte) model.ProcessList {
	body, passwd, _ := bytes.Cut(data, []byte("\n#passwd\n"))
	users := map[string]string{}
	for _, line := range strings.Split(string(passwd), "\n") {
		if f := strings.Split(line, ":"); len(f) >= 3 && f[0] != "" {
			if _, ok := users[f[2]]; !ok {
				users[f[2]] = f[0]
			}
		}
	}
	first, second := map[int]uint64{}, map[int]uint64{}
	procs := map[int]*model.ProcessUsage{}
	ppid := map[int]int{}
	var up1, up2 float64
	self, pass := -1, 1
	for _, rec := range bytes.Split(append([]byte("\n"), body...), []byte("\n#")) {
		tag, rest, _ := strings.Cut(string(rec), " ")
		switch tag {
		case "self":
			self, _ = strconv.Atoi(strings.TrimSpace(rest))
		case "next":
			pass = 2
		case "up":
			up, _ := strconv.ParseFloat(strings.TrimSpace(rest), 64)
			if pass == 1 {
				up1 = up
			} else {
				up2 = up
			}
		case "s":
			st, ok := hostinfo.ParseProcStat(rest)
			if !ok {
				continue
			}
			ppid[st.PID] = st.PPID
			if pass == 1 {
				first[st.PID] = st.Ticks
				continue
			}
			second[st.PID] = st.Ticks
			procs[st.PID] = &model.ProcessUsage{PID: st.PID, Name: st.Comm, State: st.State, Command: "[" + st.Comm + "]"}
		case "u":
			f := strings.Fields(rest)
			if len(f) < 2 {
				continue
			}
			pid, _ := strconv.Atoi(f[0])
			p := procs[pid]
			if p == nil {
				continue
			}
			p.User = f[1]
			if name, ok := users[f[1]]; ok {
				p.User = name
			}
			if len(f) >= 3 {
				kb, _ := strconv.ParseInt(f[2], 10, 64)
				p.Memory = kb << 10
			}
		case "c":
			pidText, cmd, _ := strings.Cut(rest, " ")
			pid, _ := strconv.Atoi(pidText)
			p := procs[pid]
			cmd = strings.TrimRight(cmd, "\n\x00")
			if p == nil || cmd == "" {
				continue
			}
			p.Command = strings.ToValidUTF8(strings.ReplaceAll(cmd, "\x00", " "), "\uFFFD")
		}
	}
	// The list leaves out the script itself, its children (sleep, cat) and
	// the exec wrapper that started it (timeout).
	delete(procs, self)
	for pid, parent := range ppid {
		if parent == self {
			delete(procs, pid)
		}
	}
	if p := procs[ppid[self]]; p != nil && strings.Contains(p.Command, "snap()") {
		delete(procs, p.PID)
	}
	dt := up2 - up1
	if dt <= 0 {
		dt = 1
	}
	list := model.ProcessList{Total: len(procs), Processes: make([]model.ProcessUsage, 0, len(procs))}
	for pid, p := range procs {
		if t0, ok := first[pid]; ok && second[pid] >= t0 {
			p.CPU = float64(second[pid]-t0) / procHZ / dt
		}
		list.Processes = append(list.Processes, *p)
	}
	slices.SortFunc(list.Processes, func(a, b model.ProcessUsage) int {
		if c := cmp.Compare(b.CPU, a.CPU); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Memory, a.Memory); c != 0 {
			return c
		}
		return cmp.Compare(a.PID, b.PID)
	})
	return list
}
