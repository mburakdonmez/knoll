package docker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadCgroup(t *testing.T) {
	dir := t.TempDir()
	cgroupRoot, procRoot = filepath.Join(dir, "cg"), filepath.Join(dir, "proc")
	t.Cleanup(func() { cgroupRoot, procRoot = "/sys/fs/cgroup", "/proc" })
	const path = "/system.slice/docker-abc123.scope"
	write := func(p, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cg := filepath.Join(cgroupRoot, path)
	// Values of a gVisor den on a WSL test machine (docker stats: 337.1 MiB, 1.26 GB / 454 kB, 15.8 MB / 419 MB, 59).
	write(filepath.Join(cg, "cpu.stat"), "usage_usec 934086708\nuser_usec 1\n")
	write(filepath.Join(cg, "memory.current"), "361402368\n")
	write(filepath.Join(cg, "memory.max"), "1073741824\n")
	write(filepath.Join(cg, "memory.stat"), "anon 16044032\ninactive_file 8163328\n")
	write(filepath.Join(cg, "pids.current"), "59\n")
	write(filepath.Join(cg, "io.stat"), "8:32 rbytes=0 wbytes=16384 rios=0 wios=4\n8:48 rbytes=15785984 wbytes=419430400 rios=809 wios=111\n")
	write(filepath.Join(procRoot, "42", "cgroup"), "0::"+path+"\n")
	write(filepath.Join(procRoot, "42", "net", "dev"), `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo:       5       0    0    0    0     0          0         0        7       0    0    0    0     0       0          0
  eth0: 1259867338   23337    0    0    0     0          0         0   454098    6865    0    0    0     0       0          0
`)
	e := &cgroupEntry{pid: 42, dir: cg, cgLine: path}
	st, err := readCgroup(e)
	if err != nil {
		t.Fatal(err)
	}
	if st.CPUTotal != 934086708000 || st.WorkingSet() != 361402368-8163328 || st.MemLimit != 1<<30 || st.PIDs != 59 ||
		st.BlockRead != 15785984 || st.BlockWrite != 419430400+16384 || st.NetRx != 1259867338 || st.NetTx != 454098 {
		t.Fatalf("%+v", st)
	}
	if mib := float64(st.WorkingSet()) / (1 << 20); mib < 336.5 || mib > 337.5 {
		t.Fatalf("working set %.1f MiB, docker stats said 337.1 MiB", mib)
	}
	// No limit: memory.max is "max".
	write(filepath.Join(cg, "memory.max"), "max\n")
	if st, err = readCgroup(e); err != nil || st.MemLimit != 0 {
		t.Fatalf("no limit: %+v %v", st, err)
	}
	// Another process in the pid (a restart): the reader gives up.
	write(filepath.Join(procRoot, "42", "cgroup"), "0::/user.slice\n")
	if _, err := readCgroup(e); err == nil {
		t.Fatal("read a pid of another cgroup")
	}
}
