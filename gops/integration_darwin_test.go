//go:build integration && darwin

// End-to-end checks against the live host: go test -tags integration ./...
package gops

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationDarwinMetrics(t *testing.T) {
	m, err := NewGopsUtil().GetMeta(context.Background(), []string{"all"}, MetaParams{})
	require.NoError(t, err)
	assert.NotEmpty(t, m.CPU.Model)
	assert.Positive(t, m.CPU.Frequency)
	assert.Positive(t, m.CPU.Temperature)
	assert.Positive(t, m.CPU.PhysicalCores)
	assert.NotNil(t, m.CPU.Cache)
	assert.Positive(t, m.Memory.Cached)
	assert.LessOrEqual(t, m.Memory.Used+m.Memory.Cached, m.Memory.Total)
	assert.Positive(t, m.System.OpenFiles)
	assert.Greater(t, m.System.Threads, m.System.Processes)
	assert.Equal(t, "launchd", m.Hardware.Init)
	assert.NotEmpty(t, m.MemoryModules.Modules)
	assert.NotEmpty(t, m.GPU.GPUs)
}

func TestIntegrationDarwinProcesses(t *testing.T) {
	g := NewGopsUtil()
	opts := ProcessOptions{EnableCPU: true, IO: true, Net: true, GPU: true, GPUPciIds: []string{"gpu0"}}
	first, err := g.GetProcessesWithOptions(opts)
	require.NoError(t, err)
	busyUntil := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(busyUntil) {
	}
	opts.Cursor = first.Cursor
	second, err := g.GetProcessesWithOptions(opts)
	require.NoError(t, err)

	find := func(pid int32) *models.ProcessInfo {
		i := slices.IndexFunc(second.Processes, func(p *models.ProcessInfo) bool { return p.PID == pid })
		require.GreaterOrEqual(t, i, 0)
		return second.Processes[i]
	}
	own := find(int32(os.Getpid()))
	assert.Positive(t, own.CPU)
	assert.Positive(t, own.Threads)
	assert.NotEmpty(t, own.Status)
	assert.NotNil(t, own.DiskRead)
	assert.NotNil(t, own.NetRx)

	launchd := find(1)
	assert.Equal(t, "launchd", launchd.Command)
	assert.Positive(t, launchd.RSSKB, "ps covers other users' processes")
	assert.Positive(t, launchd.PTicks)
}

func TestIntegrationDarwinProcessDetail(t *testing.T) {
	d, err := NewGopsUtil().GetProcessDetail(int32(os.Getpid()))
	require.NoError(t, err)
	cwd, _ := os.Getwd()
	cwd, _ = filepath.EvalSymlinks(cwd)
	assert.Equal(t, cwd, d.Cwd)
	assert.Equal(t, os.Getuid(), *d.UID)
	assert.Positive(t, *d.RSSKB)
	assert.Positive(t, *d.OpenFiles)
	_, err = NewGopsUtil().GetProcessDetail(2147483647)
	assert.ErrorIs(t, err, ErrProcessNotFound)
}
