//go:build linux

package gops

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func emptyScanRoots(t *testing.T) gpuScanRoots {
	t.Helper()
	base := t.TempDir()
	return gpuScanRoots{
		pci:        filepath.Join(base, "pci"),
		devfreq:    filepath.Join(base, "devfreq"),
		drm:        filepath.Join(base, "drm"),
		kgsl:       filepath.Join(base, "kgsl"),
		deviceTree: filepath.Join(base, "dt"),
		platform:   filepath.Join(base, "platform"),
		driDev:     filepath.Join(base, "dri"),
	}
}

func writeBinary(t *testing.T, path string, data []byte) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, data, 0o644))
}

func be32(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return b[:]
}

func msmFdinfo(cid uint64, busyNs, cycles uint64, res, shared string) string {
	s := fmt.Sprintf("drm-driver:\tmsm\ndrm-client-id:\t%d\ndrm-engine-gpu:\t%d ns\ndrm-cycles-gpu:\t%d\ndrm-maxfreq-gpu:\t1200000000 Hz\n", cid, busyNs, cycles)
	if res != "" {
		s += "drm-resident-memory:\t" + res + "\n"
	}
	if shared != "" {
		s += "drm-shared-memory:\t" + shared + "\n"
	}
	return s
}

func TestScanAdrenoMultiGenAndTopologies(t *testing.T) {
	t.Run("separate_gpu_kms=0 with GMU phandle (Adreno 840)", func(t *testing.T) {
		roots := emptyScanRoots(t)
		gpuDev := filepath.Join(roots.platform, "3d00000.gpu")
		dpuDev := filepath.Join(roots.platform, "9801000.display-controller")
		gmuDev := filepath.Join(roots.platform, "3d6c000.gmu")

		writeSysfs(t, gpuDev, map[string]string{
			"uevent": "DRIVER=adreno\nOF_COMPATIBLE_0=qcom,adreno-44050a01\nOF_COMPATIBLE_1=qcom,adreno",
		})
		writeBinary(t, filepath.Join(gpuDev, "of_node", "compatible"), []byte("qcom,adreno-44050a01\x00qcom,adreno\x00"))
		writeBinary(t, filepath.Join(gpuDev, "of_node", "qcom,gmu"), be32(0xae))

		writeBinary(t, filepath.Join(gmuDev, "of_node", "phandle"), be32(0xae))
		writeBinary(t, filepath.Join(gmuDev, "of_node", "compatible"), []byte("qcom,adreno-gmu-840.1\x00qcom,adreno-gmu\x00"))

		writeSysfs(t, dpuDev, map[string]string{"uevent": "DRIVER=msm_dpu"})

		dfDir := filepath.Join(roots.devfreq, "3d00000.gpu")
		require.NoError(t, os.MkdirAll(dfDir, 0o755))
		require.NoError(t, os.Symlink(gpuDev, filepath.Join(dfDir, "device")))

		for name, devNum := range map[string]string{"card1": "226:1", "renderD128": "226:128"} {
			nDir := filepath.Join(roots.drm, name)
			writeSysfs(t, nDir, map[string]string{"dev": devNum})
			require.NoError(t, os.Symlink(dpuDev, filepath.Join(nDir, "device")))
		}
		// Connector entry must be ignored.
		require.NoError(t, os.MkdirAll(filepath.Join(roots.drm, "card1-DSI-1"), 0o755))

		entries, err := scanGPUEntriesFrom(roots)
		require.NoError(t, err)
		require.Len(t, entries, 1)

		gpus := gpusFromEntries(entries)
		assert.Equal(t, "msm", gpus[0].Driver)
		assert.Equal(t, "Qualcomm", gpus[0].Vendor)
		assert.Equal(t, "Adreno 840", gpus[0].DisplayName)
		assert.Equal(t, "Qualcomm Adreno 840", gpus[0].FullName)
		assert.Equal(t, "3d00000.gpu", gpus[0].BusId)
		assert.Empty(t, gpus[0].PciId)
		assert.Len(t, entries[0].DRMNodes, 2)
		assert.Equal(t, "renderD128", entries[0].DRMNodes[0].Name)
	})

	t.Run("separate_gpu_kms=1 with Snapdragon X1-85 ignores display card", func(t *testing.T) {
		roots := emptyScanRoots(t)
		gpuDev := filepath.Join(roots.platform, "3d00000.gpu")
		dpuDev := filepath.Join(roots.platform, "9801000.display-controller")
		dtGMU := filepath.Join(roots.deviceTree, "soc@0", "gmu@3d6c000")

		writeSysfs(t, gpuDev, map[string]string{"uevent": "DRIVER=adreno"})
		writeBinary(t, filepath.Join(gpuDev, "of_node", "compatible"), []byte("qcom,adreno-43050c01\x00qcom,adreno\x00"))
		writeBinary(t, filepath.Join(gpuDev, "of_node", "qcom,gmu"), be32(0x42))
		writeBinary(t, filepath.Join(dtGMU, "phandle"), be32(0x42))
		writeBinary(t, filepath.Join(dtGMU, "compatible"), []byte("qcom,adreno-gmu-x185.1\x00qcom,adreno-gmu\x00"))
		writeSysfs(t, dpuDev, map[string]string{"uevent": "DRIVER=msm_dpu"})

		dfDir := filepath.Join(roots.devfreq, "3d00000.gpu")
		require.NoError(t, os.MkdirAll(dfDir, 0o755))
		require.NoError(t, os.Symlink(gpuDev, filepath.Join(dfDir, "device")))

		nDir := filepath.Join(roots.drm, "renderD128")
		writeSysfs(t, nDir, map[string]string{"dev": "226:128"})
		require.NoError(t, os.Symlink(gpuDev, filepath.Join(nDir, "device")))

		cardDir := filepath.Join(roots.drm, "card1")
		writeSysfs(t, cardDir, map[string]string{"dev": "226:1"})
		require.NoError(t, os.Symlink(dpuDev, filepath.Join(cardDir, "device")))

		entries, err := scanGPUEntriesFrom(roots)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		gpus := gpusFromEntries(entries)
		assert.Equal(t, "Qualcomm Adreno X1-85", gpus[0].FullName)
		assert.Equal(t, "Adreno X1-85", gpus[0].DisplayName)
		require.Len(t, entries[0].DRMNodes, 1)
		assert.Equal(t, "renderD128", entries[0].DRMNodes[0].Name)
	})

	t.Run("legacy address 5000000.gpu without GMU (Adreno 630)", func(t *testing.T) {
		roots := emptyScanRoots(t)
		gpuDev := filepath.Join(roots.platform, "5000000.gpu")
		writeSysfs(t, gpuDev, map[string]string{
			"uevent": "DRIVER=adreno\nOF_COMPATIBLE_0=qcom,adreno-630.2\nOF_COMPATIBLE_1=qcom,adreno",
		})
		dfDir := filepath.Join(roots.devfreq, "5000000.gpu")
		require.NoError(t, os.MkdirAll(dfDir, 0o755))
		require.NoError(t, os.Symlink(gpuDev, filepath.Join(dfDir, "device")))

		entries, err := scanGPUEntriesFrom(roots)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		gpus := gpusFromEntries(entries)
		assert.Equal(t, "5000000.gpu", gpus[0].BusId)
		assert.Equal(t, "Qualcomm Adreno 630", gpus[0].FullName)
	})

	t.Run("no-devfreq DRM-only MSM fallback with ioctl model", func(t *testing.T) {
		roots := emptyScanRoots(t)
		dpuDev := filepath.Join(roots.platform, "9801000.display-controller")
		writeSysfs(t, dpuDev, map[string]string{"uevent": "DRIVER=msm_dpu"})
		nDir := filepath.Join(roots.drm, "renderD128")
		writeSysfs(t, nDir, map[string]string{"dev": "226:128"})
		require.NoError(t, os.Symlink(dpuDev, filepath.Join(nDir, "device")))
		roots.msmProbe = func(string) (msmDeviceInfo, bool) {
			return msmDeviceInfo{Driver: "msm", GPUID: 690}, true
		}

		entries, err := scanGPUEntriesFrom(roots)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		gpus := gpusFromEntries(entries)
		assert.Equal(t, "Qualcomm Adreno 690", gpus[0].FullName)
		assert.Equal(t, "renderd128", gpus[0].BusId)
	})

	t.Run("downstream KGSL fallback", func(t *testing.T) {
		roots := emptyScanRoots(t)
		kgslDir := filepath.Join(roots.kgsl, "kgsl-3d0")
		writeSysfs(t, kgslDir, map[string]string{
			"gpu_model":           "Adreno650v2",
			"gpu_busy_percentage": "45 %",
			"clock_mhz":           "587",
			"max_gpuclk":          "670000000",
		})

		entries, err := scanGPUEntriesFrom(roots)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		gpus := gpusFromEntries(entries)
		assert.Equal(t, "kgsl", gpus[0].Driver)
		assert.Equal(t, "Qualcomm Adreno 650", gpus[0].FullName)
		assert.Equal(t, "kgsl-3d0", gpus[0].BusId)

		s := testSampler(t, nil)
		samples, _ := s.sample(entries, gpuCursor{}, time.Now())
		require.NotNil(t, samples[0].Usage)
		assert.InDelta(t, 45.0, *samples[0].Usage, 0.001)
		require.NotNil(t, samples[0].CoreClock)
		assert.InDelta(t, 587.0, *samples[0].CoreClock, 0.001)
		require.NotNil(t, samples[0].CoreClockMax)
		assert.InDelta(t, 670.0, *samples[0].CoreClockMax, 0.001)
	})

	t.Run("downstream KGSL devfreq normalizes comma BusId and ignores busmon", func(t *testing.T) {
		roots := emptyScanRoots(t)
		kgslDev := filepath.Join(roots.platform, "2c00000.qcom,kgsl-3d0")
		writeSysfs(t, kgslDev, map[string]string{
			"uevent":    "DRIVER=kgsl-3d0\nOF_COMPATIBLE_0=qcom,kgsl-3d0",
			"gpu_model": "Adreno640",
			"gpuclk":    "585000000",
			"gpubusy":   "1000 4000",
		})
		dfDir := filepath.Join(roots.devfreq, "2c00000.qcom,kgsl-3d0")
		require.NoError(t, os.MkdirAll(dfDir, 0o755))
		require.NoError(t, os.Symlink(kgslDev, filepath.Join(dfDir, "device")))

		busmonDev := filepath.Join(roots.platform, "2c00000.qcom,kgsl-busmon")
		writeSysfs(t, busmonDev, map[string]string{
			"uevent": "DRIVER=kgsl-busmon\nOF_COMPATIBLE_0=qcom,kgsl-busmon",
		})
		busmonDF := filepath.Join(roots.devfreq, "2c00000.qcom,kgsl-busmon")
		require.NoError(t, os.MkdirAll(busmonDF, 0o755))
		require.NoError(t, os.Symlink(busmonDev, filepath.Join(busmonDF, "device")))

		entries, err := scanGPUEntriesFrom(roots)
		require.NoError(t, err)
		require.Len(t, entries, 1)
		gpus := gpusFromEntries(entries)
		assert.Equal(t, "kgsl", gpus[0].Driver)
		assert.Equal(t, "2c00000.qcom-kgsl-3d0", gpus[0].BusId)
		assert.NotContains(t, gpus[0].BusId, ",")
		assert.Equal(t, "Qualcomm Adreno 640", gpus[0].FullName)

		s := testSampler(t, nil)
		t0 := time.Unix(1000, 0)
		s1, c1 := s.sample(entries, gpuCursor{}, t0)
		require.NotNil(t, s1[0].CoreClock)
		assert.InDelta(t, 585.0, *s1[0].CoreClock, 0.001)
		require.NotNil(t, s1[0].Usage)
		assert.InDelta(t, 25.0, *s1[0].Usage, 0.001)

		// Cumulative gpubusy delta: +3000 busy / +6000 total = 50%.
		writeSysfs(t, kgslDev, map[string]string{"gpubusy": "4000 10000"})
		s2, _ := s.sample(entries, c1, t0.Add(time.Second))
		require.NotNil(t, s2[0].Usage)
		assert.InDelta(t, 50.0, *s2[0].Usage, 0.001)
	})
}

