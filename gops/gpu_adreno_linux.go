//go:build linux

package gops

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	devfreqRoot     = "/sys/class/devfreq"
	drmClassRoot    = "/sys/class/drm"
	kgslRoot        = "/sys/class/kgsl"
	deviceTreeRoot  = "/sys/firmware/devicetree/base"
	platformDevRoot = "/sys/bus/platform/devices"
	driDevRoot      = "/dev/dri"

	fdinfoMaxBytes = 64 << 10
	adrenoMinDtNs  = int64(time.Millisecond)
	drmMajorNumber = 226
)

// From include/uapi/drm/drm.h and include/uapi/drm/msm_drm.h.
const (
	msmPipe3D0     = 0x10
	msmParamGPUID  = 0x01
	msmParamChipID = 0x03
	adrenoMinTempC = 0.0
	adrenoMaxTempC = 150.0
)

var (
	// DRM_IOCTL_VERSION (nr=0x00) and DRM_IOCTL_MSM_GET_PARAM (nr=0x40).
	drmIoctlVersion    = uintptr(0xc0000000 | unsafe.Sizeof(drmVersion{})<<16 | 'd'<<8)
	msmIoctlGetParam   = uintptr(0xc0000000 | unsafe.Sizeof(msmParam{})<<16 | 'd'<<8 | 0x40)
	msmDRMDriverNames  = map[string]bool{"msm": true, "msm_dpu": true, "msm_mdp5": true, "msm_mdp4": true, "adreno": true}
	adrenoChipIDModels = map[uint32]string{
		0x44050a00: "Qualcomm Adreno 840",
		0x44050000: "Qualcomm Adreno 830",
		0x43050c00: "Qualcomm Adreno X1-85",
		0x43030c00: "Qualcomm Adreno X1-45",
		0x43051400: "Qualcomm Adreno 750",
		0x43050a00: "Qualcomm Adreno 740",
		0x07030000: "Qualcomm Adreno 730",
		0x06090000: "Qualcomm Adreno 690",
		0x06060000: "Qualcomm Adreno 660",
		0x06050000: "Qualcomm Adreno 650",
		0x06040000: "Qualcomm Adreno 640",
		0x06030500: "Qualcomm Adreno 635",
		0x06030000: "Qualcomm Adreno 630",
		0x06010800: "Qualcomm Adreno 618",
	}
)

type drmVersion struct {
	Major      int32
	Minor      int32
	Patchlevel int32
	NameLen    uintptr
	Name       uintptr
	DateLen    uintptr
	Date       uintptr
	DescLen    uintptr
	Desc       uintptr
}

type msmParam struct {
	Pipe  uint32
	Param uint32
	Value uint64
	Len   uint32
	Pad   uint32
}

type msmDeviceInfo struct {
	Driver string
	GPUID  uint64
	ChipID uint64
}

type gpuScanRoots struct {
	pci        string
	devfreq    string
	drm        string
	kgsl       string
	deviceTree string
	platform   string
	driDev     string
	msmProbe   func(renderPath string) (msmDeviceInfo, bool)
}

func defaultGPUScanRoots() gpuScanRoots {
	return gpuScanRoots{
		pci:        pciDevicesRoot,
		devfreq:    devfreqRoot,
		drm:        drmClassRoot,
		kgsl:       kgslRoot,
		deviceTree: deviceTreeRoot,
		platform:   platformDevRoot,
		driDev:     driDevRoot,
		msmProbe:   probeMSMDevice,
	}
}

