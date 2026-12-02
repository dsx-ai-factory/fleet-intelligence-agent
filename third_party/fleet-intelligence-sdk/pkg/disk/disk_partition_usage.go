// Copyright 2024 Lepton AI Inc
// Source: https://github.com/leptonai/gpud

// Package disk provides utilities for disk operations.
package disk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/olekukonko/tablewriter"
	"github.com/shirou/gopsutil/v4/disk"

	pkgfile "github.com/NVIDIA/fleet-intelligence-sdk/pkg/file"
	"github.com/NVIDIA/fleet-intelligence-sdk/pkg/log"
)

type partitionCollector struct {
	list    func(context.Context, bool) ([]disk.PartitionStat, error)
	stat    func(context.Context, string) (os.FileInfo, error)
	usage   func(context.Context, string) (*Usage, error)
	metrics *partitionUsageMetrics
}

func GetPartitions(ctx context.Context, opts ...OpOption) (Partitions, error) {
	return (partitionCollector{
		list:    disk.PartitionsWithContext,
		stat:    pkgfile.StatWithTimeout,
		usage:   GetUsage,
		metrics: metricGetUsageSeconds,
	}).getPartitions(ctx, opts...)
}

func (c partitionCollector) getPartitions(ctx context.Context, opts ...OpOption) (Partitions, error) {
	op := &Op{}
	if err := op.applyOpts(opts); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	collectionID := c.metrics.beginCollection()
	partitions, err := c.list(ctx, true)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err != nil {
		// An unsuccessful enumeration is not evidence that mounts disappeared.
		// Other callers share the most recent successful full mount snapshot.
		return nil, err
	}
	// Reconcile the full mount table, before caller-specific filesystem and mount
	// filters. Local, NFS, and usage-skipping scans share these metrics.
	c.metrics.updateMountPoints(ctx, collectionID, partitions)

	ps := make([]Partition, 0, len(partitions))
	deviceToPartitions := make(map[string]Partitions)
	for _, p := range partitions {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !op.matchFuncFstype(p.Fstype) {
			log.Logger.Debugw("skipping partition due to mismatch fstype", "fstype", p.Fstype, "device", p.Device, "mountPoint", p.Mountpoint)
			continue
		}
		if !op.matchFuncMountPoint(p.Mountpoint) {
			log.Logger.Debugw("skipping partition due to missing mount point", "fstype", p.Fstype, "device", p.Device, "mountPoint", p.Mountpoint)
			continue
		}

		part := Partition{
			Device:     p.Device,
			Fstype:     p.Fstype,
			MountPoint: p.Mountpoint,
		}

		timeoutCtx, cancel := context.WithTimeout(ctx, op.statTimeout)
		_, err := c.stat(timeoutCtx, p.Mountpoint)
		cancel()
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		part.Mounted = err == nil

		if err != nil {
			c.metrics.discard(ctx, collectionID, p.Mountpoint)
			if os.IsNotExist(err) {
				// e.g., deleted pod then "stat /var/lib/kubelet/pods/80017f21-3c73-48" will fail
				log.Logger.Debugw("skipping partition because mount point does not exist", "error", err, "device", part.Device, "mountPoint", part.MountPoint)
				continue
			}

			if errors.Is(err, context.DeadlineExceeded) {
				// NFS or other network filesystem might be unresponsive
				log.Logger.Warnw("stat operation timed out, marking partition as not mounted", "error", err, "device", part.Device, "mountPoint", part.MountPoint)
				part.StatTimedOut = true
			}
		}

		if part.Mounted && !op.skipUsage {
			now := time.Now()
			part.Usage, err = c.usage(ctx, p.Mountpoint)
			took := time.Since(now)
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			c.metrics.observe(ctx, collectionID, p.Mountpoint, took)
			log.Logger.Debugw("get usage", "mountPoint", p.Mountpoint, "took", took)

			if err != nil {
				// mount point is gone
				// e.g., "no such file or directory"
				if strings.Contains(err.Error(), "no such file or directory") {
					log.Logger.Debugw("skipping partition because mount point does not exist", "error", err, "device", part.Device, "mountPoint", part.MountPoint)
					continue
				}

				return nil, fmt.Errorf("failed to get usage for mounted partition %q: %w", p.Mountpoint, err)
			}
		}

		ps = append(ps, part)

		if _, ok := deviceToPartitions[part.Device]; !ok {
			deviceToPartitions[part.Device] = make([]Partition, 0)
		}
		deviceToPartitions[part.Device] = append(deviceToPartitions[part.Device], part)
	}

	// sort in descending order of total bytes
	sort.Slice(ps, func(i, j int) bool {
		if ps[j].Usage == nil {
			return true
		}
		if ps[i].Usage == nil {
			return false
		}
		return ps[i].Usage.TotalBytes > ps[j].Usage.TotalBytes
	})

	return ps, nil
}

func GetUsage(ctx context.Context, mountPoint string) (*Usage, error) {
	usage, err := disk.UsageWithContext(ctx, mountPoint)
	if err != nil {
		return nil, err
	}
	return &Usage{
		TotalBytes: usage.Total,
		FreeBytes:  usage.Free,
		UsedBytes:  usage.Used,
	}, nil
}

type Partitions []Partition

func (parts Partitions) RenderTable(wr io.Writer) {
	table := tablewriter.NewWriter(wr)
	table.SetHeader([]string{"Device", "Fstype", "Mount Point", "Mounted", "Total", "Used", "Free"})

	for _, part := range parts {
		total := "n/a"
		used := "n/a"
		free := "n/a"
		if part.Usage != nil {
			total = humanize.IBytes(part.Usage.TotalBytes)
			used = humanize.IBytes(part.Usage.UsedBytes)
			free = humanize.IBytes(part.Usage.FreeBytes)
		}

		table.Append([]string{
			part.Device,
			part.Fstype,
			part.MountPoint,
			strconv.FormatBool(part.Mounted),
			total,
			used,
			free,
		})
	}

	table.Render()
}

// Returns the total bytes of all mounted partitions.
func (parts Partitions) GetMountedTotalBytes() uint64 {
	var total uint64
	for _, p := range parts {
		if p.Usage == nil {
			continue
		}

		// skip unmounted partitions
		if !p.Mounted {
			continue
		}

		total += p.Usage.TotalBytes
	}
	return total
}

type Partition struct {
	Device string `json:"device"`

	Fstype     string `json:"fstype"`
	MountPoint string `json:"mount_point"`
	Mounted    bool   `json:"mounted"`
	// StatTimedOut is true if the stat operation timed out.
	StatTimedOut bool `json:"stat_timed_out"`

	Usage *Usage `json:"usage"`
}

type Usage struct {
	TotalBytes uint64 `json:"total_bytes"`
	FreeBytes  uint64 `json:"free_bytes"`
	UsedBytes  uint64 `json:"used_bytes"`
}
