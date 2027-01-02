//go:build linux

package gops

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func appleWriteBinary(t *testing.T, path string, data []byte) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, data, 0o644))
}

func appleBE32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

func appleBE64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

func TestScanAppleGPUEntries(t *testing.T) {
	root := t.TempDir()
	drmRoot := filepath.Join(root, "drm")
	dtRoot := filepath.Join(root, "dt")
	gpuDev := filepath.Join(root, "platform", "2300000000.gpu")
	dispDev := filepath.Join(root, "platform", "display-subsystem")
	pciDev := filepath.Join(root, "pci", "0000:01:00.0")

	require.NoError(t, os.MkdirAll(gpuDev, 0o755))
	require.NoError(t, os.MkdirAll(dispDev, 0o755))
	require.NoError(t, os.MkdirAll(pciDev, 0o755))
	require.NoError(t, os.MkdirAll(drmRoot, 0o755))

	// Aurora M5 Pro GPU with arch-only GPU compatible and SoC compatible on DT root.
	appleWriteBinary(t, filepath.Join(gpuDev, "of_node", "compatible"), []byte("apple,agx-g17s\x00"))
	writeSysfs(t, gpuDev, map[string]string{"uevent": "DRIVER=drm_aurora\nOF_COMPATIBLE_0=apple,agx-g17s"})
	appleWriteBinary(t, filepath.Join(dtRoot, "compatible"), []byte("apple,j714s\x00apple,t6050\x00apple,arm-platform\x00"))
	appleWriteBinary(t, filepath.Join(dtRoot, "model"), []byte("Apple MacBook Pro (14-inch, M5 Pro, 2026)\x00"))

	// Separate display-only KMS device must not be detected as a 3D GPU,
	// but its node is tracked for ignoring in per-process fdinfo scans.
	appleWriteBinary(t, filepath.Join(dispDev, "of_node", "compatible"), []byte("apple,display-subsystem\x00"))
	writeSysfs(t, dispDev, map[string]string{"uevent": "DRIVER=apple-drm\nOF_COMPATIBLE_0=apple,display-subsystem"})

	// PCI card under /sys/class/drm must be skipped by the Apple platform scanner.
	writeSysfs(t, pciDev, map[string]string{"vendor": "0x1002", "uevent": "DRIVER=amdgpu"})

	for node, target := range map[string]struct {
		devDir string
		devNum string
	}{
		"card0":      {gpuDev, "226:0"},
		"renderD128": {gpuDev, "226:128"},
		"card1":      {dispDev, "226:1"},
		"card2":      {pciDev, "226:2"},
	} {
		nodeDir := filepath.Join(drmRoot, node)
		require.NoError(t, os.MkdirAll(nodeDir, 0o755))
		require.NoError(t, os.Symlink(target.devDir, filepath.Join(nodeDir, "device")))
		writeSysfs(t, nodeDir, map[string]string{"dev": target.devNum})
	}
	// Connector symlink must be ignored.
	require.NoError(t, os.MkdirAll(filepath.Join(drmRoot, "card1-eDP-1"), 0o755))

	entries := scanAppleGPUEntries(appleScanRoots{drm: drmRoot, deviceTree: dtRoot})
	require.Len(t, entries, 1)

	e := entries[0]
	assert.Equal(t, "drm_aurora", e.Driver)
	assert.Equal(t, "Apple", e.Vendor)
	assert.Equal(t, "Apple M5 Pro", e.RawLine)
	assert.Equal(t, "2300000000.gpu", e.BusId)
	assert.Equal(t, gpuDev, e.SysfsPath)
	require.Len(t, e.DRMNodes, 2)
	assert.Equal(t, "renderD128", e.DRMNodes[0].Name)
	assert.Equal(t, "card0", e.DRMNodes[1].Name)
	require.Len(t, e.IgnoreDRMNodes, 1)
	assert.Equal(t, "card1", e.IgnoreDRMNodes[0].Name)

	gpus := gpusFromEntries(entries)
	require.Len(t, gpus, 1)
	assert.Equal(t, "M5 Pro", gpus[0].DisplayName)
	assert.Equal(t, "Apple M5 Pro", gpus[0].FullName)
	assert.Empty(t, gpus[0].PciId)
	assert.Equal(t, "2300000000.gpu", gpus[0].BusId)
}