func scanAdrenoEntries(roots gpuScanRoots) []gpuEntry {
	var entries []gpuEntry

	dfDirs, _ := filepath.Glob(filepath.Join(roots.devfreq, "*"))
	sort.Strings(dfDirs)
	for _, dfDir := range dfDirs {
		devDir := resolvePath(filepath.Join(dfDir, "device"))
		if devDir == "" {
			continue
		}
		driver := deviceDriver(devDir)
		compat := readOFCompatible(devDir)
		kind := classifyQualcommDevice(driver, compat)
		if kind == "" {
			continue
		}

		busId := strings.ToLower(filepath.Base(dfDir))
		if kind == "kgsl" {
			// Devfreq names on downstream KGSL kernels contain commas (e.g. "2c00000.qcom,kgsl-3d0"),
			// which conflict with comma-separated --gpu-pci-ids lists.
			busId = strings.ReplaceAll(busId, ",", "-")
			model := resolveKGSLModel(devDir, roots.kgsl, compat)
			entries = append(entries, gpuEntry{
				Priority:    0,
				Driver:      "kgsl",
				Vendor:      "Qualcomm",
				RawLine:     model,
				BusId:       busId,
				SysfsPath:   devDir,
				DevfreqPath: dfDir,
			})
			continue
		}

		drmNodes, renderName := findMSMDRMNodes(roots, devDir)
		model := resolveAdrenoModel(roots, devDir, compat, renderName)
		entries = append(entries, gpuEntry{
			Priority:    0,
			Driver:      "msm",
			Vendor:      "Qualcomm",
			RawLine:     model,
			BusId:       busId,
			SysfsPath:   devDir,
			DevfreqPath: dfDir,
			DRMNodes:    drmNodes,
		})
	}

	if len(entries) > 0 {
		return entries
	}

	// Fallback for kernels without CONFIG_PM_DEVFREQ: discover via /sys/class/drm.
	if e, ok := scanMSMDRMOnly(roots); ok {
		return []gpuEntry{e}
	}

	// Fallback for downstream Android/KGSL kernels without devfreq match.
	kgslDir := filepath.Join(roots.kgsl, "kgsl-3d0")
	if exists(kgslDir) {
		dfPath := ""
		if exists(filepath.Join(kgslDir, "devfreq")) {
			dfPath = filepath.Join(kgslDir, "devfreq")
		}
		model := formatKGSLModel(readTrimmed(filepath.Join(kgslDir, "gpu_model")))
		if model == "" {
			model = "Qualcomm Adreno GPU"
		}
		return []gpuEntry{{
			Priority:    0,
			Driver:      "kgsl",
			Vendor:      "Qualcomm",
			RawLine:     model,
			BusId:       "kgsl-3d0",
			SysfsPath:   kgslDir,
			DevfreqPath: dfPath,
		}}
	}

	return nil
}

func classifyQualcommDevice(driver string, compat []string) string {
	if strings.Contains(driver, "busmon") {
		return ""
	}
	for _, c := range compat {
		if strings.HasPrefix(c, "qcom,adreno-gmu") || strings.Contains(c, "busmon") {
			return ""
		}
	}
	switch driver {
	case "adreno":
		return "msm"
	case "kgsl", "kgsl-3d", "kgsl-3d0":
		return "kgsl"
	}
	for _, c := range compat {
		switch {
		case c == "qcom,adreno" || strings.HasPrefix(c, "qcom,adreno-"):
			return "msm"
		case strings.Contains(c, "kgsl-3d0"):
			return "kgsl"
		}
	}
	return ""
}

// findMSMDRMNodes matches DRM nodes for both separate_gpu_kms=1 (render node
// under the GPU platform device) and separate_gpu_kms=0 (DRM nodes under the
// msm_dpu display controller).
func findMSMDRMNodes(roots gpuScanRoots, gpuDevDir string) (nodes []drmNodeRef, renderName string) {
	seen := map[string]bool{}
	add := func(name, devPath string) {
		if seen[name] {
			return
		}
		seen[name] = true
		nodes = append(nodes, drmNodeRef{Name: name, DevPath: devPath})
		if renderName == "" && strings.HasPrefix(name, "renderD") {
			renderName = name
		}
	}

	drmEntries, _ := os.ReadDir(roots.drm)
	names := make([]string, 0, len(drmEntries))
	for _, e := range drmEntries {
		name := e.Name()
		if isDRMNodeName(name) {
			names = append(names, name)
		}
	}
	sort.Slice(names, func(i, j int) bool {
		ri, rj := strings.HasPrefix(names[i], "renderD"), strings.HasPrefix(names[j], "renderD")
		if ri != rj {
			return ri
		}
		return names[i] < names[j]
	})

	// Phase 1: exact match to the GPU platform device (separate_gpu_kms=1).
	gpuReal := resolvePath(gpuDevDir)
	for _, name := range names {
		nodeDir := filepath.Join(roots.drm, name)
		nodeDev := resolvePath(filepath.Join(nodeDir, "device"))
		if nodeDev != "" && nodeDev == gpuReal {
			add(name, filepath.Join(nodeDir, "dev"))
		}
	}

	// Also pick up nodes under <gpuDevDir>/drm directly when /sys/class/drm is absent.
	if localEntries, err := os.ReadDir(filepath.Join(gpuDevDir, "drm")); err == nil {
		for _, e := range localEntries {
			if isDRMNodeName(e.Name()) {
				add(e.Name(), filepath.Join(gpuDevDir, "drm", e.Name(), "dev"))
			}
		}
	}

	if len(nodes) > 0 {
		return nodes, renderName
	}

	// Phase 2: fallback for separate_gpu_kms=0 where card/renderD sit under msm_dpu.
	for _, name := range names {
		nodeDir := filepath.Join(roots.drm, name)
		nodeDev := resolvePath(filepath.Join(nodeDir, "device"))
		if nodeDev != "" && msmDRMDriverNames[deviceDriver(nodeDev)] {
			add(name, filepath.Join(nodeDir, "dev"))
		}
	}

	return nodes, renderName
}