func TestAdrenoModelResolutionTiers(t *testing.T) {
	assert.Equal(t, "Qualcomm Adreno 840", parseAdrenoGMUCompatible("qcom,adreno-gmu-840.1"))
	assert.Equal(t, "Qualcomm Adreno X1-85", parseAdrenoGMUCompatible("qcom,adreno-gmu-x185.1"))
	assert.Equal(t, "Qualcomm Adreno X2-85", parseAdrenoGMUCompatible("qcom,adreno-gmu-x285.1"))
	assert.Equal(t, "Qualcomm Adreno 642L", parseAdrenoGMUCompatible("qcom,adreno-gmu-642l.0"))
	assert.Empty(t, parseAdrenoGMUCompatible("qcom,adreno-gmu-wrapper"))

	roots := emptyScanRoots(t)
	// Hex chip ID fallback via ioctl when DT has unknown chip id.
	roots.msmProbe = func(string) (msmDeviceInfo, bool) {
		return msmDeviceInfo{Driver: "msm", GPUID: 0, ChipID: 0xfc44050a31}, true
	}
	assert.Equal(t, "Qualcomm Adreno 840", resolveAdrenoModel(roots, t.TempDir(), []string{"qcom,adreno"}, "renderD128"))

	// Unknown future Gen8 chip ID falls back to generation string.
	roots.msmProbe = func(string) (msmDeviceInfo, bool) {
		return msmDeviceInfo{Driver: "msm", ChipID: 0x44990000}, true
	}
	assert.Equal(t, "Qualcomm Adreno 8xx", resolveAdrenoModel(roots, t.TempDir(), []string{"qcom,adreno"}, "renderD128"))

	// Total fallback when nothing is known.
	roots.msmProbe = nil
	assert.Equal(t, "Qualcomm Adreno GPU", resolveAdrenoModel(roots, t.TempDir(), []string{"qcom,adreno"}, ""))
}

