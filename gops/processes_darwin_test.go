//go:build darwin

package gops

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
	"github.com/stretchr/testify/assert"
)

func TestParsePS(t *testing.T) {
	rows := parsePS("    1  15008   8:42.10 Ss   /sbin/launchd\n 1728 855136 148:39.35 U    /x/VirtualMachine -a  b\n  999      0   0:00.00 Z    \ngarbage\n")
	assert.Equal(t, map[int32]psRow{
		1:    {15008, 522.10, "S", "/sbin/launchd"},
		1728: {855136, 8919.35, "D", "/x/VirtualMachine -a  b"},
		999:  {0, 0, "Z", ""},
	}, rows)
	assert.Empty(t, parsePS(""))
	assert.Equal(t, 90061.0, parsePSTime("25:01:01"))
}

func TestFullName(t *testing.T) {
	assert.Equal(t, "com.apple.Virtualization", fullName("com.apple.Virtu", "/x/com.apple.Virtualization"))
	assert.Equal(t, "zsh", fullName("zsh", "/bin/zsh"))
	assert.Equal(t, "renamed-process", fullName("renamed-process", "/bin/other"))
}

type fakeSocket struct {
	id                    uint64
	pid                   int32
	family                byte
	local, remote         string
	state                 int32
	sendStart, acked      uint32
	receiveStart, receive uint32
}

func pcbDump(tcp bool, socks ...fakeSocket) []byte {
	record := func(kind uint32, size int, fill func(b []byte)) []byte {
		b := make([]byte, (size+7)&^7)
		binary.LittleEndian.PutUint32(b, uint32(size))
		binary.LittleEndian.PutUint32(b[4:], kind)
		fill(b)
		return b
	}
	addr := func(b []byte, family byte, a netip.Addr) {
		if family == inetIPv4 {
			ip := a.As4()
			copy(b[12:], ip[:])
			return
		}
		ip := a.As16()
		copy(b, ip[:])
	}
	header := func(b []byte) {}
	out := record(0, 24, header)
	for _, s := range socks {
		local, remote := netip.MustParseAddrPort(s.local), netip.MustParseAddrPort(s.remote)
		out = append(out, record(pcbInet, 104, func(b []byte) {
			binary.BigEndian.PutUint16(b[16:], remote.Port())
			binary.BigEndian.PutUint16(b[18:], local.Port())
			b[44] = s.family
			addr(b[48:], s.family, remote.Addr())
			addr(b[64:], s.family, local.Addr())
		})...)
		out = append(out, record(pcbSocket, 104, func(b []byte) {
			binary.LittleEndian.PutUint64(b[8:], s.id)
			binary.LittleEndian.PutUint32(b[68:], uint32(s.pid))
		})...)
		if tcp {
			out = append(out, record(pcbTCP, 204, func(b []byte) {
				for offset, v := range map[int]uint32{36: uint32(s.state), 48: s.acked, 72: s.sendStart, 76: s.receiveStart, 80: s.receive} {
					binary.LittleEndian.PutUint32(b[offset:], v)
				}
			})...)
		}
	}
	return append(out, record(0, 24, header)...)
}

func TestParsePCBList(t *testing.T) {
	raw := pcbDump(true,
		fakeSocket{id: 1, pid: 42, family: inetIPv4, local: "192.168.1.2:50000", remote: "8.8.8.8:443", state: 4, sendStart: 4294967000, acked: 704, receiveStart: 100, receive: 5100},
		fakeSocket{id: 2, pid: 43, family: inetIPv6, local: "[::]:22", remote: "[::]:0", state: tcpStateListen},
		fakeSocket{id: 3, pid: 44, family: inetIPv6, local: "[fe80:7::1]:1", remote: "[fe80:7::2]:2", state: 4},
	)
	got := parsePCBList(raw)
	if !assert.Len(t, got, 3) {
		return
	}
	assert.Equal(t, int32(42), got[0].PID)
	assert.Equal(t, "8.8.8.8:443", got[0].Remote.String())
	assert.Equal(t, "192.168.1.2:50000", got[0].Local.String())
	assert.EqualValues(t, 5000, got[0].RxBytes)
	assert.EqualValues(t, 1000, got[0].TxBytes, "sequence numbers wrap")
	assert.EqualValues(t, tcpStateListen, got[1].State)
	assert.Equal(t, "[fe80::2]:2", got[2].Remote.String(), "embedded scope id removed")
	assert.NotEqual(t, got[0].Cookie, got[1].Cookie)

	for cut := range len(raw) {
		assert.NotPanics(t, func() { parsePCBList(raw[:cut]) })
	}
}