func scanMSMDRMOnly(roots gpuScanRoots) (gpuEntry, bool) {
	drmEntries, _ := os.ReadDir(roots.drm)
	var nodes []drmNodeRef
	var renderName, devDir string

	for _, e := range drmEntries {
		name := e.Name()
		if !isDRMNodeName(name) {
			continue
		}
		nodeDir := filepath.Join(roots.drm, name)
		nodeDev := resolvePath(filepath.Join(nodeDir, "device"))
		if nodeDev == "" || exists(filepath.Join(nodeDev, "vendor")) {
			continue
		}
		drv := deviceDriver(nodeDev)
		if !msmDRMDriverNames[drv] {
			continue
		}
		nodes = append(nodes, drmNodeRef{Name: name, DevPath: filepath.Join(nodeDir, "dev")})
		if devDir == "" || drv == "adreno" {
			devDir = nodeDev
		}
		if renderName == "" && strings.HasPrefix(name, "renderD") {
			renderName = name
		}
	}
	if len(nodes) == 0 {
		return gpuEntry{}, false
	}

	compat := readOFCompatible(devDir)
	confirmedBySysfs := deviceDriver(devDir) == "adreno"
	for _, c := range compat {
		if strings.HasPrefix(c, "qcom,") {
			confirmedBySysfs = true
			break
		}
	}
	if !confirmedBySysfs && renderName != "" && roots.msmProbe != nil {
		if info, ok := roots.msmProbe(filepath.Join(roots.driDev, renderName)); !ok || info.Driver != "msm" {
			return gpuEntry{}, false
		}
	}

	model := resolveAdrenoModel(roots, devDir, compat, renderName)
	busId := strings.ToLower(renderName)
	if busId == "" {
		busId = strings.ToLower(nodes[0].Name)
	}
	return gpuEntry{
		Priority:  0,
		Driver:    "msm",
		Vendor:    "Qualcomm",
		RawLine:   model,
		BusId:     busId,
		SysfsPath: devDir,
		DRMNodes:  nodes,
	}, true
}

func isDRMNodeName(name string) bool {
	if strings.Contains(name, "-") {
		return false
	}
	return strings.HasPrefix(name, "renderD") || strings.HasPrefix(name, "card")
}

func resolveAdrenoModel(roots gpuScanRoots, devDir string, compat []string, renderName string) string {
	// Tier 1: GMU phandle compatible (qcom,adreno-gmu-840.1, qcom,adreno-gmu-x185.1).
	if name := lookupAdrenoGMUModel(roots, devDir); name != "" {
		return name
	}

	// Tier 2: GPU of_node/compatible (decimal e.g. qcom,adreno-630.2 or hex chip ID).
	var hexChipID uint32
	for _, c := range compat {
		raw, ok := strings.CutPrefix(c, "qcom,adreno-")
		if !ok || strings.HasPrefix(raw, "gmu") {
			continue
		}
		if token, _, hasDot := strings.Cut(raw, "."); hasDot {
			if name := formatAdrenoModelToken(token); name != "" {
				return name
			}
		} else if len(raw) == 8 {
			if id, err := strconv.ParseUint(raw, 16, 32); err == nil {
				hexChipID = uint32(id)
				if name := lookupAdrenoChipID(hexChipID); name != "" {
					return name
				}
			}
		}
	}

	// Tier 3: unprivileged DRM_IOCTL_MSM_GET_PARAM.
	if renderName != "" && roots.msmProbe != nil {
		if info, ok := roots.msmProbe(filepath.Join(roots.driDev, renderName)); ok && info.Driver == "msm" {
			if info.GPUID > 0 {
				return fmt.Sprintf("Qualcomm Adreno %d", info.GPUID)
			}
			if info.ChipID > 0 {
				chip32 := uint32(info.ChipID)
				if name := lookupAdrenoChipID(chip32); name != "" {
					return name
				}
				if hexChipID == 0 {
					hexChipID = chip32
				}
			}
		}
	}

	if name := adrenoGenerationFallback(hexChipID); name != "" {
		return name
	}
	return "Qualcomm Adreno GPU"
}

