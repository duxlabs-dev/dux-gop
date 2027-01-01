//go:build darwin

package gops

import (
	"encoding/binary"
	"net"
	"unsafe"

	"github.com/duxlabs-dev/dux-gop/models"
	"golang.org/x/sys/unix"
)

// From net/if.h, net/if_media.h, net/route.h and sys/sockio.h.
const (
	siocGIFFunctionalType = 0xc02069ad
	siocGIFXMedia         = 0xc02c6948

	ifTypeLoopback = 1
	ifTypeWired    = 2
	ifTypeWifi     = 3
	ifTypeAWDL     = 4

	mediaFullDuplex = 0x00100000
	mediaHalfDuplex = 0x00200000
	mediaLinkActive = 0x2

	rtmIfInfo2      = 0x12
	ifMsgHdr2Len    = 160
	ifMsgHdr2Index  = 12
	ifMsgHdr2MTU    = 40
	ifMsgHdr2Speed  = 48
	bitsPerMegabit  = 1_000_000
	ifReqNameLen    = 16
	mediaStatusByte = 24
	mediaActiveByte = 28
)

type linkCounters struct {
	mtu   int
	speed int
}

func (self *GopsUtil) fillLinkInfos(infos []*models.NetworkRateInfo) {
	raw, _ := self.linkInfo()
	links := parseLinkInfo(raw)
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return
	}
	defer func() { _ = unix.Close(fd) }()

	for _, info := range infos {
		iface, err := net.InterfaceByName(info.Interface)
		if err != nil {
			continue
		}
		info.MTU = links[iface.Index].mtu
		info.LinkType = linkType(functionalType(fd, info.Interface), iface.Flags)
		if active, duplex := linkMedia(fd, info.Interface); active {
			info.Speed, info.Duplex = links[iface.Index].speed, duplex
		}
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			ipnet, ok := addr.(*net.IPNet)
			switch {
			case !ok:
			case ipnet.IP.To4() != nil:
				info.IPv4 = append(info.IPv4, ipnet.String())
			default:
				info.IPv6 = append(info.IPv6, ipnet.String())
			}
		}
	}
}

func parseLinkInfo(raw []byte) map[int]linkCounters {
	links := map[int]linkCounters{}
	for len(raw) >= 4 {
		n := int(binary.LittleEndian.Uint16(raw))
		if n < 4 || n > len(raw) {
			break
		}
		if msg := raw[:n]; msg[3] == rtmIfInfo2 && n >= ifMsgHdr2Len {
			links[int(binary.LittleEndian.Uint16(msg[ifMsgHdr2Index:]))] = linkCounters{
				mtu:   int(binary.LittleEndian.Uint32(msg[ifMsgHdr2MTU:])),
				speed: int(binary.LittleEndian.Uint64(msg[ifMsgHdr2Speed:]) / bitsPerMegabit),
			}
		}
		raw = raw[n:]
	}
	return links
}

func linkType(functional uint32, flags net.Flags) string {
	switch {
	case functional == ifTypeLoopback:
		return "loopback"
	case functional == ifTypeWifi, functional == ifTypeAWDL:
		return "wireless"
	case flags&net.FlagPointToPoint != 0:
		return "tunnel"
	case functional == ifTypeWired:
		return "ethernet"
	}
	return "other"
}

func functionalType(fd int, name string) uint32 {
	var req [32]byte
	copy(req[:ifReqNameLen-1], name)
	if !ioctl(fd, siocGIFFunctionalType, unsafe.Pointer(&req)) {
		return 0
	}
	return binary.LittleEndian.Uint32(req[ifReqNameLen:])
}

func linkMedia(fd int, name string) (active bool, duplex string) {
	var req [44]byte
	copy(req[:ifReqNameLen-1], name)
	if !ioctl(fd, siocGIFXMedia, unsafe.Pointer(&req)) {
		return false, ""
	}
	media := binary.LittleEndian.Uint32(req[mediaActiveByte:])
	switch {
	case media&mediaFullDuplex != 0:
		duplex = "full"
	case media&mediaHalfDuplex != 0:
		duplex = "half"
	}
	return binary.LittleEndian.Uint32(req[mediaStatusByte:])&mediaLinkActive != 0, duplex
}

func ioctl(fd int, request uintptr, arg unsafe.Pointer) bool {
	_, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), request, uintptr(arg))
	return errno == 0
}
