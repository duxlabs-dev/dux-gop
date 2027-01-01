//go:build darwin

package gops

import "github.com/shirou/gopsutil/v4/process"

func taskCounts() (processes, threads int) {
	pids, _ := process.Pids()
	l, err := loadLibSystem()
	if err != nil {
		return len(pids), 0
	}
	return len(pids), l.threadCount()
}

func openFileCount() int { return int(sysctlUint("kern.num_files")) }
