//go:build darwin

package gops

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/unix"
)

func getPssDirty(_ string, _ int32) (uint64, error) { return 0, nil }

func listProcesses() ([]*process.Process, error) { return process.Processes() }

func refreshUsernames() {}

type psRow struct {
	RSSKB   uint64
	CPUTime float64
	State   string
	Args    string
}

// psSnapshot covers other users' processes: ps is setuid root, while proc_pidinfo refuses them.
type psSnapshot struct {
	mu   sync.Mutex
	at   time.Time
	rows map[int32]psRow
}

// Shared by one listing's workers, but not by its two passes, which are cpuBaselineInterval apart.
const psMaxAge = cpuBaselineInterval / 2

var psRows psSnapshot

func (self *psSnapshot) get() map[int32]psRow {
	self.mu.Lock()
	defer self.mu.Unlock()
	if time.Since(self.at) < psMaxAge {
		return self.rows
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-axww", "-o", "pid=,rss=,time=,state=,args=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, _ := cmd.Output()
	self.at = time.Now()
	if rows := parsePS(string(out)); len(rows) > 0 {
		self.rows = rows
	}
	return self.rows
}

func parsePS(text string) map[int32]psRow {
	rows := map[int32]psRow{}
	for line := range strings.Lines(text) {
		var fields [4]string
		rest := strings.TrimRight(line, "\n")
		for i := range fields {
			fields[i], rest, _ = strings.Cut(strings.TrimLeft(rest, " "), " ")
		}
		pid, err := strconv.ParseInt(fields[0], 10, 32)
		if err != nil || fields[3] == "" {
			continue
		}
		rss, _ := strconv.ParseUint(fields[1], 10, 64)
		rows[int32(pid)] = psRow{RSSKB: rss, CPUTime: parsePSTime(fields[2]), State: psState(fields[3]), Args: strings.TrimSpace(rest)}
	}
	return rows
}

func parsePSTime(s string) float64 {
	var total float64
	for part := range strings.SplitSeq(s, ":") {
		n, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0
		}
		total = total*60 + n
	}
	return total
}

// psState maps macOS's uninterruptible U to the D the API documents.
func psState(s string) string {
	if s[0] == 'U' {
		return "D"
	}
	return s[:1]
}

type procReader struct {
	lib *systemLib
	ps  map[int32]psRow
}

func newProcReader(_ string) *procReader {
	lib, _ := loadLibSystem()
	return &procReader{lib: lib, ps: psRows.get()}
}

func (self *procReader) stat(p *process.Process) (procStat, bool) {
	row := self.ps[p.Pid]
	if self.lib != nil {
		if t, ok := self.lib.taskInfo(p.Pid); ok {
			created := int64(t.StartSec*1000 + t.StartUsec/1000)
			return procStat{
				PPID:          int32(t.PPID),
				State:         row.State,
				Nice:          int(t.Nice),
				Threads:       int(t.Threads),
				CPUTime:       self.lib.seconds(t.TotalUser + t.TotalSystem),
				Start:         uint64(created),
				CreatedMillis: created,
			}, true
		}
	}
	k, err := unix.SysctlKinfoProc("kern.proc.pid", int(p.Pid))
	if err != nil {
		return procStat{}, false
	}
	created := k.Proc.P_starttime.Sec*1000 + int64(k.Proc.P_starttime.Usec)/1000
	return procStat{
		PPID:          k.Eproc.Ppid,
		State:         row.State,
		Nice:          int(k.Proc.P_nice),
		CPUTime:       row.CPUTime,
		Start:         uint64(created),
		CreatedMillis: created,
	}, true
}

func (*procReader) diskBytes(p *process.Process) (read, write uint64, ok bool) {
	io, err := p.IOCounters()
	if err != nil || io == nil {
		return 0, 0, false
	}
	return io.DiskReadBytes, io.DiskWriteBytes, true
}

func (self *procReader) basics(p *process.Process) (b procBasics) {
	row := self.ps[p.Pid]
	b.Exe, _ = p.Exe()
	b.Username, _ = p.Username()
	if b.Cmdline, _ = p.Cmdline(); b.Cmdline == "" {
		b.Cmdline = row.Args
	}
	if k, err := unix.SysctlKinfoProc("kern.proc.pid", int(p.Pid)); err == nil {
		b.Name = fullName(cString(k.Proc.P_comm[:]), b.Exe)
	}
	b.RSS = row.RSSKB * 1024
	if self.lib != nil {
		if t, ok := self.lib.taskInfo(p.Pid); ok {
			b.RSS = t.ResidentSize
		}
	}
	return b
}

func fullName(comm, exe string) string {
	const truncated = 15
	if base := filepath.Base(exe); len(comm) >= truncated && strings.HasPrefix(base, comm) {
		return base
	}
	return comm
}
