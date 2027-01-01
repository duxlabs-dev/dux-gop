//go:build darwin

package gops

import (
	"fmt"
	"unsafe"

	"github.com/duxlabs-dev/dux-gop/models"
)

func (self *GopsUtil) GetMemoryInfo() (*models.MemoryInfo, error) {
	v, err := self.memProvider.VirtualMemory()
	if err != nil {
		return nil, err
	}
	info := &models.MemoryInfo{
		Total:       v.Total / 1024,
		Used:        v.Used / 1024,
		UsedPercent: v.UsedPercent,
		Free:        v.Free / 1024,
		Available:   v.Available / 1024,
	}
	if swap, err := self.memProvider.SwapMemory(); err == nil {
		info.SwapTotal, info.SwapFree = swap.Total/1024, swap.Free/1024
	}
	if stats, pageSize, err := self.vmStats(); err == nil {
		applyVMStats(info, stats, pageSize/1024)
	}
	return info, nil
}

func applyVMStats(info *models.MemoryInfo, stats vmStatistics64, pageKB uint64) {
	app := uint64(stats.Internal) - min(uint64(stats.Purgeable), uint64(stats.Internal))
	used := (app + uint64(stats.Wire) + uint64(stats.Compressor)) * pageKB
	if info.Total == 0 || used > info.Total {
		return
	}
	info.Used = used
	info.UsedPercent = float64(used) / float64(info.Total) * 100
	info.Available = info.Total - used
	info.Cached = (uint64(stats.External) + uint64(stats.Purgeable)) * pageKB
}

func readVMStats() (stats vmStatistics64, pageSize uint64, err error) {
	l, err := loadLibSystem()
	if err != nil {
		return stats, 0, err
	}
	count := uint32(unsafe.Sizeof(stats) / 4)
	if status := l.hostStatistics64(l.host, hostVMInfo64, unsafe.Pointer(&stats), &count); status != 0 {
		return stats, 0, fmt.Errorf("host_statistics64: %d", status)
	}
	return stats, l.pageSize, nil
}
