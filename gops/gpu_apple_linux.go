//go:build linux

package gops

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	appleDRMClassRoot   = "/sys/class/drm"
	appleDeviceTreeRoot = "/sys/firmware/devicetree/base"

	appleFdinfoMaxBytes = 64 << 10
	appleMinDtNs        = int64(time.Millisecond)
	appleDRMMajor       = 226
	appleMinTempC       = 0.0
	appleMaxTempC       = 150.0
)

type appleScanRoots struct {
	drm        string
	deviceTree string
}

func defaultAppleScanRoots() appleScanRoots {
	return appleScanRoots{
		drm:        appleDRMClassRoot,
		deviceTree: appleDeviceTreeRoot,
	}
}

var (
	appleSoCModels = map[string]string{
		"t8103": "Apple M1",
		"t6000": "Apple M1 Pro",
		"t6001": "Apple M1 Max",
		"t6002": "Apple M1 Ultra",
		"t8112": "Apple M2",
		"t6020": "Apple M2 Pro",
		"t6021": "Apple M2 Max",
		"t6022": "Apple M2 Ultra",
		"t8122": "Apple M3",
		"t6030": "Apple M3 Pro",
		"t6031": "Apple M3 Max",
		"t6034": "Apple M3 Max",
		"t6032": "Apple M3 Ultra",
		"t8132": "Apple M4",
		"t6040": "Apple M4 Pro",
		"t6041": "Apple M4 Max",
		"t6042": "Apple M4 Ultra",
		"t8140": "Apple A18 Pro",
		"t8142": "Apple M5",
		"t6050": "Apple M5 Pro",
		"t6051": "Apple M5 Max",
		"t6052": "Apple M5 Ultra",
	}

	appleAGXArchModels = map[string]string{
		"g13g": "Apple M1",
		"g13s": "Apple M1 Pro",
		"g13c": "Apple M1 Max",
		"g13d": "Apple M1 Ultra",
		"g14g": "Apple M2",
		"g14s": "Apple M2 Pro",
		"g14c": "Apple M2 Max",
		"g14d": "Apple M2 Ultra",
		"g15g": "Apple M3",
		"g15s": "Apple M3 Pro",
		"g15c": "Apple M3 Max",
		"g15d": "Apple M3 Ultra",
		"g16g": "Apple M4",
		"g16s": "Apple M4 Pro",
		"g16c": "Apple M4 Max",
		"g16d": "Apple M4 Ultra",
		"g17g": "Apple M5",
		"g17s": "Apple M5 Pro",
		"g17c": "Apple M5 Max",
		"g17d": "Apple M5 Ultra",
	}

	appleModelChipRe = regexp.MustCompile(`\b(M\d+(?:\s+(?:Pro|Max|Ultra))?|A\d{2}(?:\s+Pro)?)\b`)
)

func isAppleAGXDriver(driver string) bool {
	return driver == "asahi" || driver == "drm_aurora" || driver == "aurora-agx"
}

func isAppleDisplayDevice(driver string, compat []string) bool {
	if driver == "apple-drm" {
		return true
	}
	for _, c := range compat {
		if c == "apple,display-subsystem" {
			return true
		}
	}
	return false
}

func isAppleAGXDevice(driver string, compat []string) bool {
	if isAppleDisplayDevice(driver, compat) {
		return false
	}
	if isAppleAGXDriver(driver) {
		return true
	}
	for _, c := range compat {
		if c == "apple,agx" || strings.HasPrefix(c, "apple,agx-") || strings.HasPrefix(c, "gpu,t6") || strings.HasPrefix(c, "gpu,t8") {
			return true
		}
	}
	return false
}

func isAppleDRMNodeName(name string) bool {
	if strings.Contains(name, "-") {
		return false
	}
	return strings.HasPrefix(name, "renderD") || strings.HasPrefix(name, "card")
}