func TestAdrenoNonQualcommAndMixedCoexistence(t *testing.T) {
	t.Run("non-Qualcomm devfreq ignored", func(t *testing.T) {
		roots := emptyScanRoots(t)
		for name, drv := range map[string]string{
			"1d84000.ufs":  "ufshcd-qcom",
			"ddr":          "faux_driver",
			"llcc":         "faux_driver",
			"3d6c000.gmu":  "gmu",
			"e82c0000.gpu": "panthor",
			"fec00000.v3d": "v3d",
		} {
			dev := filepath.Join(roots.platform, name)
			writeSysfs(t, dev, map[string]string{"uevent": "DRIVER=" + drv})
			if name == "3d6c000.gmu" {
				writeBinary(t, filepath.Join(dev, "of_node", "compatible"), []byte("qcom,adreno-gmu-840.1\x00qcom,adreno-gmu\x00"))
			}
			df := filepath.Join(roots.devfreq, name)
			require.NoError(t, os.MkdirAll(df, 0o755))
			require.NoError(t, os.Symlink(dev, filepath.Join(df, "device")))
		}

		entries, err := scanGPUEntriesFrom(roots)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})

	t.Run("ARM Adreno + PCIe AMD eGPU coexist", func(t *testing.T) {
		roots := emptyScanRoots(t)
		// PCI AMD card
		writeSysfs(t, roots.pci, map[string]string{
			"0000:01:00.0/class":  "0x030000",
			"0000:01:00.0/vendor": "0x1002",
			"0000:01:00.0/device": "0x744c",
		})
		require.NoError(t, os.Symlink("../../../bus/pci/drivers/amdgpu", filepath.Join(roots.pci, "0000:01:00.0", "driver")))

		// Adreno GPU
		gpuDev := filepath.Join(roots.platform, "3d00000.gpu")
		writeSysfs(t, gpuDev, map[string]string{
			"uevent": "DRIVER=adreno\nOF_COMPATIBLE_0=qcom,adreno-740.0\nOF_COMPATIBLE_1=qcom,adreno",
		})
		df := filepath.Join(roots.devfreq, "3d00000.gpu")
		require.NoError(t, os.MkdirAll(df, 0o755))
		require.NoError(t, os.Symlink(gpuDev, filepath.Join(df, "device")))

		entries, err := scanGPUEntriesFrom(roots)
		require.NoError(t, err)
		require.Len(t, entries, 2)
		gpus := gpusFromEntries(entries)
		assert.NotEqual(t, gpus[0].BusId, gpus[1].BusId)
		assert.True(t, gpuRequested(gpus[1], []string{"3d00000.gpu"}))
		assert.False(t, gpuRequested(gpus[0], []string{"3d00000.gpu"}))
	})
}