func lookupAdrenoGMUModel(roots gpuScanRoots, devDir string) string {
	phandleBytes, err := os.ReadFile(filepath.Join(devDir, "of_node", "qcom,gmu"))
	if err != nil || len(phandleBytes) != 4 {
		return ""
	}
	want := binary.BigEndian.Uint32(phandleBytes)
	if want == 0 {
		return ""
	}

	patterns := []string{
		filepath.Join(roots.platform, "*gmu*", "of_node", "phandle"),
		filepath.Join(roots.deviceTree, "soc@*", "*", "phandle"),
		filepath.Join(roots.deviceTree, "*", "phandle"),
	}
	for _, pat := range patterns {
		matches, _ := filepath.Glob(pat)
		for _, p := range matches {
			b, err := os.ReadFile(p)
			if err != nil || len(b) != 4 || binary.BigEndian.Uint32(b) != want {
				continue
			}
			for _, c := range parseNullStrings(readRawFile(filepath.Join(filepath.Dir(p), "compatible"))) {
				if name := parseAdrenoGMUCompatible(c); name != "" {
					return name
				}
			}
		}
	}
	return ""
}

func parseAdrenoGMUCompatible(c string) string {
	raw, ok := strings.CutPrefix(c, "qcom,adreno-gmu-")
	if !ok || strings.HasPrefix(raw, "wrapper") {
		return ""
	}
	token, _, _ := strings.Cut(raw, ".")
	return formatAdrenoModelToken(token)
}

func formatAdrenoModelToken(tok string) string {
	tok = strings.TrimSpace(tok)
	if len(tok) < 3 || len(tok) > 5 {
		return ""
	}
	if (tok[0] == 'x' || tok[0] == 'X') && len(tok) >= 4 && isDigit(tok[1]) && isDigit(tok[2]) && isDigit(tok[3]) {
		if len(tok) == 5 && !isASCIILetter(tok[4]) {
			return ""
		}
		return "Qualcomm Adreno X" + tok[1:2] + "-" + strings.ToUpper(tok[2:])
	}
	if isDigit(tok[0]) && isDigit(tok[1]) && isDigit(tok[2]) {
		if len(tok) == 3 || (len(tok) == 4 && isASCIILetter(tok[3])) {
			return "Qualcomm Adreno " + strings.ToUpper(tok)
		}
	}
	return ""
}

func lookupAdrenoChipID(chip32 uint32) string {
	if name, ok := adrenoChipIDModels[chip32&0xffffff00]; ok {
		return name
	}
	return ""
}

func adrenoGenerationFallback(chip32 uint32) string {
	switch chip32 >> 24 {
	case 0x44:
		return "Qualcomm Adreno 8xx"
	case 0x43, 0x07:
		return "Qualcomm Adreno 7xx"
	case 0x06:
		return "Qualcomm Adreno 6xx"
	case 0x05:
		return "Qualcomm Adreno 5xx"
	}
	return ""
}

func resolveKGSLModel(devDir, kgslBase string, compat []string) string {
	for _, p := range []string{
		filepath.Join(devDir, "gpu_model"),
		filepath.Join(kgslBase, "kgsl-3d0", "gpu_model"),
	} {
		if name := formatKGSLModel(readTrimmed(p)); name != "" {
			return name
		}
	}
	for _, c := range compat {
		if raw, ok := strings.CutPrefix(c, "qcom,adreno-"); ok {
			token, _, _ := strings.Cut(raw, ".")
			if name := formatAdrenoModelToken(token); name != "" {
				return name
			}
		}
	}
	return "Qualcomm Adreno GPU"
}

func formatKGSLModel(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	lower := strings.ToLower(raw)
	if rest, ok := strings.CutPrefix(lower, "adreno"); ok {
		rest = strings.TrimSpace(rest)
		// Strip trailing revision suffix such as "650v2".
		if idx := strings.IndexByte(rest, 'v'); idx >= 3 {
			rest = rest[:idx]
		}
		if name := formatAdrenoModelToken(rest); name != "" {
			return name
		}
	}
	if strings.Contains(lower, "adreno") {
		if strings.HasPrefix(lower, "qualcomm ") {
			return raw
		}
		return "Qualcomm " + raw
	}
	return "Qualcomm Adreno " + raw
}