func scanAppleGPUEntries(roots appleScanRoots) []gpuEntry {
	drmEntries, err := os.ReadDir(roots.drm)
	if err != nil {
		return nil
	}

	type devGroup struct {
		devDir string
		driver string
		compat []string
		nodes  []drmNodeRef
	}

	groups := map[string]*devGroup{}
	var order []string
	var displayNodes []drmNodeRef

	names := make([]string, 0, len(drmEntries))
	for _, e := range drmEntries {
		if isAppleDRMNodeName(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool {
		ri, rj := strings.HasPrefix(names[i], "renderD"), strings.HasPrefix(names[j], "renderD")
		if ri != rj {
			return ri
		}
		return names[i] < names[j]
	})

	for _, name := range names {
		nodeDir := filepath.Join(roots.drm, name)
		devDir := appleResolvePath(filepath.Join(nodeDir, "device"))
		if devDir == "" || exists(filepath.Join(devDir, "vendor")) {
			continue
		}
		driver := appleDeviceDriver(devDir)
		compat := appleReadOFCompatible(devDir)
		ref := drmNodeRef{Name: name, DevPath: filepath.Join(nodeDir, "dev")}
		if isAppleDisplayDevice(driver, compat) {
			displayNodes = append(displayNodes, ref)
			continue
		}
		if !isAppleAGXDevice(driver, compat) {
			continue
		}
		g := groups[devDir]
		if g == nil {
			if !isAppleAGXDriver(driver) {
				driver = "asahi"
			}
			g = &devGroup{devDir: devDir, driver: driver, compat: compat}
			groups[devDir] = g
			order = append(order, devDir)
		}
		g.nodes = append(g.nodes, ref)
	}

	if len(order) == 0 {
		return nil
	}

	entries := make([]gpuEntry, 0, len(order))
	for _, devDir := range order {
		g := groups[devDir]
		entries = append(entries, gpuEntry{
			Priority:       0,
			Driver:         g.driver,
			Vendor:         "Apple",
			RawLine:        resolveAppleGPUModel(g.compat, roots.deviceTree),
			BusId:          strings.ToLower(filepath.Base(devDir)),
			SysfsPath:      devDir,
			DRMNodes:       g.nodes,
			IgnoreDRMNodes: displayNodes,
		})
	}
	return entries
}

func resolveAppleGPUModel(gpuCompat []string, dtRoot string) string {
	// Prefer exact SoC SKU IDs from GPU or root device-tree compatible strings
	// because an arch code like apple,agx-g17s can be shared across chip tiers.
	for _, c := range gpuCompat {
		if id, ok := strings.CutPrefix(c, "apple,agx-"); ok {
			if model, found := appleSoCModels[strings.ToLower(id)]; found {
				return model
			}
		}
		if id, ok := strings.CutPrefix(c, "gpu,"); ok {
			if model, found := appleSoCModels[strings.ToLower(id)]; found {
				return model
			}
		}
	}

	if dtRoot != "" {
		for _, c := range appleParseNullStrings(appleReadRawFile(filepath.Join(dtRoot, "compatible"))) {
			if id, ok := strings.CutPrefix(c, "apple,"); ok {
				if model, found := appleSoCModels[strings.ToLower(id)]; found {
					return model
				}
			}
		}
		modelStr := string(bytes.TrimRight(appleReadRawFile(filepath.Join(dtRoot, "model")), "\x00\n\r "))
		if m := appleModelChipRe.FindStringSubmatch(modelStr); len(m) > 1 {
			return "Apple " + m[1]
		}
	}

	for _, c := range gpuCompat {
		if arch, ok := strings.CutPrefix(c, "apple,agx-"); ok {
			if model, found := appleAGXArchModels[strings.ToLower(arch)]; found {
				return model
			}
		}
	}

	return "Apple AGX GPU"
}

type agxStats struct {
	utilValid       bool
	utilPercent     *float64
	hasPstateStatus bool
	pstateValid     bool
	freqHz          *uint64
	busyNs          *uint64
	powerMW         *float64
}

func parseAGXStats(text string) agxStats {
	var st agxStats
	var achievedHz, requestedHz *uint64
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		k, v := fields[0], fields[1]
		switch k {
		case "utilisation_status":
			st.utilValid = v == "valid"
		case "util_device_percent":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				st.utilPercent = &f
			}
		case "pstate_status":
			st.hasPstateStatus = true
			st.pstateValid = v == "valid"
		case "achieved_frequency_hz":
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				achievedHz = &n
			}
		case "requested_frequency_hz":
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				requestedHz = &n
			}
		case "busy_ns":
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				st.busyNs = &n
			}
		case "power_mw":
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
				st.powerMW = &f
			}
		}
	}
	if achievedHz != nil {
		st.freqHz = achievedHz
	} else if requestedHz != nil {
		st.freqHz = requestedHz
	}
	return st
}

