//go:build darwin

package gops

import (
	"bytes"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	hostVMInfo64         = 4
	processorSetLoadInfo = 4
	procPIDTaskAllInfo   = 2
	sIFCHR               = 0x2000
	noTTY                = 0xffffffff
)

// vmStatistics64 is the start of struct vm_statistics64 in mach/vm_statistics.h.
type vmStatistics64 struct {
	Free, Active, Inactive, Wire                    uint32
	ZeroFill, Reactivations, Pageins, Pageouts      uint64
	Faults, COWFaults, Lookups, Hits, Purges        uint64
	Purgeable, Speculative                          uint32
	Decompressions, Compressions, Swapins, Swapouts uint64
	Compressor, Throttled, External, Internal       uint32
	UncompressedInCompressor                        uint64
	_                                               [64]uint32
}

// procTaskAllInfo is struct proc_taskallinfo in sys/proc_info.h.
type procTaskAllInfo struct {
	Flags, Status, XStatus, PID, PPID     uint32
	UID, GID, RUID, RGID, SVUID, SVGID, _ uint32
	Comm                                  [16]byte
	Name                                  [32]byte
	NFiles, PGID, PJobC, TDev, TPGID      uint32
	Nice                                  int32
	StartSec, StartUsec                   uint64
	VirtualSize, ResidentSize             uint64
	TotalUser, TotalSystem                uint64
	ThreadsUser, ThreadsSystem            uint64
	Policy                                int32
	Faults, Pageins, COWFaults            int32
	MessagesSent, MessagesReceived        int32
	SyscallsMach, SyscallsUnix            int32
	ContextSwitches                       int32
	Threads, Running, Priority            int32
}

type systemLib struct {
	host, task   uint32
	pageSize     uint64
	nanosPerTick float64

	machHostSelf      func() uint32
	machTaskSelf      func() uint32
	timebaseInfo      func(info *[2]uint32) int32
	hostPageSize      func(host uint32, size *uintptr) int32
	hostStatistics64  func(host uint32, flavor int32, out unsafe.Pointer, count *uint32) int32
	processorSet      func(host uint32, set *uint32) int32
	processorSetStats func(set uint32, flavor int32, out unsafe.Pointer, count *uint32) int32
	procPidInfo       func(pid, flavor int32, arg uint64, buf unsafe.Pointer, size int32) int32
	devname           func(dev int32, mode uint16) string
}

var loadLibSystem = sync.OnceValues(func() (*systemLib, error) {
	handle, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, err
	}
	l := &systemLib{}
	for name, fn := range map[string]any{
		"mach_host_self":           &l.machHostSelf,
		"mach_task_self":           &l.machTaskSelf,
		"mach_timebase_info":       &l.timebaseInfo,
		"host_page_size":           &l.hostPageSize,
		"host_statistics64":        &l.hostStatistics64,
		"processor_set_default":    &l.processorSet,
		"processor_set_statistics": &l.processorSetStats,
		"proc_pidinfo":             &l.procPidInfo,
		"devname":                  &l.devname,
	} {
		purego.RegisterLibFunc(fn, handle, name)
	}
	l.host, l.task = l.machHostSelf(), l.machTaskSelf()
	var size uintptr
	l.hostPageSize(l.host, &size)
	l.pageSize = uint64(size)
	var tb [2]uint32
	l.timebaseInfo(&tb)
	if tb[1] != 0 {
		l.nanosPerTick = float64(tb[0]) / float64(tb[1])
	}
	return l, nil
})

func (l *systemLib) taskInfo(pid int32) (info procTaskAllInfo, ok bool) {
	size := int32(unsafe.Sizeof(info))
	return info, l.procPidInfo(pid, procPIDTaskAllInfo, 0, unsafe.Pointer(&info), size) == size
}

func (l *systemLib) seconds(machTicks uint64) float64 {
	return float64(machTicks) * l.nanosPerTick / 1e9
}

func (l *systemLib) threadCount() int {
	var set uint32
	if l.processorSet(l.host, &set) != 0 {
		return 0
	}
	var load struct{ Tasks, Threads, LoadAverage, MachFactor int32 }
	count := uint32(unsafe.Sizeof(load) / 4)
	if l.processorSetStats(set, processorSetLoadInfo, unsafe.Pointer(&load), &count) != 0 {
		return 0
	}
	return int(load.Threads)
}

func cString(b []byte) string {
	s, _, _ := bytes.Cut(b, []byte{0})
	return string(s)
}