func TestScanAppleGPUEntriesAsahiAndDriverNormalization(t *testing.T) {
	root := t.TempDir()
	drmRoot := filepath.Join(root, "drm")
	gpuDev := filepath.Join(root, "platform", "206400000.gpu")
	require.NoError(t, os.MkdirAll(gpuDev, 0o755))
	appleWriteBinary(t, filepath.Join(gpuDev, "of_node", "compatible"), []byte("apple,agx-t6001\x00"))
	writeSysfs(t, gpuDev, map[string]string{"uevent": "DRIVER=apple-agx-custom"})

	nodeDir := filepath.Join(drmRoot, "renderD128")
	require.NoError(t, os.MkdirAll(nodeDir, 0o755))
	require.NoError(t, os.Symlink(gpuDev, filepath.Join(nodeDir, "device")))
	writeSysfs(t, nodeDir, map[string]string{"dev": "226:128"})

	entries := scanAppleGPUEntries(appleScanRoots{drm: drmRoot})
	require.Len(t, entries, 1)
	assert.Equal(t, "asahi", entries[0].Driver, "compatible-matched non-standard driver name normalizes for sampler routing")
	assert.True(t, isAppleAGXDriver(entries[0].Driver))
	assert.Equal(t, "Apple M1 Max", entries[0].RawLine)
	assert.Equal(t, "206400000.gpu", entries[0].BusId)
}

func TestResolveAppleGPUModel(t *testing.T) {
	t.Run("exact GPU SoC compatible wins", func(t *testing.T) {
		assert.Equal(t, "Apple M2", resolveAppleGPUModel([]string{"apple,agx-t8112"}, ""))
		assert.Equal(t, "Apple M3 Max", resolveAppleGPUModel([]string{"apple,agx-t6034"}, ""))
		assert.Equal(t, "Apple A18 Pro", resolveAppleGPUModel([]string{"apple,agx-t8140"}, ""))
		assert.Equal(t, "Apple M5 Pro", resolveAppleGPUModel([]string{"gpu,t6050"}, ""))
	})

	t.Run("root SoC compatible overrides shared arch code", func(t *testing.T) {
		dt := t.TempDir()
		appleWriteBinary(t, filepath.Join(dt, "compatible"), []byte("apple,j716c\x00apple,t6051\x00"))
		appleWriteBinary(t, filepath.Join(dt, "model"), []byte("Apple MacBook Pro (16-inch, M5 Pro, 2026)\x00"))
		assert.Equal(t, "Apple M5 Max", resolveAppleGPUModel([]string{"apple,agx-g17s"}, dt))
	})

	t.Run("root DT model handles future M-series and A-series chips", func(t *testing.T) {
		dt := t.TempDir()
		appleWriteBinary(t, filepath.Join(dt, "compatible"), []byte("apple,j999\x00apple,t9999\x00"))
		appleWriteBinary(t, filepath.Join(dt, "model"), []byte("Apple MacBook Pro (16-inch, M6 Max, 2027)\x00"))
		assert.Equal(t, "Apple M6 Max", resolveAppleGPUModel([]string{"apple,agx-g18c"}, dt))

		dtA := t.TempDir()
		appleWriteBinary(t, filepath.Join(dtA, "compatible"), []byte("apple,d94\x00"))
		appleWriteBinary(t, filepath.Join(dtA, "model"), []byte("Apple iPhone 16 Pro (A18 Pro)\x00"))
		assert.Equal(t, "Apple A18 Pro", resolveAppleGPUModel([]string{"apple,agx-unknown"}, dtA))
	})

	t.Run("arch compatible fallback without DT root", func(t *testing.T) {
		assert.Equal(t, "Apple M5 Pro", resolveAppleGPUModel([]string{"apple,agx-g17s"}, ""))
		assert.Equal(t, "Apple M1", resolveAppleGPUModel([]string{"apple,agx-g13g"}, ""))
	})

	t.Run("generic fallback", func(t *testing.T) {
		assert.Equal(t, "Apple AGX GPU", resolveAppleGPUModel([]string{"apple,agx-unknown"}, ""))
	})
}