func parseAGXMemory(text string) (usedKB, totalKB *uint64) {
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		n, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "limit":
			if n > 0 {
				v := n / 1024
				totalKB = &v
			}
		case "user_committed":
			v := n / 1024
			usedKB = &v
		}
	}
	return usedKB, totalKB
}

func (s gpuSampler) readAppleGPU(entry gpuEntry, sample *gpuSample, prev, next gpuCursor) {
	dev := entry.SysfsPath

	var stats agxStats
	if dev != "" {
		if raw := appleReadRawFile(filepath.Join(dev, "agx_stats")); len(raw) > 0 {
			stats = parseAGXStats(string(raw))
			if stats.freqHz != nil && (stats.pstateValid || (!stats.hasPstateStatus && *stats.freqHz > 0)) {
				sample.CoreClock = new(float64(*stats.freqHz) / 1e6)
			}
			if stats.powerMW != nil {
				sample.Power = new(*stats.powerMW / 1000.0)
			}
		}
		if raw := appleReadRawFile(filepath.Join(dev, "gpu_memory")); len(raw) > 0 {
			sample.GTTUsed, sample.GTTTotal = parseAGXMemory(string(raw))
		}
		if maxHz := readOPPMaxFreqHz(dev, s.deviceTree); maxHz > 0 {
			sample.CoreClockMax = new(float64(maxHz) / 1e6)
		}
	}

	var clients map[uint64]appleClientSample
	if s.procRoot != "" && len(entry.DRMNodes) > 0 {
		clients = scanAppleDRMClients(s.procRoot, entry.DRMNodes)
	}

	var maxFreqHz, curFreqHz uint64
	hasCurFreq := false
	for _, c := range clients {
		maxFreqHz = max(maxFreqHz, c.MaxFreqHz)
		if c.HasCurFreq {
			if !hasCurFreq || c.CurFreqHz > curFreqHz {
				curFreqHz = c.CurFreqHz
			}
			hasCurFreq = true
		}
	}
	if sample.CoreClockMax == nil && maxFreqHz > 0 {
		sample.CoreClockMax = new(float64(maxFreqHz) / 1e6)
	}
	if sample.CoreClock == nil && hasCurFreq {
		sample.CoreClock = new(float64(curFreqHz) / 1e6)
	}

	if sample.GTTUsed == nil && len(clients) > 0 {
		// Mirror procgpu_linux.go: count private resident bytes per client and
		// the largest shared footprint once as a conservative lower bound.
		var privateBytes, maxShared uint64
		hasMem := false
		for _, c := range clients {
			if !c.HasMem {
				continue
			}
			hasMem = true
			shared := min(c.SharedBytes, c.ResidentBytes)
			privateBytes += c.ResidentBytes - shared
			maxShared = max(maxShared, shared)
		}
		if hasMem {
			sample.GTTUsed = new((privateBytes + maxShared) / 1024)
		}
	}
	if sample.GTTUsed != nil && sample.GTTTotal == nil && s.procRoot != "" {
		if memTotalKB := appleReadMemTotalKB(filepath.Join(s.procRoot, "meminfo")); memTotalKB > 0 {
			sample.GTTTotal = new(memTotalKB / 2)
		}
	}

	if stats.busyNs != nil {
		next.set(entry.BusId, "agx:busy", *stats.busyNs)
	}
	if usage, ok := computeAppleUsage(entry.BusId, clients, stats, prev, next); ok {
		sample.Usage = &usage
	}

	if temp, source := s.readAppleGPUTemperature(); temp > 0 {
		sample.Temperature = temp
		sample.Hwmon = source
	}
}

