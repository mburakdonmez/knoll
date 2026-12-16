package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/moby/moby/client"

	"github.com/mburakdonmez/knoll/internal/backend"
)

// Stats reads one sample from the cgroup of a local engine, else with GET
// /containers/{id}/stats?stream=false&one-shot=true (without one-shot the engine waits about 2 s).
func (b *Backend) Stats(ctx context.Context, id string) (backend.ContainerStats, error) {
	if st, ok := b.statsLocal(ctx, id); ok {
		return st, nil
	}
	res, err := b.cli.ContainerStats(ctx, id, client.ContainerStatsOptions{})
	if err != nil {
		return backend.ContainerStats{}, mapErr(err)
	}
	defer res.Body.Close()
	return ParseStats(res.Body)
}

// statsJSON is the part of the stats response that the collector reads.
type statsJSON struct {
	Read     time.Time `json:"read"`
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"`
		} `json:"cpu_usage"`
		OnlineCPUs int `json:"online_cpus"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage int64 `json:"usage"`
		Limit int64 `json:"limit"`
		Stats struct {
			InactiveFile      int64 `json:"inactive_file"`       // cgroup v2
			TotalInactiveFile int64 `json:"total_inactive_file"` // cgroup v1
		} `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes int64 `json:"rx_bytes"`
		TxBytes int64 `json:"tx_bytes"`
	} `json:"networks"`
	PIDsStats struct {
		Current int `json:"current"`
	} `json:"pids_stats"`
	BlkioStats struct {
		IOServiceBytesRecursive []struct {
			Op    string `json:"op"`
			Value int64  `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
}

// ParseStats reads one stats response of the engine (cgroup v1 or v2).
func ParseStats(r io.Reader) (backend.ContainerStats, error) {
	var s statsJSON
	if err := json.NewDecoder(r).Decode(&s); err != nil {
		return backend.ContainerStats{}, fmt.Errorf("read container stats: %w", err)
	}
	out := backend.ContainerStats{
		Read:            s.Read,
		CPUTotal:        s.CPUStats.CPUUsage.TotalUsage,
		OnlineCPUs:      s.CPUStats.OnlineCPUs,
		MemUsage:        s.MemoryStats.Usage,
		MemInactiveFile: s.MemoryStats.Stats.InactiveFile,
		MemLimit:        s.MemoryStats.Limit,
		PIDs:            s.PIDsStats.Current,
	}
	if out.MemInactiveFile == 0 {
		out.MemInactiveFile = s.MemoryStats.Stats.TotalInactiveFile
	}
	for _, n := range s.Networks {
		out.NetRx += n.RxBytes
		out.NetTx += n.TxBytes
	}
	for _, e := range s.BlkioStats.IOServiceBytesRecursive {
		switch strings.ToLower(e.Op) {
		case "read":
			out.BlockRead += e.Value
		case "write":
			out.BlockWrite += e.Value
		}
	}
	return out, nil
}

// DiskUsage is GET /system/df for containers, images and volumes, with the
// items (verbose): one call gives the writable layer of every container.
func (b *Backend) DiskUsage(ctx context.Context) (backend.DiskUsage, error) {
	res, err := b.cli.DiskUsage(ctx, client.DiskUsageOptions{Containers: true, Images: true, Volumes: true, Verbose: true})
	if err != nil {
		return backend.DiskUsage{}, mapErr(err)
	}
	out := backend.DiskUsage{
		Images: res.Images.TotalSize, Containers: res.Containers.TotalSize, Volumes: res.Volumes.TotalSize,
		ContainerRW: make(map[string]int64, len(res.Containers.Items)),
		ImageSize:   make(map[string]int64, len(res.Images.Items)),
		VolumeSize:  make(map[string]int64, len(res.Volumes.Items)),
	}
	for _, c := range res.Containers.Items {
		out.ContainerRW[c.ID] = c.SizeRw
	}
	for _, img := range res.Images.Items {
		out.ImageSize[img.ID] = img.Size
	}
	for _, v := range res.Volumes.Items {
		if v.UsageData != nil && v.UsageData.Size >= 0 {
			out.VolumeSize[v.Name] = v.UsageData.Size
		}
	}
	return out, nil
}