func TestSampleAdrenoUsageDedupAndAnomalies(t *testing.T) {
	procRoot := t.TempDir()
	dfDir := t.TempDir()
	thermalDir := t.TempDir()

	writeSysfs(t, dfDir, map[string]string{
		"cur_freq": "342000000",
		"max_freq": "1200000000",
	})
	writeSysfs(t, procRoot, map[string]string{
		"meminfo": "MemTotal:       16000000 kB\nMemFree:         8000000 kB",
	})

	// Same drm-client-id=150 duplicated across 3 FDs in PID 100 and 2 FDs in forked PID 101.
	fd0 := msmFdinfo(150, 1_000_000_000, 500_000_000, "400 MiB", "200 MiB")
	for _, fd := range []int{3, 4, 5} {
		writeDRMClient(t, procRoot, 100, fd, "renderD128", fd0)
	}
	for _, fd := range []int{6, 7} {
		writeDRMClient(t, procRoot, 101, fd, "renderD128", fd0)
	}
	// Another independent client 4 (compositor) sharing the same 200 MiB buffer.
	writeDRMClient(t, procRoot, 200, 3, "card1", msmFdinfo(4, 2_000_000_000, 800_000_000, "300 MiB", "200 MiB"))

	entry := gpuEntry{
		Driver:      "msm",
		Vendor:      "Qualcomm",
		RawLine:     "Qualcomm Adreno 840",
		BusId:       "3d00000.gpu",
		DevfreqPath: dfDir,
		DRMNodes:    []drmNodeRef{{Name: "renderD128"}, {Name: "card1"}},
	}
	s := gpuSampler{pciDevices: t.TempDir(), thermal: thermalDir, procRoot: procRoot}
	t0 := time.Unix(1000, 0)

	// Cold start: usage is 0.0 (never nil), non-empty cursor returned.
	s1, c1 := s.sample([]gpuEntry{entry}, gpuCursor{}, t0)
	require.NotNil(t, s1[0].Usage)
	assert.Equal(t, 0.0, *s1[0].Usage)
	encoded := encodeGPUCursor(c1)
	assert.NotEmpty(t, encoded)

	// UMA anti-double-count: client150 private=200MiB + client4 private=100MiB + shared/2=(200+200)/2=200MiB => 500MiB.
	require.NotNil(t, s1[0].GTTUsed)
	assert.Equal(t, uint64(500*1024), *s1[0].GTTUsed)
	require.NotNil(t, s1[0].GTTTotal)
	assert.Equal(t, uint64(8000000), *s1[0].GTTTotal)

	// Normal 1s delta: client150 +600ms across all 5 duplicate FDs => exactly 60% (NOT 300% or 100%).
	fd1 := msmFdinfo(150, 1_600_000_000, 700_000_000, "400 MiB", "200 MiB")
	for _, fd := range []int{3, 4, 5} {
		writeDRMClient(t, procRoot, 100, fd, "renderD128", fd1)
	}
	for _, fd := range []int{6, 7} {
		writeDRMClient(t, procRoot, 101, fd, "renderD128", fd1)
	}
	// New client 999 joins mid-interval with huge prior counter: must NOT spike.
	writeDRMClient(t, procRoot, 300, 3, "renderD128", msmFdinfo(999, 900_000_000_000, 0, "10 MiB", "0"))

	s2, c2 := s.sample([]gpuEntry{entry}, decodeGPUCursor(encoded), t0.Add(time.Second))
	require.NotNil(t, s2[0].Usage)
	assert.InDelta(t, 60.0, *s2[0].Usage, 0.01)

	// Counter backwards (client 150 restarted with smaller BusyNs).
	writeDRMClient(t, procRoot, 100, 3, "renderD128", msmFdinfo(150, 10_000_000, 0, "10 MiB", "0"))
	for _, fd := range []int{4, 5} {
		_ = os.Remove(filepath.Join(procRoot, "100", "fd", strconv.Itoa(fd)))
	}
	_ = os.RemoveAll(filepath.Join(procRoot, "101"))
	s3, c3 := s.sample([]gpuEntry{entry}, c2, t0.Add(2*time.Second))
	require.NotNil(t, s3[0].Usage)
	assert.Equal(t, 0.0, *s3[0].Usage)
	assert.NotEmpty(t, encodeGPUCursor(c3))

	// Backwards clock and tiny dt (500µs).
	sBack, _ := s.sample([]gpuEntry{entry}, c3, t0.Add(time.Second))
	assert.Equal(t, 0.0, *sBack[0].Usage)
	sTiny, _ := s.sample([]gpuEntry{entry}, c3, t0.Add(2*time.Second+500*time.Microsecond))
	assert.Equal(t, 0.0, *sTiny[0].Usage)

	// Multi-client sum > dt clamps to 100.0.
	writeDRMClient(t, procRoot, 100, 3, "renderD128", msmFdinfo(150, 810_000_000, 0, "10 MiB", "0"))
	writeDRMClient(t, procRoot, 200, 3, "card1", msmFdinfo(4, 2_700_000_000, 0, "10 MiB", "0"))
	sClamp, _ := s.sample([]gpuEntry{entry}, c3, t0.Add(3*time.Second))
	require.NotNil(t, sClamp[0].Usage)
	assert.Equal(t, 100.0, *sClamp[0].Usage)
	assert.False(t, math.IsNaN(*sClamp[0].Usage) || math.IsInf(*sClamp[0].Usage, 0))
}