type appleClientSample struct {
	Engines       map[string]uint64
	CurFreqHz     uint64
	HasCurFreq    bool
	MaxFreqHz     uint64
	ResidentBytes uint64
	SharedBytes   uint64
	HasMem        bool
}

func computeAppleUsage(busId string, clients map[uint64]appleClientSample, stats agxStats, prev, next gpuCursor) (float64, bool) {
	for id, c := range clients {
		idStr := strconv.FormatUint(id, 10)
		for eng, busyNs := range c.Engines {
			next.set(busId, "apple:"+eng+":"+idStr, busyNs)
		}
	}

	dtNs := next.Timestamp - prev.Timestamp
	hasValidDt := prev.Timestamp > 0 && dtNs >= appleMinDtNs
	prevCounters := prev.Counters[busId]

	if hasValidDt && len(prevCounters) > 0 {
		perEngine := map[string]float64{}
		hasUsableDelta := false
		for id, c := range clients {
			idStr := strconv.FormatUint(id, 10)
			for eng, busyNs := range c.Engines {
				key := "apple:" + eng + ":" + idStr
				if oldNs, had := prevCounters[key]; had && busyNs >= oldNs {
					perEngine[eng] += float64(busyNs-oldNs) / float64(dtNs)
					hasUsableDelta = true
				}
			}
		}
		if hasUsableDelta {
			var best float64
			for _, frac := range perEngine {
				best = max(best, frac)
			}
			return appleClampPercent(best * 100), true
		}
	}

	if stats.busyNs != nil && hasValidDt {
		if oldBusy, had := prevCounters["agx:busy"]; had && *stats.busyNs >= oldBusy {
			return appleClampPercent(float64(*stats.busyNs-oldBusy) / float64(dtNs) * 100), true
		}
	}
	if stats.utilValid && stats.utilPercent != nil {
		return appleClampPercent(*stats.utilPercent), true
	}
	return 0, false
}

func appleClampPercent(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 0
	}
	if v >= 100 {
		return 100
	}
	return v
}

// scanAppleDRMClients aggregates Apple AGX DRM fdinfo across readable processes,
// deduplicated globally by drm-client-id.
func scanAppleDRMClients(procRoot string, drmNodes []drmNodeRef) map[uint64]appleClientSample {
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

	clients := map[uint64]appleClientSample{}
	dentsBuf := make([]byte, 8<<10)
	linkBuf := make([]byte, 64)
	infoBuf := make([]byte, appleFdinfoMaxBytes)

	for _, pid := range pids {
		scanPIDAppleClients(procRoot, pid, allowedNames, allowedDevs, dentsBuf, linkBuf, infoBuf, clients)
	}
	return clients
}

func scanPIDAppleClients(
	procRoot string,
	pid int32,
	allowedNames map[string]bool,
	allowedDevs map[uint64]bool,
	dentsBuf, linkBuf, infoBuf []byte,
	clients map[uint64]appleClientSample,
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
			if !appleIsAllDigits(rawName) {
				continue
			}
			name := string(rawName)
			if !appleIsDRMNodeFD(dirfd, name, allowedNames, allowedDevs, linkBuf) {
				continue
			}
			readN, ok := appleReadCappedInto(filepath.Join(pidDir, "fdinfo", name), infoBuf)
			if !ok {
				continue
			}
			client, ok := parseDRMFdinfo(string(infoBuf[:readN]))
			if !ok || !isAppleAGXDriver(client.Driver) {
				continue
			}

			cur := clients[client.ID]
			if cur.Engines == nil {
				cur.Engines = map[string]uint64{}
			}
			for engName, eng := range client.Engines {
				if eng.HasBusy {
					cur.Engines[engName] = max(cur.Engines[engName], eng.BusyNs)
				}
			}
			if client.HasCurFreq {
				if !cur.HasCurFreq || client.CurFreqHz > cur.CurFreqHz {
					cur.CurFreqHz = client.CurFreqHz
				}
				cur.HasCurFreq = true
			}
			cur.MaxFreqHz = max(cur.MaxFreqHz, client.MaxFreqHz)
			if client.HasGTT {
				cur.ResidentBytes = max(cur.ResidentBytes, client.GTTBytes)
				cur.SharedBytes = max(cur.SharedBytes, client.SharedGTTBytes)
				cur.HasMem = true
			}
			clients[client.ID] = cur
		}
	}
}

