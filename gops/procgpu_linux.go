//go:build linux

package gops

import (
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
)

type procGPUReader struct {
	gpuNodeSet
	// VRAM bytes per process listed by nvidia-smi; nil when the query failed.
	nvidiaVRAM map[int32]uint64
	// Usage per process from nvidia-smi pmon, which lists only processes
	// with work on the GPUs; nil when pmon failed or is unsupported.
	nvidiaUsage map[int32]nvidiaUsage
}

// nvidiaQueries are the nvidia-smi reads; both take the bus ids of the named, awake NVIDIA GPUs.
type nvidiaQueries struct {
	pids func(busIds []string) map[int32]uint64
	pmon func(busIds []string) map[int32]nvidiaUsage
}

// newProcGPUReader reads only the GPUs named in pciIds, and runs nvidia-smi only for named, awake NVIDIA ones.
func (self *GopsUtil) newProcGPUReader(pciIds []string) *procGPUReader {
	entries, _ := self.detectGPUEntries()
	return buildProcGPUReaderFromEntries(pciDevicesRoot, entries, pciIds, nvidiaQueries{pids: queryNvidiaPIDs, pmon: queryNvidiaPmon})
}

func buildProcGPUReader(pciRoot string, detected []models.GPU, pciIds []string, nvidia nvidiaQueries) *procGPUReader {
	return buildProcGPUReaderFromNodes(gpuNodes(pciRoot, detected, pciIds), nvidia)
}

func buildProcGPUReaderFromEntries(pciRoot string, entries []gpuEntry, pciIds []string, nvidia nvidiaQueries) *procGPUReader {
	return buildProcGPUReaderFromNodes(gpuNodesFromEntries(pciRoot, entries, pciIds), nvidia)
}

func buildProcGPUReaderFromNodes(nodes gpuNodeSet, nvidia nvidiaQueries) *procGPUReader {
	r := &procGPUReader{gpuNodeSet: nodes}
	if len(r.nvidia) > 0 {
		r.nvidiaVRAM = nvidia.pids(r.nvidia)
		if r.nvidiaVRAM != nil {
			r.nvidiaUsage = nvidia.pmon(r.nvidia)
		}
	}
	return r
}

func (self *procGPUReader) fromScan(pid int32, scan procFDScan) procGPU {
	if scan.ExcludedGPU || scan.NvidiaGPU && len(self.nvidia) == 0 {
		return procGPU{Unmonitored: true}
	}
	if scan.NvidiaGPU && self.nvidiaVRAM == nil {
		return procGPU{}
	}
	vram, listed := self.nvidiaVRAM[pid]
	usage, active := self.nvidiaUsage[pid]
	nvidiaProc := scan.NvidiaGPU || listed || active
	// pmon gives the NVIDIA share, so the nvidia-drm clients need no engine data.
	pmonKnown := nvidiaProc && self.nvidiaUsage != nil
	res := procGPU{Readable: true, VRAMBytes: vram}
	uncovered := 0
	// Clients of one process on one device each report the buffers they share,
	// and fdinfo can't tell which: count the largest share once, a lower bound
	// when the clients share different buffers.
	type shared struct{ vram, gtt uint64 }
	sharedByDev := map[string]shared{}
	for key, client := range scan.DRM {
		res.VRAMBytes += client.VRAMBytes - client.SharedVRAMBytes
		res.GTTBytes += client.GTTBytes - client.SharedGTTBytes
		s := sharedByDev[client.PDev]
		sharedByDev[client.PDev] = shared{max(s.vram, client.SharedVRAMBytes), max(s.gtt, client.SharedGTTBytes)}
		if !drmDriverReportsEngines(client.Driver) {
			if !pmonKnown || client.Driver != "nvidia-drm" {
				uncovered++
			}
			continue
		}
		if res.Clients == nil {
			res.Clients = drmClientSet{}
		}
		res.Clients[key] = client
	}
	for _, s := range sharedByDev {
		res.VRAMBytes += s.vram
		res.GTTBytes += s.gtt
	}
	// Without pmon an NVIDIA process is never known: on a hybrid laptop its
	// DRM clients would show only the integrated GPU's share. A process pmon
	// does not list has no work on the NVIDIA GPUs.
	if pmonKnown {
		res.Nvidia = &usage
	}
	res.UsageKnown = (!nvidiaProc || pmonKnown) && !scan.UnknownGPU && (len(res.Clients) > 0 || uncovered == 0)
	return res
}

func procGPUUsage(prev []gpuCursorClient, cur drmClientSet, elapsed time.Duration) (all, video float64) {
	engines := drmEngineUtilization(cursorClientSet(prev), cur, elapsed)
	return maxEngineUtilization(engines), maxVideoEngineUtilization(engines)
}

func cursorClients(clients drmClientSet) []gpuCursorClient {
	result := make([]gpuCursorClient, 0, len(clients))
	for _, client := range clients {
		if c := toCursorClient(client); len(c.Engines) > 0 {
			result = append(result, c)
		}
	}
	return result
}

func toCursorClient(client drmClient) gpuCursorClient {
	c := gpuCursorClient{PDev: client.PDev, ID: client.ID, Engines: map[string][3]uint64{}}
	for name, e := range client.Engines {
		if e.BusyNs|e.Cycles|e.TotalCycles != 0 {
			c.Engines[name] = [3]uint64{e.BusyNs, e.Cycles, e.TotalCycles}
		}
	}
	return c
}

// cursorClientSet restores a previous sample; only HasBusy and Capacity of the current one are used.
func cursorClientSet(clients []gpuCursorClient) drmClientSet {
	set := drmClientSet{}
	for _, c := range clients {
		client := drmClient{PDev: c.PDev, ID: c.ID, Engines: map[string]drmEngine{}}
		for name, v := range c.Engines {
			client.Engines[name] = drmEngine{BusyNs: v[0], HasBusy: true, Cycles: v[1], TotalCycles: v[2], Capacity: 1}
		}
		set[client.key()] = client
	}
	return set
}