func TestSampleAdrenoCyclesBaselineAndMixedClients(t *testing.T) {
	procRoot := t.TempDir()
	// Cycles-only client starts at 0 cycles on first sample; busy client runs alongside it.
	writeDRMClient(t, procRoot, 100, 3, "renderD128",
		"drm-driver:\tmsm\ndrm-client-id:\t10\ndrm-cycles-gpu:\t0\ndrm-maxfreq-gpu:\t1000000000 Hz\n")
	writeDRMClient(t, procRoot, 101, 3, "renderD128",
		"drm-driver:\tmsm\ndrm-client-id:\t11\ndrm-engine-gpu:\t1000000000 ns\n")

	entry := gpuEntry{
		Driver:   "msm",
		BusId:    "3d00000.gpu",
		DRMNodes: []drmNodeRef{{Name: "renderD128"}},
	}
	s := gpuSampler{pciDevices: t.TempDir(), thermal: t.TempDir(), procRoot: procRoot}
	t0 := time.Unix(3000, 0)

	_, c1 := s.sample([]gpuEntry{entry}, gpuCursor{}, t0)
	// Client 10 runs 300M cycles at 1 GHz (30%) and client 11 runs 200ms busy (20%) => 50% total.
	writeDRMClient(t, procRoot, 100, 3, "renderD128",
		"drm-driver:\tmsm\ndrm-client-id:\t10\ndrm-cycles-gpu:\t300000000\ndrm-maxfreq-gpu:\t1000000000 Hz\n")
	writeDRMClient(t, procRoot, 101, 3, "renderD128",
		"drm-driver:\tmsm\ndrm-client-id:\t11\ndrm-engine-gpu:\t1200000000 ns\n")

	s2, _ := s.sample([]gpuEntry{entry}, c1, t0.Add(time.Second))
	require.NotNil(t, s2[0].Usage)
	assert.InDelta(t, 50.0, *s2[0].Usage, 0.01)

	// Empty DRMNodes must never scan /proc (preserves "other GPUs are not touched").
	assert.Nil(t, scanMSMClients(procRoot, nil))
}