func appleIsAllDigits(b []byte) bool {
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

func appleIsDRMNodeFD(dirfd int, name string, allowedNames map[string]bool, allowedDevs map[uint64]bool, linkBuf []byte) bool {
	var stx unix.Statx_t
	if err := unix.Statx(dirfd, name, fdStatxFlags, unix.STATX_TYPE, &stx); err == nil {
		if stx.Mode&unix.S_IFMT != unix.S_IFCHR {
			return false
		}
		if len(allowedDevs) > 0 {
			if allowedDevs[unix.Mkdev(stx.Rdev_major, stx.Rdev_minor)] {
				return true
			}
			if stx.Rdev_major != appleDRMMajor {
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

func readOPPMaxFreqHz(devDir, dtRoot string) uint64 {
	if dtRoot == "" {
		return 0
	}
	phandleBytes := appleReadRawFile(filepath.Join(devDir, "of_node", "operating-points-v2"))
	if len(phandleBytes) != 4 {
		return 0
	}
	want := binary.BigEndian.Uint32(phandleBytes)
	if want == 0 {
		return 0
	}

	var maxHz uint64
	for _, pat := range []string{
		filepath.Join(dtRoot, "*", "phandle"),
		filepath.Join(dtRoot, "soc*", "*", "phandle"),
	} {
		matches, _ := filepath.Glob(pat)
		for _, p := range matches {
			b := appleReadRawFile(p)
			if len(b) != 4 || binary.BigEndian.Uint32(b) != want {
				continue
			}
			oppTable := filepath.Dir(p)
			subs, err := os.ReadDir(oppTable)
			if err != nil {
				continue
			}
			for _, sub := range subs {
				if !sub.IsDir() {
					continue
				}
				subDir := filepath.Join(oppTable, sub.Name())
				if status := strings.TrimRight(string(appleReadRawFile(filepath.Join(subDir, "status"))), "\x00\n\r "); status != "" && status != "okay" && status != "ok" {
					continue
				}
				raw := appleReadRawFile(filepath.Join(subDir, "opp-hz"))
				if len(raw) == 8 {
					maxHz = max(maxHz, binary.BigEndian.Uint64(raw))
				}
			}
			if maxHz > 0 {
				return maxHz
			}
		}
	}
	return maxHz
}

func (s gpuSampler) readAppleGPUTemperature() (float64, string) {
	var best float64
	var bestSource string

	if s.hwmonRoot != "" {
		entries, _ := os.ReadDir(s.hwmonRoot)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

		var macsmcDir string
		var socDieDir string
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), "hwmon") {
				continue
			}
			hwDir := filepath.Join(s.hwmonRoot, e.Name())
			name := readTrimmed(filepath.Join(hwDir, "name"))
			switch {
			case isAppleAGXDriver(name):
				if temp := readHottestHwmonTemp(hwDir); temp > best {
					best, bestSource = temp, name
				}
			case name == "macsmc_hwmon":
				macsmcDir = hwDir
			case name == "macsmc_soc_die":
				socDieDir = hwDir
			}
		}
		if best > 0 {
			return best, bestSource
		}

		if macsmcDir != "" {
			if temp := readMacSMCGPUTemp(macsmcDir); temp > 0 {
				return temp, "macsmc_hwmon"
			}
		}
		if socDieDir != "" {
			if temp := readHottestHwmonTemp(socDieDir); temp > 0 {
				return temp, "macsmc_soc_die"
			}
		}
	}

	if s.thermal != "" {
		zones, _ := os.ReadDir(s.thermal)
		for _, e := range zones {
			if !strings.HasPrefix(e.Name(), "thermal_zone") {
				continue
			}
			zoneDir := filepath.Join(s.thermal, e.Name())
			ztype := readTrimmed(filepath.Join(zoneDir, "type"))
			if ztype != "macsmc_soc_die" && ztype != "soc-die-thermal" {
				continue
			}
			if temp, ok := readValidMilliTemp(filepath.Join(zoneDir, "temp")); ok && temp > best {
				best, bestSource = temp, ztype
			}
		}
	}

	return best, bestSource
}

func readHottestHwmonTemp(hwDir string) float64 {
	entries, err := os.ReadDir(hwDir)
	if err != nil {
		return 0
	}
	var best float64
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "temp") || !strings.HasSuffix(name, "_input") {
			continue
		}
		if temp, ok := readValidMilliTemp(filepath.Join(hwDir, name)); ok && temp > best {
			best = temp
		}
	}
	return best
}

