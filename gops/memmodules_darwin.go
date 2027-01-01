//go:build darwin

package gops

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
)

func (self *GopsUtil) GetMemoryModules() (*models.MemoryModulesInfo, error) {
	cached, err := self.memModules()
	if err != nil {
		return nil, err
	}
	info := *cached
	info.Modules = slices.Clone(info.Modules)
	return &info, nil
}

func readMemoryModules() (*models.MemoryModulesInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "system_profiler", "SPMemoryDataType", "-json").Output()
	if err != nil {
		return nil, fmt.Errorf("memory modules: %w", err)
	}
	return parseMemoryProfile(out)
}

type memoryProfileItem struct {
	Name         string              `json:"_name"`
	UnifiedSize  string              `json:"SPMemoryDataType"`
	Size         string              `json:"dimm_size"`
	Type         string              `json:"dimm_type"`
	Speed        string              `json:"dimm_speed"`
	Manufacturer string              `json:"dimm_manufacturer"`
	PartNumber   string              `json:"dimm_part_number"`
	Slots        []memoryProfileItem `json:"_items"`
}

// parseMemoryProfile accepts one unified entry (Apple silicon) or a list of slots (Intel).
func parseMemoryProfile(data []byte) (*models.MemoryModulesInfo, error) {
	var profile struct {
		Items []memoryProfileItem `json:"SPMemoryDataType"`
	}
	if err := json.Unmarshal(data, &profile); err != nil {
		return nil, fmt.Errorf("memory modules: %w", err)
	}
	info := &models.MemoryModulesInfo{Modules: []models.MemoryModule{}}
	for _, item := range profile.Items {
		slots := item.Slots
		if item.UnifiedSize != "" {
			item.Size = item.UnifiedSize
			slots = []memoryProfileItem{item}
		}
		for _, slot := range slots {
			info.Slots++
			size := parseProfileSize(slot.Size)
			if size == 0 {
				continue
			}
			var mts uint32
			_, _ = fmt.Sscanf(slot.Speed, "%d", &mts)
			info.Modules = append(info.Modules, models.MemoryModule{
				Locator:         slot.Name,
				Size:            size,
				Type:            slot.Type,
				ConfiguredSpeed: mts,
				Manufacturer:    slot.Manufacturer,
				PartNumber:      slot.PartNumber,
			})
		}
	}
	return info, nil
}

func parseProfileSize(s string) uint64 {
	var n uint64
	var unit string
	if _, err := fmt.Sscanf(s, "%d %s", &n, &unit); err != nil {
		return 0
	}
	switch unit {
	case "MB":
		return n << 10
	case "GB":
		return n << 20
	case "TB":
		return n << 30
	}
	return 0
}
