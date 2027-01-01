//go:build darwin

package gops

import (
	"errors"
	"fmt"
	"os/user"
	"strconv"

	"github.com/duxlabs-dev/dux-gop/models"
	"github.com/shirou/gopsutil/v4/process"
	"golang.org/x/sys/unix"
)

func (self *GopsUtil) GetProcessDetail(pid int32) (*models.ProcessDetail, error) {
	p, err := self.procProvider.NewProcess(pid)
	if errors.Is(err, process.ErrorProcessNotRunning) {
		return nil, fmt.Errorf("process %d: %w", pid, ErrProcessNotFound)
	}
	if err != nil {
		return nil, err
	}

	r := newProcReader("")
	d := &models.ProcessDetail{PID: pid, Listening: self.listeningSockets(pid)}
	if read, write, ok := r.diskBytes(p); ok {
		d.ReadTotal, d.WriteTotal = &read, &write
	}
	if n, err := p.NumFDs(); err == nil {
		d.OpenFiles = new(int(n))
	}
	d.Cwd, _ = p.Cwd()
	if session, err := unix.Getsid(int(pid)); err == nil {
		d.Session = &session
	}
	if row, ok := r.ps[pid]; ok {
		d.RSSKB = new(row.RSSKB)
	}
	if k, err := unix.SysctlKinfoProc("kern.proc.pid", int(pid)); err == nil {
		fillOwner(d, k)
		if tdev := uint32(k.Eproc.Tdev); tdev != noTTY {
			d.Terminal = true
			if r.lib != nil {
				d.TTY = r.lib.devname(k.Eproc.Tdev, sIFCHR)
			}
		}
	}
	if r.lib == nil {
		return d, nil
	}
	if t, ok := r.lib.taskInfo(pid); ok {
		fillTaskDetail(d, t, r.lib.seconds)
	}
	return d, nil
}

func fillOwner(d *models.ProcessDetail, k *unix.KinfoProc) {
	d.UID, d.GID = new(int(k.Eproc.Pcred.P_ruid)), new(int(k.Eproc.Pcred.P_rgid))
	if g, err := user.LookupGroupId(strconv.Itoa(*d.GID)); err == nil {
		d.Group = g.Name
	}
	if k.Eproc.Pcred.P_ruid != k.Eproc.Ucred.Uid {
		d.Privileges = &models.Privileges{Setuid: true}
	}
}

func fillTaskDetail(d *models.ProcessDetail, t procTaskAllInfo, seconds func(uint64) float64) {
	d.UserTime, d.SystemTime = new(seconds(t.TotalUser)), new(seconds(t.TotalSystem))
	d.RSSKB, d.VirtualKB = new(t.ResidentSize/1024), new(t.VirtualSize/1024)
	d.Priority = new(int(t.Priority))
	d.MajorFaults = new(uint64(uint32(t.Pageins)))
	d.MinorFaults = new(uint64(uint32(t.Faults)) - min(uint64(uint32(t.Pageins)), uint64(uint32(t.Faults))))
}