// readMacSMCGPUTemp returns the hottest valid GPU die temperature from macsmc_hwmon,
// matching raw SMC GPU keys (Tg*) and descriptive DT labels containing "gpu".
func readMacSMCGPUTemp(hwDir string) float64 {
	entries, err := os.ReadDir(hwDir)
	if err != nil {
		return 0
	}
	var best float64
	for _, e := range entries {
		name := e.Name()
		prefix, ok := strings.CutSuffix(name, "_label")
		if !ok || !strings.HasPrefix(prefix, "temp") {
			continue
		}
		label := readTrimmed(filepath.Join(hwDir, name))
		if !isAppleGPUTempLabel(label) {
			continue
		}
		if temp, ok := readValidMilliTemp(filepath.Join(hwDir, prefix+"_input")); ok && temp > best {
			best = temp
		}
	}
	return best
}

func isAppleGPUTempLabel(label string) bool {
	if len(label) == 4 && strings.HasPrefix(label, "Tg") {
		return true
	}
	return strings.Contains(strings.ToLower(label), "gpu")
}

func readValidMilliTemp(path string) (float64, bool) {
	milli, ok := readInt(path)
	if !ok {
		return 0, false
	}
	temp := float64(milli) / 1000.0
	if temp <= appleMinTempC || temp >= appleMaxTempC {
		return 0, false
	}
	return temp, true
}

func appleReadMemTotalKB(path string) uint64 {
	buf := make([]byte, 8192)
	n, ok := appleReadCappedInto(path, buf)
	if !ok {
		return 0
	}
	for line := range strings.SplitSeq(string(buf[:n]), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemTotal:"); ok {
			fields := strings.Fields(rest)
			if len(fields) > 0 {
				if v, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
					return v
				}
			}
			break
		}
	}
	return 0
}

func appleReadCappedInto(path string, buf []byte) (int, bool) {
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

func appleResolvePath(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	if exists(path) {
		return path
	}
	return ""
}

func appleDeviceDriver(devDir string) string {
	if drv := boundDriver(devDir, ""); drv != "" {
		return drv
	}
	prefix := "DRIVER="
	for line := range strings.SplitSeq(readTrimmed(filepath.Join(devDir, "uevent")), "\n") {
		if v, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func appleReadOFCompatible(devDir string) []string {
	if b := appleReadRawFile(filepath.Join(devDir, "of_node", "compatible")); len(b) > 0 {
		return appleParseNullStrings(b)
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

func appleReadRawFile(path string) []byte {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return b
}

func appleParseNullStrings(b []byte) []string {
	var out []string
	for part := range bytes.SplitSeq(b, []byte{0}) {
		if s := strings.TrimSpace(string(part)); s != "" {
			out = append(out, s)
		}
	}
	return out
}
