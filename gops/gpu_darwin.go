//go:build darwin

package gops

import (
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
	"github.com/shirou/gopsutil/v4/sensors"
)

// eachAccelerator names GPUs gpu0, gpu1, ... since Apple GPUs have no PCI address.
func eachAccelerator(visit func(busId string, e registryEntry)) {
	n := 0
	eachService("IOAccelerator", func(e registryEntry) {
		visit(fmt.Sprintf("gpu%d", n), e)
		n++
	})
}

func detectGPUEntries() ([]gpuEntry, error) {
	var entries []gpuEntry
	eachAccelerator(func(busId string, e registryEntry) {
		model, _ := e.property("model").(string)
		if model == "" {
			return
		}
		entries = append(entries, gpuEntry{Priority: 1, Vendor: inferVendor("", model), RawLine: model, BusId: busId})
	})
	if len(entries) > 0 {
		return entries, nil
	}

	out, err := exec.Command("system_profiler", "SPDisplaysDataType").Output()
	if err != nil {
		return nil, err
	}
	return parseDisplayChipsets(string(out)), nil
}

func parseDisplayChipsets(text string) []gpuEntry {
	var entries []gpuEntry
	for line := range strings.Lines(text) {
		name, ok := strings.CutPrefix(strings.TrimSpace(line), "Chipset Model:")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		entries = append(entries, gpuEntry{Priority: 1, Vendor: inferVendor("", name), RawLine: name})
	}
	return entries
}

func sampleGPUs(entries []gpuEntry, _ gpuCursor, now time.Time) ([]gpuSample, gpuCursor) {
	stats := map[string]map[string]any{}
	eachAccelerator(func(busId string, e registryEntry) {
		stats[busId], _ = e.property("PerformanceStatistics").(map[string]any)
	})
	temps, _ := sensors.SensorsTemperatures()
	temperature := gpuTemperature(temps)

	samples := make([]gpuSample, len(entries))
	for i, entry := range entries {
		samples[i] = gpuSampleFromStats(stats[entry.BusId])
		if entry.Vendor == "Apple" {
			samples[i].Temperature = temperature
		}
	}
	return samples, newGPUCursor(now)
}

func gpuTemperature(temps []sensors.TemperatureStat) float64 {
	return hottest(temps, func(name string) bool { return strings.HasPrefix(name, "GPU MTR Temp") })
}

func gpuSampleFromStats(stats map[string]any) gpuSample {
	s := gpuSample{Hwmon: "unknown"}
	if stats == nil {
		return s
	}
	s.State = models.GPUStateActive
	if usage, ok := stats["Device Utilization %"].(int64); ok {
		s.Usage = new(float64(usage))
	}
	if used, ok := stats["In use system memory"].(int64); ok && used >= 0 {
		s.GTTUsed = new(uint64(used) / 1024)
	}
	return s
}