func probeMSMDevice(renderPath string) (msmDeviceInfo, bool) {
	fd, err := unix.Open(renderPath, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return msmDeviceInfo{}, false
	}
	defer func() { _ = unix.Close(fd) }()

	var nameBuf [32]byte
	ver := drmVersion{
		NameLen: uintptr(len(nameBuf)),
		Name:    uintptr(unsafe.Pointer(&nameBuf[0])),
	}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), drmIoctlVersion, uintptr(unsafe.Pointer(&ver)))
	runtime.KeepAlive(nameBuf)
	if errno != 0 {
		return msmDeviceInfo{}, false
	}
	nameLen := min(int(ver.NameLen), len(nameBuf))
	info := msmDeviceInfo{Driver: string(bytes.TrimRight(nameBuf[:nameLen], "\x00"))}
	if info.Driver != "msm" {
		return info, true
	}

	if v, ok := msmGetParam(fd, msmParamGPUID); ok {
		info.GPUID = v
	}
	if v, ok := msmGetParam(fd, msmParamChipID); ok {
		info.ChipID = v
	}
	return info, true
}

func msmGetParam(fd int, param uint32) (uint64, bool) {
	req := msmParam{Pipe: msmPipe3D0, Param: param}
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), msmIoctlGetParam, uintptr(unsafe.Pointer(&req)))
	if errno != 0 {
		return 0, false
	}
	return req.Value, true
}

// readAdrenoGPU collects live metrics passively without waking the GPU.
func (s gpuSampler) readAdrenoGPU(entry gpuEntry, sample *gpuSample, prev, next gpuCursor) {
	if entry.DevfreqPath != "" {
		sample.CoreClock = readFreqMHz(filepath.Join(entry.DevfreqPath, "cur_freq"))
		sample.CoreClockMax = readFreqMHz(filepath.Join(entry.DevfreqPath, "max_freq"))
	}
	if entry.Driver == "kgsl" && entry.SysfsPath != "" {
		if sample.CoreClock == nil {
			sample.CoreClock = readFreqMHz(filepath.Join(entry.SysfsPath, "clock_mhz"))
		}
		if sample.CoreClock == nil {
			sample.CoreClock = readFreqMHz(filepath.Join(entry.SysfsPath, "gpuclk"))
		}
		if sample.CoreClockMax == nil {
			sample.CoreClockMax = readFreqMHz(filepath.Join(entry.SysfsPath, "max_gpuclk"))
		}
	}

	if temp, zone := s.readAdrenoTemperature(entry.DevfreqPath); temp > 0 {
		sample.Temperature = temp
		sample.Hwmon = zone
	}

	if entry.Driver == "kgsl" {
		sample.Usage = new(readKGSLUsage(entry.SysfsPath, entry.BusId, prev, next))
		return
	}

	var clients map[uint64]msmClientSample
	if s.procRoot != "" {
		clients = scanMSMClients(s.procRoot, entry.DRMNodes)
	}

	var maxFreqHz uint64
	for _, c := range clients {
		maxFreqHz = max(maxFreqHz, c.MaxFreqHz)
	}
	if sample.CoreClockMax == nil && maxFreqHz > 0 {
		sample.CoreClockMax = normalizeFreqMHz(float64(maxFreqHz))
	}

	usage := computeMSMUsage(entry.BusId, clients, sample.CoreClockMax, prev, next)
	sample.Usage = new(usage)

	// Deduplicated UMA resident estimate: each client's private pages plus half
	// of shared DMA-BUF pages (counted on both app and compositor).
	var privateBytes, sharedBytes uint64
	for _, c := range clients {
		if c.ResidentBytes > c.SharedBytes {
			privateBytes += c.ResidentBytes - c.SharedBytes
		}
		sharedBytes += c.SharedBytes
	}
	if gttUsed := privateBytes + sharedBytes/2; gttUsed > 0 {
		sample.GTTUsed = new(gttUsed / 1024)
		if s.procRoot != "" {
			if memTotalKB := readMemTotalKB(filepath.Join(s.procRoot, "meminfo")); memTotalKB > 0 {
				sample.GTTTotal = new(memTotalKB / 2)
			}
		}
	}
}

type msmClientSample struct {
	BusyNs        uint64
	HasBusy       bool
	Cycles        uint64
	HasCycles     bool
	MaxFreqHz     uint64
	ResidentBytes uint64
	SharedBytes   uint64
}

