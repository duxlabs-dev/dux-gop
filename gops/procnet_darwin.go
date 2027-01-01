//go:build darwin

package gops

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/duxlabs-dev/dux-gop/models"
)

// Record kinds of the net.inet.*.pcblist_n sysctls that netstat reads, from
// xnu bsd/sys/socketvar.h, bsd/netinet/in_pcb.h and tcp_var.h.
const (
	pcbSocket = 0x001
	pcbInet   = 0x010
	pcbTCP    = 0x020

	pcbSocketMin = 72
	pcbInetMin   = 80
	pcbTCPMin    = 84

	inetIPv4       = 0x1
	inetIPv6       = 0x2
	tcpStateListen = 1
)

type pcbEntry struct {
	PID           int32
	Local, Remote netip.AddrPort
	// Modulo 2^32, from sequence numbers: the pcblist_n receive stat measured double on macOS 27.2.
	RxBytes, TxBytes uint32
	HasTCP           bool
	State            int32
	Cookie           uint64
}

// parsePCBList reads a header and then, per socket, a run of records that starts with pcbInet.
func parsePCBList(raw []byte) []pcbEntry {
	next := func() []byte {
		if len(raw) < 8 {
			return nil
		}
		n := int(binary.LittleEndian.Uint32(raw))
		if n < 8 || n > len(raw) {
			return nil
		}
		rec := raw[:n]
		raw = raw[min((n+7)&^7, len(raw)):]
		return rec
	}

	const trailerLen = 24
	next()
	var out []pcbEntry
	var cur pcbEntry
	var id uint64
	var sendStart uint32
	var haveInet, haveSocket bool
	flush := func() {
		if haveInet && haveSocket {
			cur.Cookie = pcbCookie(id, sendStart, cur.Local, cur.Remote)
			out = append(out, cur)
		}
		cur, id, sendStart, haveInet, haveSocket = pcbEntry{}, 0, 0, false, false
	}
	for rec := next(); len(rec) > trailerLen; rec = next() {
		kind := binary.LittleEndian.Uint32(rec[4:])
		switch {
		case kind == pcbInet:
			flush()
			if len(rec) >= pcbInetMin {
				cur.Local, cur.Remote = pcbAddrs(rec)
				haveInet = true
			}
		case kind == pcbSocket && len(rec) >= pcbSocketMin:
			cur.PID = int32(binary.LittleEndian.Uint32(rec[68:]))
			id = binary.LittleEndian.Uint64(rec[8:])
			haveSocket = true
		case kind == pcbTCP && len(rec) >= pcbTCPMin:
			word := func(offset int) uint32 { return binary.LittleEndian.Uint32(rec[offset:]) }
			acked, receiveStart, receiveNext := word(48), word(76), word(80)
			sendStart = word(72)
			cur.State, cur.HasTCP = int32(word(36)), true
			cur.RxBytes, cur.TxBytes = receiveNext-receiveStart, acked-sendStart
		}
	}
	flush()
	return out
}

func pcbAddrs(rec []byte) (local, remote netip.AddrPort) {
	family := rec[44]
	addr := func(b []byte) netip.Addr {
		if family&inetIPv4 != 0 && family&inetIPv6 == 0 {
			return netip.AddrFrom4([4]byte(b[12:16]))
		}
		ip := [16]byte(b[:16])
		// The kernel embeds the scope id in link-local addresses.
		if netip.AddrFrom16(ip).IsLinkLocalUnicast() {
			ip[2], ip[3] = 0, 0
		}
		return netip.AddrFrom16(ip).Unmap()
	}
	remotePort, localPort := binary.BigEndian.Uint16(rec[16:]), binary.BigEndian.Uint16(rec[18:])
	return netip.AddrPortFrom(addr(rec[64:80]), localPort), netip.AddrPortFrom(addr(rec[48:64]), remotePort)
}

// pcbCookie mixes in the connection because the kernel reuses socket ids.
func pcbCookie(id uint64, sendStart uint32, local, remote netip.AddrPort) uint64 {
	h := fnv.New64a()
	_, _ = fmt.Fprint(h, id, sendStart, local, remote)
	return h.Sum64()
}

// counterStep undoes a 32-bit wrap; a step back too large to be one counts as nothing.
func counterStep(prev, cur uint64) uint64 {
	if cur >= prev {
		return cur - prev
	}
	if wrapped := uint32(cur) - uint32(prev); wrapped < 1<<31 {
		return uint64(wrapped)
	}
	return 0
}

type procNetReader struct {
	netDump
	byPID map[int32]procNet
	ok    bool
}

func (self *GopsUtil) newProcNetReader() *procNetReader {
	r := &procNetReader{byPID: map[int32]procNet{}}
	at := time.Now().UnixMilli()
	tcp, tcpErr := self.pcbList("net.inet.tcp.pcblist_n")
	udp, udpErr := self.pcbList("net.inet.udp.pcblist_n")
	if tcpErr != nil || udpErr != nil {
		return r
	}
	r.at, r.ok = at, true
	for _, e := range parsePCBList(tcp) {
		r.add("tcp", e)
	}
	for _, e := range parsePCBList(udp) {
		r.add("udp", e)
	}
	return r
}

func (self *procNetReader) add(proto string, e pcbEntry) {
	if e.Remote.Port() == 0 || !countedRemote(e.Remote.Addr()) {
		return
	}
	n := self.byPID[e.PID]
	local := !isInternetAddr(e.Remote.Addr())
	if local {
		n.LocalCount++
	} else {
		n.Count++
	}
	switch {
	case proto == "udp":
		n.UDP = true
	case e.HasTCP:
		counters := tcpCounters{e.Cookie, uint64(e.RxBytes), uint64(e.TxBytes)}
		n.TCP = append(n.TCP, counters)
		self.socks = append(self.socks, dumpSocket{tcpCounters: counters})
	default:
		n.RatesUnknown = true
	}
	if len(n.Remotes) < maxProcRemotes {
		n.Remotes = append(n.Remotes, procRemote{proto, e.Remote.String(), local})
	}
	self.byPID[e.PID] = n
}

func (self *procNetReader) forPID(pid int32) procNet {
	n := self.byPID[pid]
	n.Known = self.ok
	return n
}

func (self *GopsUtil) listeningSockets(pid int32) []models.ListenSocket {
	var out []models.ListenSocket
	for _, proto := range []string{"tcp", "udp"} {
		raw, err := self.pcbList("net.inet." + proto + ".pcblist_n")
		if err != nil {
			continue
		}
		for _, e := range parsePCBList(raw) {
			switch {
			case e.PID != pid, e.Local.Port() == 0:
				continue
			case proto == "tcp" && e.State != tcpStateListen:
				continue
			case proto == "udp" && e.Remote.Port() != 0:
				continue
			}
			out = append(out, models.ListenSocket{Protocol: proto, Address: e.Local.Addr().String(), Port: int(e.Local.Port())})
		}
	}
	slices.SortFunc(out, func(a, b models.ListenSocket) int {
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.Protocol+a.Address, b.Protocol+b.Address)
	})
	return slices.Compact(out)
}