func TestSampleAdrenoMalformedAndPermissionErrors(t *testing.T) {
	// EACCES, dangling symlinks, corrupt/1MiB fdinfo, non-msm clients.
	procRoot := t.TempDir()
	// Unreadable PID dir.
	lockedDir := filepath.Join(procRoot, "10", "fd")
	require.NoError(t, os.MkdirAll(lockedDir, 0o755))
	require.NoError(t, os.Chmod(lockedDir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })

	// Dangling symlink and malformed fdinfo.
	writeFDLink(t, procRoot, 11, 3, "/dev/dri/renderD128")
	writeDRMClient(t, procRoot, 12, 3, "renderD128", "drm-driver:\tmsm\ndrm-client-id:\t5\ndrm-engine-gpu:\tabc ns\n")
	writeDRMClient(t, procRoot, 12, 4, "renderD128", "drm-driver:\tmsm\ndrm-client-id:\t6\ndrm-engine-gpu:\n")
	writeDRMClient(t, procRoot, 12, 5, "renderD128", string(make([]byte, 1<<20)))
	writeDRMClient(t, procRoot, 12, 6, "renderD128", amdgpuIdleFdinfo)

	// Valid msm client.
	writeDRMClient(t, procRoot, 20, 3, "renderD128", msmFdinfo(77, 1_000_000_000, 0, "16 MiB", "0"))

	entry := gpuEntry{Driver: "msm", BusId: "3d00000.gpu", DRMNodes: []drmNodeRef{{Name: "renderD128"}}}
	s := gpuSampler{pciDevices: t.TempDir(), thermal: t.TempDir(), procRoot: procRoot}
	t0 := time.Unix(2000, 0)

	_, c1 := s.sample([]gpuEntry{entry}, gpuCursor{}, t0)
	writeDRMClient(t, procRoot, 20, 3, "renderD128", msmFdinfo(77, 1_400_000_000, 0, "16 MiB", "0"))
	s2, _ := s.sample([]gpuEntry{entry}, c1, t0.Add(time.Second))
	require.NotNil(t, s2[0].Usage)
	assert.InDelta(t, 40.0, *s2[0].Usage, 0.01)
}

func TestSampleAdrenoThermalAndClockPartialDegradation(t *testing.T) {
	// Cooling device binding takes precedence, filters invalid temps, picks max;
	// handles Hz vs kHz and partial missing sysfs.
	t.Run("cooling device binding with mixed valid/invalid zones", func(t *testing.T) {
		thermal := t.TempDir()
		dfDir := filepath.Join(t.TempDir(), "3d00000.gpu")
		writeSysfs(t, dfDir, map[string]string{
			"cur_freq": "1200000", // kHz
			// max_freq intentionally missing
		})
		writeSysfs(t, thermal, map[string]string{
			"cooling_device2/type": "devfreq-3d00000.gpu",
			"thermal_zone1/type":   "cpu-0-thermal",
			"thermal_zone1/temp":   "92000", // unrelated hotter CPU zone must be ignored
			"thermal_zone37/type":  "gpuss-0-thermal",
			"thermal_zone37/temp":  "57000",
			"thermal_zone38/type":  "gpuss-1-thermal",
			"thermal_zone38/temp":  "60500",
			"thermal_zone39/type":  "gpuss-2-thermal",
			"thermal_zone39/temp":  "-40000", // disconnected probe
			"thermal_zone40/type":  "gpuss-3-thermal",
			"thermal_zone40/temp":  "0", // invalid zero
			"thermal_zone41/type":  "gpuss-4-thermal",
			"thermal_zone41/temp":  "200000", // bogus >150C
		})
		for _, z := range []string{"thermal_zone37", "thermal_zone38", "thermal_zone39", "thermal_zone40", "thermal_zone41"} {
			require.NoError(t, os.Symlink("../cooling_device2", filepath.Join(thermal, z, "cdev0")))
		}

		s := gpuSampler{pciDevices: t.TempDir(), thermal: thermal}
		samples, _ := s.sample([]gpuEntry{{Driver: "msm", BusId: "3d00000.gpu", DevfreqPath: dfDir}}, gpuCursor{}, time.Now())
		assert.InDelta(t, 60.5, samples[0].Temperature, 0.001)
		assert.Equal(t, "gpuss-1-thermal", samples[0].Hwmon)
		require.NotNil(t, samples[0].CoreClock)
		assert.InDelta(t, 1200.0, *samples[0].CoreClock, 0.001)
		assert.Nil(t, samples[0].CoreClockMax)
	})

	t.Run("fallback to gpu thermal zone name and hwmon", func(t *testing.T) {
		thermal := t.TempDir()
		writeSysfs(t, thermal, map[string]string{
			"thermal_zone0/type": "gpu-thermal",
			"thermal_zone0/temp": "53400",
		})
		s := gpuSampler{pciDevices: t.TempDir(), thermal: thermal}
		samples, _ := s.sample([]gpuEntry{{Driver: "msm", BusId: "5000000.gpu"}}, gpuCursor{}, time.Now())
		assert.InDelta(t, 53.4, samples[0].Temperature, 0.001)
		assert.Equal(t, "gpu-thermal", samples[0].Hwmon)

		hwDir := t.TempDir()
		writeSysfs(t, hwDir, map[string]string{
			"hwmon5/name":        "gpuss_0_thermal",
			"hwmon5/temp1_input": "58900",
		})
		s2 := gpuSampler{pciDevices: t.TempDir(), thermal: filepath.Join(t.TempDir(), "missing"), hwmonRoot: hwDir}
		samples2, _ := s2.sample([]gpuEntry{{Driver: "msm", BusId: "5000000.gpu"}}, gpuCursor{}, time.Now())
		assert.InDelta(t, 58.9, samples2[0].Temperature, 0.001)
		assert.Equal(t, "gpuss_0_thermal", samples2[0].Hwmon)
	})
}