func TestReadOPPMaxFreqHzSkipsDisabledAndReads64Bit(t *testing.T) {
	root := t.TempDir()
	gpuDev := filepath.Join(root, "gpu")
	dtRoot := filepath.Join(root, "dt")

	appleWriteBinary(t, filepath.Join(gpuDev, "of_node", "operating-points-v2"), appleBE32(0x169))
	appleWriteBinary(t, filepath.Join(dtRoot, "soc", "opp-table-gpu", "phandle"), appleBE32(0x169))
	appleWriteBinary(t, filepath.Join(dtRoot, "soc", "opp-table-gpu", "opp01", "opp-hz"), appleBE64(338_000_000))
	appleWriteBinary(t, filepath.Join(dtRoot, "soc", "opp-table-gpu", "opp02", "opp-hz"), appleBE64(4_500_000_000))
	appleWriteBinary(t, filepath.Join(dtRoot, "soc", "opp-table-gpu", "opp02", "status"), []byte("okay\x00"))
	appleWriteBinary(t, filepath.Join(dtRoot, "soc", "opp-table-gpu", "opp03", "opp-hz"), appleBE64(5_000_000_000))
	appleWriteBinary(t, filepath.Join(dtRoot, "soc", "opp-table-gpu", "opp03", "status"), []byte("disabled\x00"))

	assert.Equal(t, uint64(4_500_000_000), readOPPMaxFreqHz(gpuDev, dtRoot))
}

