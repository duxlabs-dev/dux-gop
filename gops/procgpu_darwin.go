//go:build darwin

package gops

import (
	"fmt"
	"time"
)

type gpuClient struct {
	PID  int32
	ID   uint64
	Busy uint64
}

// drmClientSet maps a GPU client id to its accumulated GPU nanoseconds.
type drmClientSet map[uint64]uint64

type procGPUReader struct {
	clients map[int32]drmClientSet
}

func (self *GopsUtil) newProcGPUReader(ids []string) *procGPUReader {
	entries, _ := self.detectGPUEntries()
	named := map[string]bool{}
	for _, gpu := range gpusFromEntries(entries) {
		if gpu.BusId != "" && gpuRequested(gpu, ids) {
			named[gpu.BusId] = true
		}
	}
	if len(named) == 0 {
		return nil
	}
	r := &procGPUReader{clients: map[int32]drmClientSet{}}
	for _, c := range self.gpuClients(named) {
		if r.clients[c.PID] == nil {
			r.clients[c.PID] = drmClientSet{}
		}
		r.clients[c.PID][c.ID] = c.Busy
	}
	return r
}

func (self *procGPUReader) forPID(pid int32) procGPU {
	return procGPU{Readable: true, UsageKnown: true, TimeOnly: true, Clients: self.clients[pid]}
}

func readGPUClients(busIds map[string]bool) []gpuClient {
	var clients []gpuClient
	eachAccelerator(func(busId string, gpu registryEntry) {
		if !busIds[busId] {
			return
		}
		gpu.eachChild(ioServicePlane, func(e registryEntry) {
			creator, _ := e.property("IOUserClientCreator").(string)
			pid, ok := creatorPID(creator)
			if !ok {
				return
			}
			usage, _ := e.property("AppUsage").([]any)
			if busy := accumulatedGPUTime(usage); busy > 0 {
				clients = append(clients, gpuClient{PID: pid, ID: e.id(), Busy: busy})
			}
		})
	})
	return clients
}

// creatorPID parses "pid 171, WindowServer".
func creatorPID(creator string) (pid int32, ok bool) {
	_, err := fmt.Sscanf(creator, "pid %d,", &pid)
	return pid, err == nil
}

func accumulatedGPUTime(usage []any) uint64 {
	var total uint64
	for _, u := range usage {
		api, _ := u.(map[string]any)
		if ns, ok := api["accumulatedGPUTime"].(int64); ok && ns > 0 {
			total += uint64(ns)
		}
	}
	return total
}

const gpuEngine = "gpu"

func cursorClients(clients drmClientSet) []gpuCursorClient {
	out := make([]gpuCursorClient, 0, len(clients))
	for id, busy := range clients {
		out = append(out, gpuCursorClient{ID: id, Engines: map[string][3]uint64{gpuEngine: {busy}}})
	}
	return out
}

func procGPUUsage(prev []gpuCursorClient, cur drmClientSet, elapsed time.Duration) (all, video float64) {
	if elapsed <= 0 {
		return 0, 0
	}
	before := make(map[uint64]uint64, len(prev))
	for _, c := range prev {
		before[c.ID] = c.Engines[gpuEngine][0]
	}
	var busy uint64
	for id, ns := range cur {
		busy += ns - min(ns, before[id])
	}
	return min(float64(busy)/float64(elapsed.Nanoseconds())*100, 100), 0
}
