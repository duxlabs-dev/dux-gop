//go:build darwin

package gops

import (
	"encoding/binary"
	"math"
	"net"
	"testing"
	"unsafe"

	"github.com/duxlabs-dev/dux-gop/gops/mocks"
	"github.com/duxlabs-dev/dux-gop/models"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/shirou/gopsutil/v4/sensors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKernelStructLayouts(t *testing.T) {
	assert.EqualValues(t, 232, unsafe.Sizeof(procTaskAllInfo{}))
	assert.EqualValues(t, 120, unsafe.Offsetof(procTaskAllInfo{}.StartSec))
	assert.EqualValues(t, 152, unsafe.Offsetof(procTaskAllInfo{}.TotalUser))
	assert.EqualValues(t, 220, unsafe.Offsetof(procTaskAllInfo{}.Threads))
	assert.EqualValues(t, 88, unsafe.Offsetof(vmStatistics64{}.Purgeable))
	assert.EqualValues(t, 128, unsafe.Offsetof(vmStatistics64{}.Compressor))
	assert.EqualValues(t, 136, unsafe.Offsetof(vmStatistics64{}.External))
	assert.EqualValues(t, 80, unsafe.Sizeof(smcParam{}))
	assert.EqualValues(t, 42, unsafe.Offsetof(smcParam{}.Command))
	assert.EqualValues(t, 48, unsafe.Offsetof(smcParam{}.Bytes))
}

func clockTable(clocks ...uint32) []byte {
	var b []byte
	for _, c := range clocks {
		b = binary.LittleEndian.AppendUint32(b, c)
		b = binary.LittleEndian.AppendUint32(b, 800)
	}
	return b
}

func TestParseClockTable(t *testing.T) {
	assert.Equal(t, []float64{600, 3204}, parseClockTable(clockTable(600_000_000, 3_204_000_000)), "M1 stores Hz")
	assert.Equal(t, []float64{972, 4788}, parseClockTable(clockTable(0, 972_000, 4_788_000)), "M6 stores kHz")
	assert.Empty(t, parseClockTable(nil))
	assert.Empty(t, parseClockTable([]byte{1, 2, 3}))
}

func TestCPUCacheTotals(t *testing.T) {
	lookup := func(m map[string]uint64) func(string) uint64 { return func(k string) uint64 { return m[k] } }
	apple := lookup(map[string]uint64{
		"hw.nperflevels":            2,
		"hw.perflevel0.physicalcpu": 4, "hw.perflevel0.l1dcachesize": 128, "hw.perflevel0.l1icachesize": 192,
		"hw.perflevel0.l2cachesize": 1000, "hw.perflevel0.cpusperl2": 4,
		"hw.perflevel1.physicalcpu": 6, "hw.perflevel1.l1dcachesize": 64, "hw.perflevel1.l1icachesize": 128,
		"hw.perflevel1.l2cachesize": 500, "hw.perflevel1.cpusperl2": 4,
	})
	assert.Equal(t, &models.CPUCache{L1d: 896, L1i: 1536, L2: 2000}, cpuCacheTotals(apple, 0))
	assert.EqualValues(t, 1500, cpuCacheTotals(apple, 1500).L2, "the device tree knows which cores share")

	intel := lookup(map[string]uint64{
		"hw.physicalcpu": 4, "hw.packages": 1, "hw.l1dcachesize": 32, "hw.l1icachesize": 32, "hw.l2cachesize": 256, "hw.l3cachesize": 6000,
	})
	assert.Equal(t, &models.CPUCache{L1d: 128, L1i: 128, L2: 1024, L3: 6000}, cpuCacheTotals(intel, 0))
	assert.Nil(t, cpuCacheTotals(lookup(nil), 0))
}

func TestCPUTemperature(t *testing.T) {
	die := []sensors.TemperatureStat{
		{SensorKey: "PMU tcal", Temperature: 51.8}, {SensorKey: "NAND CH0 temp", Temperature: 60},
		{SensorKey: "PMU tdie1", Temperature: 40}, {SensorKey: "PMU2 tdie3", Temperature: 43}, {SensorKey: "PMU tdie9", Temperature: 9999},
	}
	assert.Equal(t, 43.0, cpuTemperature(die))
	assert.Equal(t, 38.0, cpuTemperature(append(die, sensors.TemperatureStat{SensorKey: "pACC MTR Temp Sensor2", Temperature: 38})))
	assert.Equal(t, 55.0, cpuTemperature([]sensors.TemperatureStat{{SensorKey: "TC0P", Temperature: 55}, {SensorKey: "TA0P", Temperature: 70}}))
	assert.Zero(t, cpuTemperature(nil))
}

func TestGetMemoryInfoDarwin(t *testing.T) {
	m := mocks.NewMockMemoryInfoProvider(t)
	m.EXPECT().VirtualMemory().Return(&mem.VirtualMemoryStat{Total: 16 << 30, Used: 12 << 30, Free: 1 << 30, Available: 4 << 30}, nil)
	m.EXPECT().SwapMemory().Return(&mem.SwapMemoryStat{Total: 1 << 30, Free: 512 << 20}, nil)
	g := &GopsUtil{memProvider: m}
	g.vmStats = func() (vmStatistics64, uint64, error) {
		return vmStatistics64{Internal: 200_000, Purgeable: 10_000, Wire: 100_000, Compressor: 50_000, External: 300_000}, 16384, nil
	}

	info, err := g.GetMemoryInfo()
	require.NoError(t, err)
	assert.EqualValues(t, 340_000*16, info.Used)
	assert.EqualValues(t, 310_000*16, info.Cached)
	assert.Equal(t, info.Total, info.Used+info.Available)
	assert.InDelta(t, 32.4, info.UsedPercent, 0.1)
	assert.EqualValues(t, 1<<20, info.SwapTotal)
	assert.EqualValues(t, 512<<10, info.SwapFree)
}

func TestApplyVMStatsRejectsImpossible(t *testing.T) {
	info := &models.MemoryInfo{Total: 1000, Used: 400}
	applyVMStats(info, vmStatistics64{Internal: 1_000_000}, 16)
	assert.EqualValues(t, 400, info.Used)
}

func TestParseMemoryProfile(t *testing.T) {
	apple, err := parseMemoryProfile([]byte(`{"SPMemoryDataType":[{"dimm_manufacturer":"Micron","dimm_type":"LPDDR5","SPMemoryDataType":"16 GB"}]}`))
	require.NoError(t, err)
	assert.Equal(t, &models.MemoryModulesInfo{Slots: 1, Modules: []models.MemoryModule{{Size: 16 << 20, Type: "LPDDR5", Manufacturer: "Micron"}}}, apple)

	intel, err := parseMemoryProfile([]byte(`{"SPMemoryDataType":[{"_name":"global_name","_items":[
		{"_name":"BANK 0/DIMM0","dimm_size":"8 GB","dimm_type":"DDR4","dimm_speed":"2667 MHz","dimm_part_number":"X"},
		{"_name":"BANK 1/DIMM0","dimm_size":"empty","dimm_type":"empty"}]}]}`))
	require.NoError(t, err)
	assert.Equal(t, 2, intel.Slots)
	assert.Equal(t, []models.MemoryModule{{Locator: "BANK 0/DIMM0", Size: 8 << 20, Type: "DDR4", ConfiguredSpeed: 2667, PartNumber: "X"}}, intel.Modules)

	_, err = parseMemoryProfile([]byte("nope"))
	assert.Error(t, err)
}

func TestIsVirtualMountDarwin(t *testing.T) {
	for path, want := range map[string]bool{
		"/": false, "/System/Volumes/Data": false, "/System/Volumes/Data/media": false, "/Volumes/USB": false, "/nix": false,
		"/dev/fd": true, "/System/Volumes/VM": true, "/System/Volumes/Preboot": true, "/System/Library/AssetsV2/x/.AssetData": true,
		"/Library/Developer/CoreSimulator/Volumes/iOS": true,
	} {
		assert.Equal(t, want, isVirtualMount(path), path)
	}
}

func TestParseDisplayChipsets(t *testing.T) {
	got := parseDisplayChipsets("Graphics/Displays:\n\n    Apple M6:\n      Chipset Model: Apple M6\n      Bus: Built-In\n    X:\n      Chipset Model: AMD Radeon Pro 5500M\n")
	assert.Equal(t, []gpuEntry{{Priority: 1, Vendor: "Apple", RawLine: "Apple M6"}, {Priority: 1, Vendor: "AMD", RawLine: "AMD Radeon Pro 5500M"}}, got)
}

func TestGPUSampleFromStats(t *testing.T) {
	s := gpuSampleFromStats(map[string]any{"Device Utilization %": int64(59), "In use system memory": int64(2 << 20)})
	assert.Equal(t, 59.0, *s.Usage)
	assert.EqualValues(t, 2048, *s.GTTUsed)
	assert.Equal(t, models.GPUStateActive, s.State)

	unknown := gpuSampleFromStats(nil)
	assert.Nil(t, unknown.Usage)
	assert.Empty(t, unknown.State)
}

func ifMsg(index uint16, mtu uint32, baud uint64) []byte {
	b := make([]byte, ifMsgHdr2Len)
	binary.LittleEndian.PutUint16(b, ifMsgHdr2Len)
	b[3] = rtmIfInfo2
	binary.LittleEndian.PutUint16(b[ifMsgHdr2Index:], index)
	binary.LittleEndian.PutUint32(b[ifMsgHdr2MTU:], mtu)
	binary.LittleEndian.PutUint64(b[ifMsgHdr2Speed:], baud)
	return b
}

func TestParseLinkInfo(t *testing.T) {
	addr := []byte{8, 0, 5, 0x0c, 0, 0, 0, 0}
	raw := append(append(ifMsg(7, 1500, 10_000_000_000), addr...), ifMsg(9, 1380, 0)...)
	assert.Equal(t, map[int]linkCounters{7: {1500, 10_000}, 9: {1380, 0}}, parseLinkInfo(raw))
	assert.Empty(t, parseLinkInfo([]byte{0, 0, 0, 0}))
	assert.Empty(t, parseLinkInfo(raw[:50]))
}

func TestLinkType(t *testing.T) {
	assert.Equal(t, "loopback", linkType(ifTypeLoopback, 0))
	assert.Equal(t, "ethernet", linkType(ifTypeWired, 0))
	assert.Equal(t, "wireless", linkType(ifTypeWifi, 0))
	assert.Equal(t, "tunnel", linkType(0, net.FlagPointToPoint))
	assert.Equal(t, "other", linkType(0, 0))
}

func TestDecodeSMC(t *testing.T) {
	v, ok := decodeSMC("flt ", binary.LittleEndian.AppendUint32(nil, math.Float32bits(1001.5)))
	assert.True(t, ok)
	assert.Equal(t, 1001.5, v)
	v, _ = decodeSMC("fpe2", []byte{0x12, 0xC0})
	assert.Equal(t, 1200.0, v)
	_, ok = decodeSMC("ch8*", []byte("hi"))
	assert.False(t, ok)
	_, ok = decodeSMC("flt ", []byte{1})
	assert.False(t, ok)
}

func TestSMCSensors(t *testing.T) {
	values := map[string]float64{"FNum": 2, "F0Ac": 1001, "F0Mx": 4900, "PSTR": 5}
	got := smcSensors(func(key string) (float64, bool) { v, ok := values[key]; return v, ok })
	assert.Equal(t, []models.Sensor{
		{Chip: "AppleSMC", Label: "Fan 1", Kind: "fan", Value: 1001, Max: new(4900.0)},
		{Chip: "AppleSMC", Label: "System Total", Kind: "power", Value: 5},
	}, got)
	assert.Empty(t, smcSensors(func(string) (float64, bool) { return 0, false }))
}