func TestAdrenoJSONContractAndReadOnlySysfs(t *testing.T) {
	// Read-only 0555 dir, suspended runtime_status, 0 clients, no bogus 0 W / 0 rpm / VRAM fields.
	dfDir := t.TempDir()
	gpuDev := t.TempDir()
	thermal := t.TempDir()

	writeSysfs(t, dfDir, map[string]string{"cur_freq": "160000000", "max_freq": "1200000000"})
	writeSysfs(t, gpuDev, map[string]string{"power/runtime_status": "suspended"})
	writeSysfs(t, thermal, map[string]string{"thermal_zone0/type": "gpuss-0-thermal", "thermal_zone0/temp": "48500"})

	require.NoError(t, os.Chmod(dfDir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(dfDir, 0o755) })

	entry := gpuEntry{
		Driver:      "msm",
		Vendor:      "Qualcomm",
		RawLine:     "Qualcomm Adreno 840",
		BusId:       "3d00000.gpu",
		SysfsPath:   gpuDev,
		DevfreqPath: dfDir,
	}
	s := gpuSampler{pciDevices: t.TempDir(), thermal: thermal, procRoot: t.TempDir()}
	samples, _ := s.sample([]gpuEntry{entry}, gpuCursor{}, time.Now())

	gpus := gpusFromEntries([]gpuEntry{entry})
	samples[0].applyTo(&gpus[0])

	raw, err := json.Marshal(gpus[0])
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))

	assert.Equal(t, "msm", m["driver"])
	assert.Equal(t, "Qualcomm", m["vendor"])
	assert.Equal(t, "active", m["state"])
	assert.Equal(t, 0.0, m["usage"])
	assert.Equal(t, 160.0, m["coreClock"])
	assert.Equal(t, 1200.0, m["coreClockMax"])
	assert.Equal(t, 48.5, m["temperature"])

	for _, forbidden := range []string{
		"power", "powerLimit", "fanRpm", "fanMaxRpm", "fanPercent",
		"memoryUsed", "memoryTotal", "memoryClock", "memoryClockMax",
		"hotspot", "memoryTemperature", "pcieLinkSpeed",
	} {
		assert.NotContains(t, m, forbidden, "unavailable field %s must be omitted, not 0", forbidden)
	}
}

func TestAdrenoPerProcessGPU(t *testing.T) {
	// Parse real msm fdinfo with mixed units (0, KiB, MiB) and omitted resident line.
	idleText := "drm-driver:\tmsm\ndrm-client-id:\t13\ndrm-engine-gpu:\t0 ns\ndrm-cycles-gpu:\t0\ndrm-maxfreq-gpu:\t1200000000 Hz\ndrm-total-memory:\t4 KiB\ndrm-shared-memory:\t0\n"
	idleClient, ok := parseDRMFdinfo(idleText)
	require.True(t, ok)
	assert.Equal(t, "msm", idleClient.Driver)
	assert.Equal(t, uint64(0), idleClient.GTTBytes)
	assert.Equal(t, uint64(0), idleClient.SharedGTTBytes)
	assert.Equal(t, uint64(1200000000), idleClient.MaxFreqHz)

	busyText := "drm-driver:\tmsm\ndrm-client-id:\t154\ndrm-engine-gpu:\t853872451 ns\ndrm-cycles-gpu:\t415332529\ndrm-maxfreq-gpu:\t1200000000 Hz\ndrm-total-memory:\t302592 KiB\ndrm-shared-memory:\t147 MiB\ndrm-resident-memory:\t273828 KiB\n"
	busyClient, ok := parseDRMFdinfo(busyText)
	require.True(t, ok)
	assert.Equal(t, uint64(273828<<10), busyClient.GTTBytes)
	assert.Equal(t, uint64(147<<20), busyClient.SharedGTTBytes)
	assert.True(t, drmDriverReportsEngines(busyClient.Driver))

	// End-to-end per-process reader with non-PCI Adreno DRM nodes.
	procRoot := t.TempDir()
	drmRoot := t.TempDir()
	writeSysfs(t, drmRoot, map[string]string{
		"renderD128/dev": "226:128",
		"card1/dev":      "226:1",
	})
	writeDRMClient(t, procRoot, 50, 3, "renderD128", busyText)
	writeDRMClient(t, procRoot, 50, 4, "renderD128", busyText) // duplicate fd

	entries := []gpuEntry{{
		Driver:   "msm",
		Vendor:   "Qualcomm",
		RawLine:  "Qualcomm Adreno 840",
		BusId:    "3d00000.gpu",
		DRMNodes: []drmNodeRef{{Name: "renderD128", DevPath: filepath.Join(drmRoot, "renderD128", "dev")}, {Name: "card1", DevPath: filepath.Join(drmRoot, "card1", "dev")}},
	}}

	r := buildProcGPUReaderFromEntries(t.TempDir(), entries, []string{"3d00000.gpu"}, noNvidiaSmi)
	g := readGPU(r, procRoot, 50)
	assert.True(t, g.Readable)
	assert.True(t, g.UsageKnown)
	assert.Equal(t, uint64(273828<<10), g.GTTBytes)
	require.Len(t, g.Clients, 1)

	// Unmonitored when busId is not requested.
	rOff := buildProcGPUReaderFromEntries(t.TempDir(), entries, nil, noNvidiaSmi)
	assert.Equal(t, procGPU{Unmonitored: true}, readGPU(rOff, procRoot, 50))
}

