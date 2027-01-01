//go:build darwin

package gops

import (
	"sync"
	"syscall"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
	"golang.org/x/sys/unix"
)

type platformSources struct {
	vmStats    func() (stats vmStatistics64, pageSize uint64, err error)
	memModules func() (*models.MemoryModulesInfo, error)
	pcbList    func(name string) ([]byte, error)
	linkInfo   func() ([]byte, error)
	gpuClients func(busIds map[string]bool) []gpuClient
	smcSensors func() []models.Sensor
}

func defaultPlatformSources() platformSources {
	return platformSources{
		vmStats:    readVMStats,
		memModules: sync.OnceValues(readMemoryModules),
		pcbList:    func(name string) ([]byte, error) { return unix.SysctlRaw(name) },
		linkInfo:   func() ([]byte, error) { return syscall.RouteRIB(syscall.NET_RT_IFLIST2, 0) },
		gpuClients: readGPUClients,
		smcSensors: readSMCSensors,
	}
}

func (self *GopsUtil) defaultGPUSampler() func([]gpuEntry, gpuCursor, time.Time) ([]gpuSample, gpuCursor) {
	return sampleGPUs
}

func (self *GopsUtil) closePlatform() {}

func (self processExtras) readFDs(_ string, pid int32) (g procGPU, n procNet) {
	if self.gpu != nil {
		g = self.gpu.forPID(pid)
	}
	if self.net != nil {
		n = self.net.forPID(pid)
	}
	return g, n
}