func TestProcNetReaderDarwin(t *testing.T) {
	g := &GopsUtil{}
	g.pcbList = func(name string) ([]byte, error) {
		if name == "net.inet.udp.pcblist_n" {
			return pcbDump(false,
				fakeSocket{id: 9, pid: 7, family: inetIPv4, local: "0.0.0.0:5353", remote: "0.0.0.0:0"},
				fakeSocket{id: 8, pid: 6, family: inetIPv4, local: "10.0.0.2:4000", remote: "1.1.1.1:443"}), nil
		}
		return pcbDump(true,
			fakeSocket{id: 1, pid: 7, family: inetIPv4, local: "10.0.0.2:5000", remote: "1.1.1.1:443", state: 4, receive: 10},
			fakeSocket{id: 2, pid: 7, family: inetIPv4, local: "10.0.0.2:5001", remote: "10.0.0.9:22", state: 4},
			fakeSocket{id: 3, pid: 7, family: inetIPv4, local: "127.0.0.1:5002", remote: "127.0.0.1:80", state: 4},
			fakeSocket{id: 4, pid: 7, family: inetIPv4, local: "0.0.0.0:8080", remote: "0.0.0.0:0", state: tcpStateListen}), nil
	}
	r := g.newProcNetReader()
	n := r.forPID(7)
	assert.True(t, n.Known)
	assert.Equal(t, 1, n.Count)
	assert.Equal(t, 1, n.LocalCount)
	assert.Len(t, n.TCP, 2)
	assert.False(t, n.UDP)
	assert.True(t, r.forPID(6).UDP)
	assert.True(t, r.forPID(1).Known, "a process without sockets is known to have none")
	assert.Equal(t, []models.ListenSocket{{Protocol: "udp", Address: "0.0.0.0", Port: 5353}, {Protocol: "tcp", Address: "0.0.0.0", Port: 8080}}, g.listeningSockets(7))

	g.pcbList = func(string) ([]byte, error) { return nil, errors.New("denied") }
	assert.False(t, g.newProcNetReader().forPID(7).Known)
}

func TestCounterStepWraps(t *testing.T) {
	assert.EqualValues(t, 50, counterStep(100, 150))
	assert.EqualValues(t, 20, counterStep(1<<32-10, 10))
	assert.Zero(t, counterStep(5000, 4000))
}

func TestProcGPUReaderDarwin(t *testing.T) {
	g := &GopsUtil{detectGPUEntries: func() ([]gpuEntry, error) {
		return []gpuEntry{{Vendor: "Apple", RawLine: "Apple M6", BusId: "gpu0"}}, nil
	}}
	g.gpuClients = func(ids map[string]bool) []gpuClient {
		assert.Equal(t, map[string]bool{"gpu0": true}, ids)
		return []gpuClient{{PID: 5, ID: 1, Busy: 600}, {PID: 5, ID: 2, Busy: 900}}
	}
	assert.Nil(t, g.newProcGPUReader(nil), "no GPU named, none read")
	assert.Nil(t, g.newProcGPUReader([]string{"gpu1"}))

	r := g.newProcGPUReader([]string{"gpu0"})
	usage, _ := procGPUUsage([]gpuCursorClient{{ID: 1, Engines: map[string][3]uint64{gpuEngine: {500}}}}, r.forPID(5).Clients, 2000*time.Nanosecond)
	assert.Equal(t, 50.0, usage, "the new client counts from zero")
	assert.True(t, r.forPID(6).UsageKnown)

	round := drmClientSet{}
	for _, c := range cursorClients(r.forPID(5).Clients) {
		round[c.ID] = c.Engines[gpuEngine][0]
	}
	assert.Equal(t, r.forPID(5).Clients, round)
}

func TestSetProcessExtrasTimeOnly(t *testing.T) {
	info := &models.ProcessInfo{}
	prev, cur := &processSample{gpuOK: true}, &processSample{gpuOK: true}
	cur.Timestamp = 1000
	setProcessExtras(info, prev, cur, procGPU{Readable: true, UsageKnown: true, TimeOnly: true, Clients: drmClientSet{1: 250_000_000}})
	assert.Equal(t, 25.0, *info.GPU)
	assert.Nil(t, info.VRAMKB)
	assert.Nil(t, info.GPUVideo)
}

func TestGPUClientParsing(t *testing.T) {
	pid, ok := creatorPID("pid 171, WindowServer")
	assert.True(t, ok)
	assert.EqualValues(t, 171, pid)
	_, ok = creatorPID("")
	assert.False(t, ok)
	assert.EqualValues(t, 30, accumulatedGPUTime([]any{map[string]any{"accumulatedGPUTime": int64(10)}, map[string]any{"accumulatedGPUTime": int64(20)}, "x"}))
}
