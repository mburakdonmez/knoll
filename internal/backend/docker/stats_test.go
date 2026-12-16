package docker

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mburakdonmez/knoll/internal/backend"
)

func TestParseStatsFixtures(t *testing.T) {
	for name, want := range map[string]backend.ContainerStats{
		"stats-oneshot-runc.json": {
			Read: time.Date(2026, 11, 2, 14, 29, 5, 78913329, time.UTC), CPUTotal: 21801685000, OnlineCPUs: 12,
			MemUsage: 100130816, MemInactiveFile: 96772096, MemLimit: 512 << 20,
			NetRx: 1288, NetTx: 960, BlockRead: 1654784, BlockWrite: 261095424, PIDs: 3,
		},
		"stats-oneshot-runsc.json": {
			Read: time.Date(2026, 11, 2, 14, 29, 7, 68166652, time.UTC), CPUTotal: 23383962000, OnlineCPUs: 12,
			MemUsage: 230486016, MemInactiveFile: 127356928, MemLimit: 512 << 20,
			NetRx: 892, NetTx: 210, BlockRead: 56311808, BlockWrite: 209715200, PIDs: 39,
		},
	} {
		f, err := os.Open(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseStats(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !got.Read.Equal(want.Read) {
			t.Errorf("%s: read %v, want %v", name, got.Read, want.Read)
		}
		got.Read = want.Read
		if got != want {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, want)
		}
	}
}