func TestSampleAppleGPUAurora(t *testing.T) {
	root := t.TempDir()
	gpuDev := filepath.Join(root, "2300000000.gpu")
	dtRoot := filepath.Join(root, "dt")
	hwRoot := filepath.Join(root, "hwmon")
	procRoot := filepath.Join(root, "proc")
	drmDevPath := filepath.Join(root, "drm-dev")

	writeSysfs(t, gpuDev, map[string]string{
		"agx_stats":  "utilisation_status valid\nutil_tiler_percent 5\nutil_renderer_percent 7\nutil_device_percent 8\npstate_status valid\npstate 13\nrequested_frequency_hz unsupported\nachieved_frequency_hz 1200000000\nbusy_ns 1000000000\npower_mw unsupported\ntemperature_raw unsupported",
		"gpu_memory": "limit 42291070976\nuser_committed 1365688320\nkernel_resident 777207808",
	})
	appleWriteBinary(t, filepath.Join(gpuDev, "of_node", "operating-points-v2"), appleBE32(0x169))
	appleWriteBinary(t, filepath.Join(dtRoot, "opp-table-gpu", "phandle"), appleBE32(0x169))
	appleWriteBinary(t, filepath.Join(dtRoot, "opp-table-gpu", "opp01", "opp-hz"), appleBE64(338000000))
	appleWriteBinary(t, filepath.Join(dtRoot, "opp-table-gpu", "opp13", "opp-hz"), appleBE64(1620000000))

	writeSysfs(t, hwRoot, map[string]string{
		"hwmon4/name":        "macsmc_hwmon",
		"hwmon4/temp1_label": "Tg08",
		"hwmon4/temp1_input": "34500",
		"hwmon4/temp2_label": "Tg0C",
		"hwmon4/temp2_input": "38250",
		"hwmon4/temp3_label": "Tg0R",
		"hwmon4/temp3_input": "-2849",
		"hwmon4/temp4_label": "Tp00",
		"hwmon4/temp4_input": "55000",
	})

	writeSysfs(t, drmDevPath, map[string]string{"dev": "226:128"})

	// Same client ID duplicated across two PIDs (inherited FD).
	for _, pid := range []string{"100", "101"} {
		fdDir := filepath.Join(procRoot, pid, "fd")
		infoDir := filepath.Join(procRoot, pid, "fdinfo")
		require.NoError(t, os.MkdirAll(fdDir, 0o755))
		require.NoError(t, os.MkdirAll(infoDir, 0o755))
		require.NoError(t, os.Symlink("/dev/dri/renderD128", filepath.Join(fdDir, "12")))
		fdinfo1 := "drm-driver:\taurora-agx\ndrm-client-id:\t24\ndrm-engine-render:\t1000000000 ns\ndrm-engine-tiling:\t200000000 ns\ndrm-engine-compute:\t50000000 ns\ndrm-curfreq-render:\t900000000 Hz\ndrm-maxfreq-render:\t1500000000 Hz\ndrm-resident-system:\t315248 KiB\ndrm-shared-system:\t0\n"
		require.NoError(t, os.WriteFile(filepath.Join(infoDir, "12"), []byte(fdinfo1), 0o644))
	}

	s := gpuSampler{
		pciDevices: t.TempDir(),
		thermal:    t.TempDir(),
		hwmonRoot:  hwRoot,
		deviceTree: dtRoot,
		procRoot:   procRoot,
		nvidiaSmi: func(_, _ []string) ([]byte, error) {
			t.Fatal("nvidia-smi must not run")
			return nil, nil
		},
		hwmon: NewGopsUtil().readHwmonChip,
	}
	entry := gpuEntry{
		Driver:    "drm_aurora",
		Vendor:    "Apple",
		BusId:     "2300000000.gpu",
		SysfsPath: gpuDev,
		DRMNodes:  []drmNodeRef{{Name: "renderD128", DevPath: filepath.Join(drmDevPath, "dev")}},
	}

	start := time.Unix(2000, 0)
	first, cursor := s.sample([]gpuEntry{entry}, gpuCursor{}, start)
	require.Len(t, first, 1)
	assert.Equal(t, models.GPUStateActive, first[0].State)
	assert.Equal(t, 8.0, *first[0].Usage, "first sample uses valid agx_stats util_device_percent")
	assert.Equal(t, 1200.0, *first[0].CoreClock, "valid agx_stats achieved frequency beats fdinfo")
	assert.Equal(t, 1620.0, *first[0].CoreClockMax, "OPP max frequency beats fdinfo")
	assert.Equal(t, uint64(1365688320/1024), *first[0].GTTUsed)
	assert.Equal(t, uint64(42291070976/1024), *first[0].GTTTotal)
	assert.InDelta(t, 38.25, first[0].Temperature, 0.001, "ignores negative Tg sensor and non-GPU Tp sensor")
	assert.Equal(t, "macsmc_hwmon", first[0].Hwmon)
	assert.Nil(t, first[0].Power)

	// Second sample 1s later: compute engine advanced 600ms (busiest), render 500ms;
	// stale pstate_status with non-zero achieved frequency must fall back to fdinfo 0 Hz.
	writeSysfs(t, gpuDev, map[string]string{
		"agx_stats": "utilisation_status stale\nutil_device_percent unsupported\npstate_status stale\npstate 13\nachieved_frequency_hz 1620000000\nbusy_ns 1050000000\npower_mw 4500",
	})
	fdinfo2 := "drm-driver:\taurora-agx\ndrm-client-id:\t24\ndrm-engine-render:\t1500000000 ns\ndrm-engine-tiling:\t300000000 ns\ndrm-engine-compute:\t650000000 ns\ndrm-curfreq-render:\t0 Hz\ndrm-maxfreq-render:\t1500000000 Hz\ndrm-resident-system:\t315248 KiB\n"
	for _, pid := range []string{"100", "101"} {
		require.NoError(t, os.WriteFile(filepath.Join(procRoot, pid, "fdinfo", "12"), []byte(fdinfo2), 0o644))
	}

	second, _ := s.sample([]gpuEntry{entry}, decodeGPUCursor(encodeGPUCursor(cursor)), start.Add(time.Second))
	assert.InDelta(t, 60.0, *second[0].Usage, 0.001, "cross-PID duplicate client ID deduplicated and busiest engine wins")
	require.NotNil(t, second[0].CoreClock)
	assert.Equal(t, 0.0, *second[0].CoreClock, "stale pstate_status falls back to valid 0 Hz fdinfo")
	assert.InDelta(t, 4.5, *second[0].Power, 0.001)
}