func computeMSMUsage(busId string, clients map[uint64]msmClientSample, maxClockMHz *float64, prev, next gpuCursor) float64 {
	var fallbackMaxFreqHz float64
	for id, c := range clients {
		idStr := strconv.FormatUint(id, 10)
		if c.HasBusy {
			next.set(busId, "msm:"+idStr, c.BusyNs)
		} else if c.HasCycles {
			next.set(busId, "msm-cyc:"+idStr, c.Cycles)
		}
		if float64(c.MaxFreqHz) > fallbackMaxFreqHz {
			fallbackMaxFreqHz = float64(c.MaxFreqHz)
		}
	}
	if fallbackMaxFreqHz == 0 && maxClockMHz != nil && *maxClockMHz > 0 {
		fallbackMaxFreqHz = *maxClockMHz * 1e6
	}

	dtNs := next.Timestamp - prev.Timestamp
	if prev.Timestamp <= 0 || dtNs < adrenoMinDtNs {
		return 0
	}

	prevCounters := prev.Counters[busId]
	if len(prevCounters) == 0 {
		return 0
	}

	dtSec := float64(dtNs) / float64(time.Second)
	var totalFraction float64
	for id, c := range clients {
		idStr := strconv.FormatUint(id, 10)
		if c.HasBusy {
			oldNs, had := prevCounters["msm:"+idStr]
			if had && c.BusyNs >= oldNs {
				totalFraction += float64(c.BusyNs-oldNs) / float64(dtNs)
			}
			continue
		}
		if c.HasCycles {
			oldCyc, had := prevCounters["msm-cyc:"+idStr]
			freqHz := float64(c.MaxFreqHz)
			if freqHz <= 0 {
				freqHz = fallbackMaxFreqHz
			}
			if had && c.Cycles >= oldCyc && freqHz > 0 {
				totalFraction += float64(c.Cycles-oldCyc) / (dtSec * freqHz)
			}
		}
	}
	return clampPercent(totalFraction * 100)
}

func clampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v >= 100 {
		return 100
	}
	return v
}

// scanMSMClients aggregates msm DRM fdinfo across all readable processes,
// deduplicated globally by drm-client-id.
func scanMSMClients(procRoot string, drmNodes []drmNodeRef) map[uint64]msmClientSample {
	if len(drmNodes) == 0 {
		return nil
	}
	pids, err := listProcPIDs(procRoot)
	if err != nil {
		return nil
	}

	allowedNames := make(map[string]bool, len(drmNodes))
	allowedDevs := make(map[uint64]bool, len(drmNodes))
	for _, n := range drmNodes {
		allowedNames[n.Name] = true
		if devNum, ok := readDevNumber(n.DevPath); ok {
			allowedDevs[devNum] = true
		}
	}

	clients := map[uint64]msmClientSample{}
	dentsBuf := make([]byte, 8<<10)
	linkBuf := make([]byte, 64)
	infoBuf := make([]byte, fdinfoMaxBytes)

	for _, pid := range pids {
		scanPIDMSMClients(procRoot, pid, allowedNames, allowedDevs, dentsBuf, linkBuf, infoBuf, clients)
	}
	return clients
}

