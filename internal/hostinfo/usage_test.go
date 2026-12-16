package hostinfo

import (
	"os"
	"runtime"
	"testing"
	"time"
)

func TestParseCPUStat(t *testing.T) {
	data := []byte("cpu  100 5 50 800 20 3 2 0 10 0\ncpu0 50 2 25 400 10 1 1 0 5 0\n")
	busy, total, ok := parseCPUStat(data)
	if !ok || total != 980 || busy != 160 {
		t.Fatalf("busy %v total %v ok %v, want 160 980", busy, total, ok)
	}
	if _, _, ok := parseCPUStat([]byte("intr 1 2 3")); ok {
		t.Fatal("a file without the cpu line must fail")
	}
}

func TestParseMeminfo(t *testing.T) {
	data := []byte("MemTotal:       16318412 kB\nMemFree:          512000 kB\nMemAvailable:    8159206 kB\nBuffers: 1 kB\n")
	total, avail, ok := parseMeminfo(data)
	if !ok || total != 16318412<<10 || avail != 8159206<<10 {
		t.Fatalf("total %d avail %d ok %v", total, avail, ok)
	}
	if _, _, ok := parseMeminfo([]byte("MemTotal: 1 kB\n")); ok {
		t.Fatal("old kernels without MemAvailable must fail")
	}
}

func TestParseLoadavg(t *testing.T) {
	l1, l5, l15, ok := parseLoadavg([]byte("0.52 1.25 2.00 2/811 123456\n"))
	if !ok || l1 != 0.52 || l5 != 1.25 || l15 != 2 {
		t.Fatalf("%v %v %v %v", l1, l5, l15, ok)
	}
}

func TestParseNetDev(t *testing.T) {
	data := []byte(`Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 9000000     100    0    0    0     0          0         0  9000000     100    0    0    0     0       0          0
  eth0: 1000        10    0    0    0     0          0         0     2000      20    0    0    0     0       0          0
 wlan0: 500          5    0    0    0     0          0         0      700       7    0    0    0     0       0          0
docker0: 77        1    0    0    0     0          0         0       77       1    0    0    0     0       0          0
vethab12: 88       1    0    0    0     0          0         0       88       1    0    0    0     0       0          0
`)
	rx, tx, ok := parseNetDev(data)
	if !ok || rx != 1500 || tx != 2700 {
		t.Fatalf("rx %d tx %d ok %v, want 1500 2700", rx, tx, ok)
	}
}

func TestParseProcStat(t *testing.T) {
	st, ok := ParseProcStat("4242 (containerd-shim) S 1 4242 4242 0 -1 4194560 3000 0 0 0 150 50 0 0 20 0 12 0 9000 1 2 3\n")
	if !ok || st != (ProcStat{PID: 4242, Comm: "containerd-shim", State: "S", PPID: 1, Ticks: 200}) {
		t.Fatalf("%+v %v", st, ok)
	}
	st, ok = ParseProcStat("7 (a) b) (c) R 1 7 7 0 -1 0 0 0 0 0 7 3 0 0 20 0 1 0 1 1 1")
	if !ok || st.Comm != "a) b) (c" || st.Ticks != 10 || st.State != "R" {
		t.Fatalf("name with parentheses: %+v %v", st, ok)
	}
	for _, bad := range []string{"", "(x) S", "x (y) S 1 2", "1 (y) S 1 1 1 1 1 1 1 1 1 1 a b"} {
		if _, ok := ParseProcStat(bad); ok {
			t.Errorf("%q must fail", bad)
		}
	}
}

func TestEngineProcess(t *testing.T) {
	for _, c := range []string{"dockerd", "containerd", "containerd-shim", "runsc", "runsc-gofer", "docker-proxy"} {
		if !EngineProcess(c) {
			t.Errorf("%s is an engine process", c)
		}
	}
	for _, c := range []string{"exe", "bash", "Xvnc", "knoll"} {
		if EngineProcess(c) {
			t.Errorf("%s is not an engine process", c)
		}
	}
}

func TestReadThisMachine(t *testing.T) {
	u := Read(os.TempDir())
	if u.MemTotal <= 0 || u.DiskTotal <= 0 || u.DiskFree <= 0 || u.DiskFree > u.DiskTotal {
		t.Fatalf("usage %+v", u)
	}
	if runtime.GOOS != "windows" && u.Uptime <= 0 {
		t.Fatalf("uptime %v", u.Uptime)
	}
	if runtime.GOOS == "linux" && (!u.CPUOK || !u.LoadOK || !u.NetOK || u.MemAvailable <= 0) {
		t.Fatalf("linux usage %+v", u)
	}
	if runtime.GOOS == "darwin" && (u.CPUOK || !u.LoadOK || u.MemAvailable <= 0 || u.MemAvailable > u.MemTotal) {
		t.Fatalf("darwin usage %+v", u)
	}
	p := Self()
	if p.RSS <= 0 || p.CPU <= 0 {
		t.Fatalf("self %+v", p)
	}
	var s EngineScanner
	_, _, ok := s.Read(time.Now())
	if ok != (runtime.GOOS == "linux") {
		t.Fatalf("engine scan ok %v on %s", ok, runtime.GOOS)
	}
}