func TestComputeAppleUsageFallbacks(t *testing.T) {
	t0 := time.Unix(4000, 0)
	t1 := t0.Add(time.Second)

	t.Run("first-seen client establishes baseline without attributing history", func(t *testing.T) {
		prev := newGPUCursor(t0)
		prev.set("gpu", "apple:render:1", 1_000_000_000)
		next := newGPUCursor(t1)
		clients := map[uint64]appleClientSample{
			2: {Engines: map[string]uint64{"render": 600_000_000}},
		}
		_, ok := computeAppleUsage("gpu", clients, agxStats{}, prev, next)
		assert.False(t, ok)
	})

	t.Run("backward counter or exited client falls back to busy_ns delta instead of fake zero", func(t *testing.T) {
		prev := newGPUCursor(t0)
		prev.set("gpu", "apple:render:1", 5_000_000_000)
		prev.set("gpu", "agx:busy", 1_000_000_000)
		next := newGPUCursor(t1)
		busy := uint64(1_500_000_000)
		clients := map[uint64]appleClientSample{
			1: {Engines: map[string]uint64{"render": 100_000_000}},
		}
		u, ok := computeAppleUsage("gpu", clients, agxStats{busyNs: &busy}, prev, next)
		require.True(t, ok)
		assert.InDelta(t, 50.0, u, 0.001)

		// All clients exited on asahi (no agx_stats) -> unknown rather than fake 0%.
		next2 := newGPUCursor(t1)
		_, ok = computeAppleUsage("gpu", nil, agxStats{}, prev, next2)
		assert.False(t, ok)
	})

	t.Run("stale util_device_percent is rejected when no delta exists", func(t *testing.T) {
		pct := 80.0
		_, ok := computeAppleUsage("gpu", nil, agxStats{utilValid: false, utilPercent: &pct}, gpuCursor{}, newGPUCursor(t0))
		assert.False(t, ok)
	})
}