func scanPIDMSMClients(
	procRoot string,
	pid int32,
	allowedNames map[string]bool,
	allowedDevs map[uint64]bool,
	dentsBuf []byte,
	linkBuf []byte,
	infoBuf []byte,
	clients map[uint64]msmClientSample,
) {
	pidDir := filepath.Join(procRoot, strconv.Itoa(int(pid)))
	dirfd, err := unix.Open(filepath.Join(pidDir, "fd"), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer func() { _ = unix.Close(dirfd) }()

	for {
		n, err := unix.Getdents(dirfd, dentsBuf)
		if err != nil || n <= 0 {
			return
		}
		for off := 0; off+19 < n; {
			reclen := int(binary.NativeEndian.Uint16(dentsBuf[off+16:]))
			if reclen <= 0 || off+reclen > n {
				break
			}
			rawName := dentsBuf[off+19 : off+reclen]
			off += reclen
			if zero := bytes.IndexByte(rawName, 0); zero >= 0 {
				rawName = rawName[:zero]
			}
			if !isAllDigits(rawName) {
				continue
			}
			name := string(rawName)
			if !isMSMNodeFD(dirfd, name, allowedNames, allowedDevs, linkBuf) {
				continue
			}
			readN, ok := readCappedInto(filepath.Join(pidDir, "fdinfo", name), infoBuf)
			if !ok {
				continue
			}
			client, ok := parseDRMFdinfo(string(infoBuf[:readN]))
			if !ok || client.Driver != "msm" {
				continue
			}

			cur := clients[client.ID]
			if gpu, hasGPU := client.Engines["gpu"]; hasGPU {
				if gpu.HasBusy {
					cur.HasBusy = true
					cur.BusyNs = max(cur.BusyNs, gpu.BusyNs)
				}
				if gpu.HasCycles {
					cur.HasCycles = true
					cur.Cycles = max(cur.Cycles, gpu.Cycles)
				}
			}
			cur.MaxFreqHz = max(cur.MaxFreqHz, client.MaxFreqHz)
			cur.ResidentBytes = max(cur.ResidentBytes, client.GTTBytes)
			cur.SharedBytes = max(cur.SharedBytes, client.SharedGTTBytes)
			clients[client.ID] = cur
		}
	}
}

func isAllDigits(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func isMSMNodeFD(dirfd int, name string, allowedNames map[string]bool, allowedDevs map[uint64]bool, linkBuf []byte) bool {
	var stx unix.Statx_t
	if err := unix.Statx(dirfd, name, fdStatxFlags, unix.STATX_TYPE, &stx); err == nil {
		if stx.Mode&unix.S_IFMT != unix.S_IFCHR {
			return false
		}
		if len(allowedDevs) > 0 {
			if allowedDevs[unix.Mkdev(stx.Rdev_major, stx.Rdev_minor)] {
				return true
			}
			if stx.Rdev_major != drmMajorNumber {
				return false
			}
		}
	}
	n, err := unix.Readlinkat(dirfd, name, linkBuf)
	if err != nil {
		return false
	}
	target := linkBuf[:n]
	if !bytes.HasPrefix(target, driPrefix) {
		return false
	}
	return allowedNames[string(target[len(driPrefix):])]
}

func (s gpuSampler) readAdrenoTemperature(devfreqPath string) (float64, string) {
	entries, _ := os.ReadDir(s.thermal)

	// Priority 1: thermal zones bound to this GPU's devfreq cooling device.
	if devfreqPath != "" && len(entries) > 0 {
		wantType := "devfreq-" + filepath.Base(devfreqPath)
		cdevs := map[string]bool{}
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), "cooling_device") {
				continue
			}
			if readTrimmed(filepath.Join(s.thermal, e.Name(), "type")) == wantType {
				cdevs[e.Name()] = true
			}
		}
		if len(cdevs) > 0 {
			var best float64
			var bestZone string
			for _, e := range entries {
				if !strings.HasPrefix(e.Name(), "thermal_zone") {
					continue
				}
				zoneDir := filepath.Join(s.thermal, e.Name())
				if !zoneHasCoolingDevice(zoneDir, cdevs) {
					continue
				}
				if temp, ok := readValidThermalTemp(zoneDir); ok && temp > best {
					best = temp
					bestZone = readTrimmed(filepath.Join(zoneDir, "type"))
					if bestZone == "" {
						bestZone = e.Name()
					}
				}
			}
			if best > 0 {
				return best, bestZone
			}
		}
	}

	// Priority 2: fallback to GPU thermal zone naming patterns.
	var best float64
	var bestZone string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "thermal_zone") {
			continue
		}
		zoneDir := filepath.Join(s.thermal, e.Name())
		ztype := readTrimmed(filepath.Join(zoneDir, "type"))
		if !isAdrenoThermalName(ztype) {
			continue
		}
		if temp, ok := readValidThermalTemp(zoneDir); ok && temp > best {
			best = temp
			bestZone = ztype
		}
	}
	if best > 0 {
		return best, bestZone
	}

	// Priority 3: fallback to /sys/class/hwmon GPU thermal sensors.
	if s.hwmonRoot != "" {
		hwEntries, _ := os.ReadDir(s.hwmonRoot)
		for _, e := range hwEntries {
			if !strings.HasPrefix(e.Name(), "hwmon") {
				continue
			}
			hwDir := filepath.Join(s.hwmonRoot, e.Name())
			name := readTrimmed(filepath.Join(hwDir, "name"))
			if !isAdrenoThermalName(name) {
				continue
			}
			milli, ok := readInt(filepath.Join(hwDir, "temp1_input"))
			if !ok {
				continue
			}
			temp := float64(milli) / 1000.0
			if temp > adrenoMinTempC && temp < adrenoMaxTempC && temp > best {
				best = temp
				bestZone = name
			}
		}
	}
	return best, bestZone
}

func isAdrenoThermalName(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "gpuss") || strings.HasPrefix(lower, "gpu") || strings.Contains(lower, "adreno")
}

