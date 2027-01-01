//go:build darwin

package gops

import (
	"encoding/binary"
	"fmt"
	"math"
	"sync"
	"unsafe"

	"github.com/duxlabs-dev/dux-gop/models"
)

const (
	smcHandleEvent = 2
	smcReadKey     = 5
	smcGetKeyInfo  = 9
)

// smcParam is the AppleSMC user client's request and reply struct.
type smcParam struct {
	Key        uint32
	_          [24]byte
	DataSize   uint32
	DataType   uint32
	Attributes uint8
	_          [3]byte
	Result     uint8
	Status     uint8
	Command    uint8
	_          uint8
	Data32     uint32
	Bytes      [32]byte
}

type smcConn struct {
	mu   sync.Mutex
	lib  *iokitLib
	conn uint32
}

var openSMC = sync.OnceValues(func() (*smcConn, error) {
	sys, err := loadLibSystem()
	if err != nil {
		return nil, err
	}
	smc := &smcConn{}
	eachService("AppleSMC", func(e registryEntry) {
		if smc.conn != 0 {
			return
		}
		smc.lib = e.lib
		if e.lib.serviceOpen(e.obj, sys.task, 0, &smc.conn) != 0 {
			smc.conn = 0
		}
	})
	if smc.conn == 0 {
		return nil, fmt.Errorf("AppleSMC unavailable")
	}
	return smc, nil
})

func (self *smcConn) call(in smcParam) (out smcParam, ok bool) {
	size := unsafe.Sizeof(out)
	status := self.lib.callStructMethod(self.conn, smcHandleEvent, unsafe.Pointer(&in), unsafe.Sizeof(in), unsafe.Pointer(&out), &size)
	return out, status == 0 && out.Result == 0
}

func (self *smcConn) read(key string) (float64, bool) {
	self.mu.Lock()
	defer self.mu.Unlock()
	code := binary.BigEndian.Uint32([]byte(key))
	info, ok := self.call(smcParam{Key: code, Command: smcGetKeyInfo})
	if !ok {
		return 0, false
	}
	value, ok := self.call(smcParam{Key: code, Command: smcReadKey, DataSize: info.DataSize})
	if !ok {
		return 0, false
	}
	return decodeSMC(fourCC(info.DataType), value.Bytes[:min(info.DataSize, 32)])
}

func fourCC(code uint32) string {
	return string(binary.BigEndian.AppendUint32(nil, code))
}

func decodeSMC(kind string, b []byte) (float64, bool) {
	switch {
	case kind == "flt " && len(b) == 4:
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(b))), true
	case kind == "ui8 " && len(b) == 1:
		return float64(b[0]), true
	case kind == "fpe2" && len(b) == 2:
		return float64(binary.BigEndian.Uint16(b)) / 4, true
	case kind == "sp78" && len(b) == 2:
		return float64(int16(binary.BigEndian.Uint16(b))) / 256, true
	}
	return 0, false
}

func readSMCSensors() []models.Sensor {
	smc, err := openSMC()
	if err != nil {
		return nil
	}
	return smcSensors(smc.read)
}

func smcSensors(read func(key string) (float64, bool)) []models.Sensor {
	const chip = "AppleSMC"
	var out []models.Sensor
	fans, _ := read("FNum")
	for i := range int(fans) {
		rpm, ok := read(fmt.Sprintf("F%dAc", i))
		if !ok {
			continue
		}
		s := models.Sensor{Chip: chip, Label: fmt.Sprintf("Fan %d", i+1), Kind: "fan", Value: rpm}
		if top, ok := read(fmt.Sprintf("F%dMx", i)); ok && top > 0 {
			s.Max = &top
		}
		out = append(out, s)
	}
	if watts, ok := read("PSTR"); ok && watts > 0 {
		out = append(out, models.Sensor{Chip: chip, Label: "System Total", Kind: "power", Value: watts})
	}
	return out
}

func (self *GopsUtil) extraSensors() []models.Sensor { return self.smcSensors() }