func TestSampleAppleGPUAsahiFallbacksAndTempPriority(t *testing.T) {
	root := t.TempDir()
	gpuDev := filepath.Join(root, "206400000.gpu")
	hwRoot := filepath.Join(root, "hwmon")
	thermalRoot := filepath.Join(root, "thermal")
	procRoot := filepath.Join(root, "proc")
	drmDevPath := filepath.Join(root, "drm-dev")

	require.NoError(t, os.MkdirAll(gpuDev, 0o755))
	writeSysfs(t, hwRoot, map[string]string{
		"hwmon0/name":        "asahi",
		"hwmon0/temp1_input": "39000",
		"hwmon0/temp2_input": "41500",
		"hwmon1/name":        "macsmc_hwmon",
		"hwmon1/temp1_label": "GPU Die",
		"hwmon1/temp1_input": "47000",
		"hwmon2/name":        "macsmc_soc_die",
		"hwmon2/temp1_input": "52000",
	})
	writeSysfs(t, thermalRoot, map[string]string{
		"thermal_zone2/type": "macsmc_soc_die",
		"thermal_zone2/temp": "58000",
	})
	writeSysfs(t, procRoot, map[string]string{
		"meminfo": "MemTotal:       16777216 kB",
	})
	writeSysfs(t, drmDevPath, map[string]string{"dev": "226:128"})

	fdDir := filepath.Join(procRoot, "200", "fd")
	infoDir := filepath.Join(procRoot, "200", "fdinfo")
	require.NoError(t, os.MkdirAll(fdDir, 0o755))
	require.NoError(t, os.MkdirAll(infoDir, 0o755))
	require.NoError(t, os.Symlink("/dev/dri/renderD128", filepath.Join(fdDir, "7")))
	require.NoError(t, os.WriteFile(filepath.Join(infoDir, "7"), []byte(
		"drm-driver:\tasahi\ndrm-client-id:\t5\ndrm-engine-render:\t200000000 ns\ndrm-curfreq-render:\t900000000 Hz\ndrm-maxfreq-render:\t1398000000 Hz\ndrm-resident-memory:\t100 MiB\ndrm-shared-memory:\t20 MiB\n",
	), 0o644))

	s := gpuSampler{
		pciDevices: t.TempDir(),
		thermal:    thermalRoot,
		hwmonRoot:  hwRoot,
		procRoot:   procRoot,
		hwmon:      NewGopsUtil().readHwmonChip,
	}
	entry := gpuEntry{
		Driver:    "asahi",
		Vendor:    "Apple",
		BusId:     "206400000.gpu",
		SysfsPath: gpuDev,
		DRMNodes:  []drmNodeRef{{Name: "renderD128", DevPath: filepath.Join(drmDevPath, "dev")}},
	}

	t0 := time.Unix(3000, 0)
	first, cursor := s.sample([]gpuEntry{entry}, gpuCursor{}, t0)
	assert.Nil(t, first[0].Usage, "asahi without agx_stats needs two samples for usage")
	assert.Equal(t, 900.0, *first[0].CoreClock)
	assert.Equal(t, 1398.0, *first[0].CoreClockMax)
	assert.Equal(t, uint64(100*1024), *first[0].GTTUsed, "single client private (80 MiB) + maxShared (20 MiB)")
	assert.Equal(t, uint64(16777216/2), *first[0].GTTTotal)
	assert.Equal(t, 41.5, first[0].Temperature, "dedicated asahi hwmon takes hottest channel and wins over macsmc")
	assert.Equal(t, "asahi", first[0].Hwmon)

	// Remove dedicated hwmon -> macsmc_hwmon wins over soc_die.
	require.NoError(t, os.RemoveAll(filepath.Join(hwRoot, "hwmon0")))
	require.NoError(t, os.WriteFile(filepath.Join(infoDir, "7"), []byte(
		"drm-driver:\tasahi\ndrm-client-id:\t5\ndrm-engine-render:\t450000000 ns\ndrm-maxfreq-render:\t1398000000 Hz\ndrm-resident-memory:\t0 KiB\n",
	), 0o644))
	second, _ := s.sample([]gpuEntry{entry}, decodeGPUCursor(encodeGPUCursor(cursor)), t0.Add(time.Second))
	assert.InDelta(t, 25.0, *second[0].Usage, 0.001)
	require.NotNil(t, second[0].GTTUsed)
	assert.Equal(t, uint64(0), *second[0].GTTUsed, "explicit zero resident memory stays 0 KB")
	assert.Equal(t, 47.0, second[0].Temperature)
	assert.Equal(t, "macsmc_hwmon", second[0].Hwmon)

	// Remove macsmc_hwmon -> macsmc_soc_die hwmon wins over thermal_zone.
	require.NoError(t, os.RemoveAll(filepath.Join(hwRoot, "hwmon1")))
	third, _ := s.sample([]gpuEntry{entry}, gpuCursor{}, t0.Add(2*time.Second))
	assert.Equal(t, 52.0, third[0].Temperature)
	assert.Equal(t, "macsmc_soc_die", third[0].Hwmon)

	// Remove macsmc_soc_die hwmon -> thermal_zone fallback.
	require.NoError(t, os.RemoveAll(filepath.Join(hwRoot, "hwmon2")))
	fourth, _ := s.sample([]gpuEntry{entry}, gpuCursor{}, t0.Add(3*time.Second))
	assert.Equal(t, 58.0, fourth[0].Temperature)
	assert.Equal(t, "macsmc_soc_die", fourth[0].Hwmon)
}