func zoneHasCoolingDevice(zoneDir string, cdevs map[string]bool) bool {
	links, _ := filepath.Glob(filepath.Join(zoneDir, "cdev[0-9]*"))
	for _, link := range links {
		target, err := os.Readlink(link)
		if err == nil && cdevs[filepath.Base(target)] {
			return true
		}
	}
	return false
}

func readValidThermalTemp(zoneDir string) (float64, bool) {
	milli, ok := readInt(filepath.Join(zoneDir, "temp"))
	if !ok {
		return 0, false
	}
	temp := float64(milli) / 1000.0
	if temp <= adrenoMinTempC || temp >= adrenoMaxTempC {
		return 0, false
	}
	return temp, true
}

func readFreqMHz(path string) *float64 {
	v := readFloat(path)
	if v == nil || *v <= 0 {
		return nil
	}
	return normalizeFreqMHz(*v)
}

func normalizeFreqMHz(v float64) *float64 {
	if v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	switch {
	case v >= 1e7:
		return new(v / 1e6)
	case v >= 1e4:
		return new(v / 1e3)
	default:
		return new(v)
	}
}

func readKGSLUsage(kgslDir, busId string, prev, next gpuCursor) float64 {
	if kgslDir == "" {
		return 0
	}
	if s := strings.TrimSuffix(readTrimmed(filepath.Join(kgslDir, "gpu_busy_percentage")), "%"); s != "" {
		if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return clampPercent(v)
		}
	}
	fields := strings.Fields(readTrimmed(filepath.Join(kgslDir, "gpubusy")))
	if len(fields) == 2 {
		busy, err1 := strconv.ParseUint(fields[0], 10, 64)
		total, err2 := strconv.ParseUint(fields[1], 10, 64)
		if err1 == nil && err2 == nil {
			next.set(busId, "kgsl:busy", busy)
			next.set(busId, "kgsl:total", total)
			if prev.Timestamp > 0 && next.Timestamp > prev.Timestamp {
				prevC := prev.Counters[busId]
				pb, ok1 := prevC["kgsl:busy"]
				pt, ok2 := prevC["kgsl:total"]
				if ok1 && ok2 && busy >= pb && total > pt {
					return clampPercent(float64(busy-pb) / float64(total-pt) * 100)
				}
			}
			if total > 0 {
				return clampPercent(float64(busy) / float64(total) * 100)
			}
		}
	}
	return 0
}

func readMemTotalKB(path string) uint64 {
	data, ok := readCappedFile(path, 8192)
	if !ok {
		return 0
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				v, err := strconv.ParseUint(fields[0], 10, 64)
				if err == nil {
					return v
				}
			}
			break
		}
	}
	return 0
}

func readCappedFile(path string, maxBytes int) ([]byte, bool) {
	buf := make([]byte, maxBytes)
	n, ok := readCappedInto(path, buf)
	if !ok {
		return nil, false
	}
	return buf[:n], true
}

func readCappedInto(path string, buf []byte) (int, bool) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, false
	}
	total := 0
	for total < len(buf) {
		n, rerr := unix.Read(fd, buf[total:])
		if n > 0 {
			total += n
		}
		if rerr == unix.EINTR {
			continue
		}
		if rerr != nil {
			_ = unix.Close(fd)
			return total, total > 0
		}
		if n == 0 {
			break
		}
	}
	_ = unix.Close(fd)
	return total, true
}

func resolvePath(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	if exists(path) {
		return path
	}
	return ""
}

func deviceDriver(devDir string) string {
	if drv := boundDriver(devDir, ""); drv != "" {
		return drv
	}
	return ueventValue(filepath.Join(devDir, "uevent"), "DRIVER")
}

func readOFCompatible(devDir string) []string {
	if b := readRawFile(filepath.Join(devDir, "of_node", "compatible")); len(b) > 0 {
		return parseNullStrings(b)
	}
	var out []string
	for line := range strings.SplitSeq(readTrimmed(filepath.Join(devDir, "uevent")), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(k, "OF_COMPATIBLE_") || k == "OF_COMPATIBLE_N" {
			continue
		}
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func ueventValue(path, key string) string {
	prefix := key + "="
	for line := range strings.SplitSeq(readTrimmed(path), "\n") {
		if v, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func readRawFile(path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return data
}

func parseNullStrings(b []byte) []string {
	var out []string
	for part := range bytes.SplitSeq(b, []byte{0}) {
		s := strings.TrimSpace(string(part))
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
