//go:build darwin

package gops

import (
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/duxlabs-dev/dux-gop/models"
	"golang.org/x/sys/unix"
)

func readCPUDynamicLive() cpuDynamic { return cpuDynamic{} }

func readCPUStaticLive() cpuStatic {
	s := cpuStatic{
		physicalCores: int(sysctlUint("hw.physicalcpu")),
		sockets:       int(sysctlUint("hw.packages")),
		cache:         cpuCacheTotals(sysctlUint, deviceTreeL2()),
	}
	var clocks []float64
	eachService("AppleARMIODevice", func(e registryEntry) {
		// The clock tables moved from pmgr to pmgr-child on M6.
		if !strings.HasPrefix(e.name(), "pmgr") {
			return
		}
		for _, key := range []string{"voltage-states1-sram", "voltage-states5-sram"} {
			table, _ := e.property(key).([]byte)
			clocks = append(clocks, parseClockTable(table)...)
		}
	})
	for _, mhz := range clocks {
		s.maxMHz = max(s.maxMHz, mhz)
		if s.minMHz == 0 || mhz < s.minMHz {
			s.minMHz = mhz
		}
	}
	return s
}

// Clocks are in Hz up to M3 and in kHz from M4 on, per gopsutil's cpu_darwin_arm64.go.
func parseClockTable(table []byte) []float64 {
	const kHzBelow = 10_000_000
	var out []float64
	for ; len(table) >= 8; table = table[8:] {
		clock := binary.LittleEndian.Uint32(table)
		switch {
		case clock == 0:
		case clock < kHzBelow:
			out = append(out, float64(clock)/1e3)
		default:
			out = append(out, float64(clock)/1e6)
		}
	}
	return out
}

type l2Cache struct{ cluster, id, size uint32 }

// deviceTreeL2 counts each cache once: core types can share one, and ids repeat across clusters.
func deviceTreeL2() uint64 {
	caches := map[l2Cache]struct{}{}
	withRegistryPath(ioDeviceTreePlane+":/cpus", func(cpus registryEntry) {
		cpus.eachChild(ioDeviceTreePlane, func(cpu registryEntry) {
			field := func(key string) (uint32, bool) {
				b, _ := cpu.property(key).([]byte)
				if len(b) < 4 {
					return 0, false
				}
				return binary.LittleEndian.Uint32(b), true
			}
			cluster, ok1 := field("cluster-id")
			id, ok2 := field("l2-cache-id")
			size, ok3 := field("l2-cache-size")
			if ok1 && ok2 && ok3 {
				caches[l2Cache{cluster, id, size}] = struct{}{}
			}
		})
	})
	var total uint64
	for c := range caches {
		total += uint64(c.size)
	}
	return total
}

func cpuCacheTotals(sysctl func(string) uint64, l2 uint64) *models.CPUCache {
	c := models.CPUCache{L3: sysctl("hw.l3cachesize") * sysctl("hw.packages")}
	addLevel := func(prefix string, cores, perL2 uint64) {
		c.L1d += sysctl(prefix+"l1dcachesize") * cores
		c.L1i += sysctl(prefix+"l1icachesize") * cores
		if perL2 > 0 {
			c.L2 += sysctl(prefix+"l2cachesize") * ((cores + perL2 - 1) / perL2)
		}
	}
	levels := sysctl("hw.nperflevels")
	for i := range levels {
		prefix := fmt.Sprintf("hw.perflevel%d.", i)
		addLevel(prefix, sysctl(prefix+"physicalcpu"), sysctl(prefix+"cpusperl2"))
	}
	if levels == 0 {
		addLevel("hw.", sysctl("hw.physicalcpu"), 1)
	}
	if l2 > 0 {
		c.L2 = l2
	}
	if c == (models.CPUCache{}) {
		return nil
	}
	return &c
}

func sysctlUint(name string) uint64 {
	raw, err := unix.SysctlRaw(name)
	if err != nil {
		return 0
	}
	switch len(raw) {
	case 4:
		return uint64(binary.LittleEndian.Uint32(raw))
	case 8:
		return binary.LittleEndian.Uint64(raw)
	}
	return 0
}