func TestParseAGXMemoryPartialFields(t *testing.T) {
	used, total := parseAGXMemory("user_committed 1048576\nlimit unsupported\n")
	require.NotNil(t, used)
	assert.Equal(t, uint64(1024), *used)
	assert.Nil(t, total)

	used2, total2 := parseAGXMemory("limit 4194304\n")
	assert.Nil(t, used2)
	require.NotNil(t, total2)
	assert.Equal(t, uint64(4096), *total2)
}

func TestAppleDisplayNodeIgnoredInProcFDScan(t *testing.T) {
	root := t.TempDir()
	drmRoot := filepath.Join(root, "drm")
	procRoot := filepath.Join(root, "proc")
	writeSysfs(t, drmRoot, map[string]string{
		"renderD128/dev": "226:128",
		"card0/dev":      "226:0",
		"card1/dev":      "226:1",
	})

	entries := []gpuEntry{{
		Driver:    "drm_aurora",
		Vendor:    "Apple",
		RawLine:   "Apple M5 Pro",
		BusId:     "2300000000.gpu",
		SysfsPath: filepath.Join(root, "gpu"),
		DRMNodes: []drmNodeRef{
			{Name: "renderD128", DevPath: filepath.Join(drmRoot, "renderD128", "dev")},
			{Name: "card0", DevPath: filepath.Join(drmRoot, "card0", "dev")},
		},
		IgnoreDRMNodes: []drmNodeRef{
			{Name: "card1", DevPath: filepath.Join(drmRoot, "card1", "dev")},
		},
	}}

	nodes := gpuNodesFromEntries(t.TempDir(), entries, []string{"2300000000.gpu"})
	assert.Equal(t, gpuNodeRead, nodes.nodes["renderD128"])
	assert.Equal(t, gpuNodeRead, nodes.nodes["card0"])
	assert.Equal(t, gpuNodeIgnore, nodes.nodes["card1"])
	assert.Equal(t, gpuNodeIgnore, nodes.devs[unix.Mkdev(226, 1)])

	// Compositor holds both /dev/dri/card1 (apple-drm KMS) and /dev/dri/renderD128 (aurora-agx).
	fdDir := filepath.Join(procRoot, "2887", "fd")
	infoDir := filepath.Join(procRoot, "2887", "fdinfo")
	require.NoError(t, os.MkdirAll(fdDir, 0o755))
	require.NoError(t, os.MkdirAll(infoDir, 0o755))
	require.NoError(t, os.Symlink("/dev/dri/card1", filepath.Join(fdDir, "33")))
	require.NoError(t, os.Symlink("/dev/dri/renderD128", filepath.Join(fdDir, "36")))
	require.NoError(t, os.WriteFile(filepath.Join(infoDir, "33"), []byte("pos:\t0\nflags:\t02404002\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(infoDir, "36"), []byte(
		"drm-driver:\taurora-agx\ndrm-client-id:\t16\ndrm-engine-render:\t8741103865 ns\ndrm-resident-system:\t58176 KiB\n",
	), 0o644))

	scan, err := scanProcFDs(procRoot, 2887, nodes, false)
	require.NoError(t, err)
	assert.False(t, scan.UnknownGPU, "apple-drm display node must not mark compositor GPU usage unknown")
	assert.False(t, scan.ExcludedGPU)
	require.Len(t, scan.DRM, 1)

	reader := buildProcGPUReaderFromNodes(nodes, nvidiaQueries{})
	pg := reader.fromScan(2887, scan)
	assert.True(t, pg.Readable)
	assert.True(t, pg.UsageKnown)
	assert.Equal(t, uint64(58176<<10), pg.GTTBytes)
	assert.Len(t, pg.Clients, 1)
}