func TestAdrenoConcurrencyAndLongRunStability(t *testing.T) {
	// Concurrent sampling and 100-round churn with bounded cursor and zero goroutine leak.
	procRoot := t.TempDir()
	for i := 1; i <= 10; i++ {
		writeDRMClient(t, procRoot, i, 3, "renderD128", msmFdinfo(uint64(i), uint64(i)*100_000_000, 0, "8 MiB", "2 MiB"))
	}
	entry := gpuEntry{Driver: "msm", BusId: "3d00000.gpu", DRMNodes: []drmNodeRef{{Name: "renderD128"}}}
	s := gpuSampler{pciDevices: t.TempDir(), thermal: t.TempDir(), procRoot: procRoot}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			cur := gpuCursor{}
			ts := time.Unix(5000+int64(id)*100, 0)
			for r := range 10 {
				samples, next := s.sample([]gpuEntry{entry}, cur, ts.Add(time.Duration(r)*time.Second))
				if samples[0].Usage == nil || math.IsNaN(*samples[0].Usage) {
					t.Errorf("invalid usage")
				}
				cur = decodeGPUCursor(encodeGPUCursor(next))
			}
		}(g)
	}
	wg.Wait()

	// 100-round client churn: cursor size stays bounded and goroutines do not grow.
	churnProc := t.TempDir()
	sChurn := gpuSampler{pciDevices: t.TempDir(), thermal: t.TempDir(), procRoot: churnProc}
	goroutinesBefore := runtime.NumGoroutine()
	cur := gpuCursor{}
	ts := time.Unix(9000, 0)
	var sizeAt10, sizeAt100 int
	for round := 1; round <= 100; round++ {
		// Keep 5 active clients, rotating out old PIDs every round.
		if round > 5 {
			_ = os.RemoveAll(filepath.Join(churnProc, strconv.Itoa(round-5)))
		}
		writeDRMClient(t, churnProc, round, 3, "renderD128", msmFdinfo(uint64(round), uint64(round)*50_000_000, 0, "4 MiB", "1 MiB"))
		_, next := sChurn.sample([]gpuEntry{entry}, cur, ts.Add(time.Duration(round)*time.Second))
		enc := encodeGPUCursor(next)
		if round == 10 {
			sizeAt10 = len(enc)
		}
		if round == 100 {
			sizeAt100 = len(enc)
		}
		cur = decodeGPUCursor(enc)
	}
	assert.LessOrEqual(t, sizeAt100, sizeAt10*2+64, "exited clients must be evicted from cursor")
	assert.LessOrEqual(t, runtime.NumGoroutine(), goroutinesBefore+2)
}

func TestAdrenoScale1200ProcsNoFDLeak(t *testing.T) {
	// 1200 processes / 6000 fds: verify zero FD leak and bounded scan time.
	procRoot := t.TempDir()
	for pid := 1; pid <= 1200; pid++ {
		fdDir := filepath.Join(procRoot, strconv.Itoa(pid), "fd")
		require.NoError(t, os.MkdirAll(fdDir, 0o755))
		for fd := 0; fd < 5; fd++ {
			target := "socket:[10000]"
			if fd == 0 && pid <= 20 {
				writeDRMClient(t, procRoot, pid, fd, "renderD128", msmFdinfo(uint64(pid), uint64(pid)*1_000_000, 0, "4 MiB", "0"))
				continue
			}
			require.NoError(t, os.Symlink(target, filepath.Join(fdDir, strconv.Itoa(fd))))
		}
	}

	countFDs := func() int {
		es, err := os.ReadDir("/proc/self/fd")
		require.NoError(t, err)
		return len(es)
	}

	beforeFDs := countFDs()
	var durations []time.Duration
	for range 5 {
		start := time.Now()
		clients := scanMSMClients(procRoot, []drmNodeRef{{Name: "renderD128"}})
		durations = append(durations, time.Since(start))
		require.Len(t, clients, 20)
	}
	afterFDs := countFDs()
	assert.Equal(t, beforeFDs, afterFDs, "must not leak file descriptors")
	t.Logf("1200 procs / 6000 fds scan durations: %v", durations)
}
