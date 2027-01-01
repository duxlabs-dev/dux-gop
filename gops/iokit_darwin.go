//go:build darwin

package gops

import (
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	cfStringEncodingUTF8 = 0x08000100
	cfNumberSInt64Type   = 4
	cfNumberFloat64Type  = 6

	ioServicePlane    = "IOService"
	ioDeviceTreePlane = "IODeviceTree"
)

type cfTypes struct {
	str, number, data, boolean, array, dict uintptr
}

type iokitLib struct {
	types cfTypes

	cfRelease             func(ref uintptr)
	cfGetTypeID           func(ref uintptr) uintptr
	cfStringCreate        func(alloc uintptr, s string, encoding uint32) uintptr
	cfStringGetLength     func(ref uintptr) int64
	cfStringGetCString    func(ref uintptr, buf *byte, size int64, encoding uint32) bool
	cfNumberIsFloatType   func(ref uintptr) bool
	cfNumberGetValue      func(ref uintptr, kind int64, out unsafe.Pointer) bool
	cfDataGetLength       func(ref uintptr) int64
	cfDataGetBytePtr      func(ref uintptr) unsafe.Pointer
	cfBooleanGetValue     func(ref uintptr) bool
	cfArrayGetCount       func(ref uintptr) int64
	cfArrayGetValue       func(ref uintptr, i int64) uintptr
	cfDictGetCount        func(ref uintptr) int64
	cfDictGetKeysAndValue func(ref uintptr, keys, values *uintptr)

	serviceMatching  func(class string) uintptr
	matchingServices func(port uint32, matching uintptr, iter *uint32) int32
	iteratorNext     func(iter uint32) uint32
	objectRelease    func(obj uint32) int32
	entryFromPath    func(port uint32, path string) uint32
	entryName        func(entry uint32, name *byte) int32
	entryID          func(entry uint32, id *uint64) int32
	entryChildren    func(entry uint32, plane string, iter *uint32) int32
	entryProperty    func(entry uint32, key, alloc uintptr, options uint32) uintptr
	serviceOpen      func(service, task, kind uint32, conn *uint32) int32
	callStructMethod func(conn, selector uint32, in unsafe.Pointer, inSize uintptr, out unsafe.Pointer, outSize *uintptr) int32
}

// Never closed: unloading the frameworks crashes the Go runtime, gopsutil#1832.
var loadIOKit = sync.OnceValues(func() (*iokitLib, error) {
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, err
	}
	io, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, err
	}

	l := &iokitLib{}
	for name, fn := range map[string]any{
		"CFRelease":                    &l.cfRelease,
		"CFGetTypeID":                  &l.cfGetTypeID,
		"CFStringCreateWithCString":    &l.cfStringCreate,
		"CFStringGetLength":            &l.cfStringGetLength,
		"CFStringGetCString":           &l.cfStringGetCString,
		"CFNumberIsFloatType":          &l.cfNumberIsFloatType,
		"CFNumberGetValue":             &l.cfNumberGetValue,
		"CFDataGetLength":              &l.cfDataGetLength,
		"CFDataGetBytePtr":             &l.cfDataGetBytePtr,
		"CFBooleanGetValue":            &l.cfBooleanGetValue,
		"CFArrayGetCount":              &l.cfArrayGetCount,
		"CFArrayGetValueAtIndex":       &l.cfArrayGetValue,
		"CFDictionaryGetCount":         &l.cfDictGetCount,
		"CFDictionaryGetKeysAndValues": &l.cfDictGetKeysAndValue,
	} {
		purego.RegisterLibFunc(fn, cf, name)
	}
	for name, fn := range map[string]any{
		"IOServiceMatching":                 &l.serviceMatching,
		"IOServiceGetMatchingServices":      &l.matchingServices,
		"IOIteratorNext":                    &l.iteratorNext,
		"IOObjectRelease":                   &l.objectRelease,
		"IORegistryEntryFromPath":           &l.entryFromPath,
		"IORegistryEntryGetName":            &l.entryName,
		"IORegistryEntryGetRegistryEntryID": &l.entryID,
		"IORegistryEntryGetChildIterator":   &l.entryChildren,
		"IORegistryEntryCreateCFProperty":   &l.entryProperty,
		"IOServiceOpen":                     &l.serviceOpen,
		"IOConnectCallStructMethod":         &l.callStructMethod,
	} {
		purego.RegisterLibFunc(fn, io, name)
	}
	for name, id := range map[string]*uintptr{
		"CFStringGetTypeID":     &l.types.str,
		"CFNumberGetTypeID":     &l.types.number,
		"CFDataGetTypeID":       &l.types.data,
		"CFBooleanGetTypeID":    &l.types.boolean,
		"CFArrayGetTypeID":      &l.types.array,
		"CFDictionaryGetTypeID": &l.types.dict,
	} {
		var typeID func() uintptr
		purego.RegisterLibFunc(&typeID, cf, name)
		*id = typeID()
	}
	return l, nil
})

func (l *iokitLib) goValue(ref uintptr) any {
	if ref == 0 {
		return nil
	}
	switch l.cfGetTypeID(ref) {
	case l.types.str:
		return l.goString(ref)
	case l.types.number:
		return l.goNumber(ref)
	case l.types.data:
		n := l.cfDataGetLength(ref)
		if n <= 0 {
			return []byte{}
		}
		return append([]byte(nil), unsafe.Slice((*byte)(l.cfDataGetBytePtr(ref)), n)...)
	case l.types.boolean:
		return l.cfBooleanGetValue(ref)
	case l.types.array:
		out := make([]any, l.cfArrayGetCount(ref))
		for i := range out {
			out[i] = l.goValue(l.cfArrayGetValue(ref, int64(i)))
		}
		return out
	case l.types.dict:
		return l.goDict(ref)
	}
	return nil
}

func (l *iokitLib) goString(ref uintptr) string {
	buf := make([]byte, l.cfStringGetLength(ref)*4+1)
	if !l.cfStringGetCString(ref, &buf[0], int64(len(buf)), cfStringEncodingUTF8) {
		return ""
	}
	return cString(buf)
}

func (l *iokitLib) goNumber(ref uintptr) any {
	if l.cfNumberIsFloatType(ref) {
		var f float64
		l.cfNumberGetValue(ref, cfNumberFloat64Type, unsafe.Pointer(&f))
		return f
	}
	var n int64
	l.cfNumberGetValue(ref, cfNumberSInt64Type, unsafe.Pointer(&n))
	return n
}

func (l *iokitLib) goDict(ref uintptr) map[string]any {
	n := l.cfDictGetCount(ref)
	if n == 0 {
		return map[string]any{}
	}
	keys, values := make([]uintptr, n), make([]uintptr, n)
	l.cfDictGetKeysAndValue(ref, &keys[0], &values[0])
	out := make(map[string]any, n)
	for i, k := range keys {
		if name, ok := l.goValue(k).(string); ok {
			out[name] = l.goValue(values[i])
		}
	}
	return out
}

// registryEntry is an IOKit registry entry, valid only during the visit that received it.
type registryEntry struct {
	lib *iokitLib
	obj uint32
}

func eachService(class string, visit func(registryEntry)) {
	l, err := loadIOKit()
	if err != nil {
		return
	}
	var iter uint32
	if l.matchingServices(0, l.serviceMatching(class), &iter) != 0 {
		return
	}
	l.drain(iter, visit)
}

func withRegistryPath(path string, visit func(registryEntry)) {
	l, err := loadIOKit()
	if err != nil {
		return
	}
	obj := l.entryFromPath(0, path)
	if obj == 0 {
		return
	}
	defer l.objectRelease(obj)
	visit(registryEntry{l, obj})
}

func (l *iokitLib) drain(iter uint32, visit func(registryEntry)) {
	defer l.objectRelease(iter)
	for obj := l.iteratorNext(iter); obj != 0; obj = l.iteratorNext(iter) {
		visit(registryEntry{l, obj})
		l.objectRelease(obj)
	}
}

func (e registryEntry) eachChild(plane string, visit func(registryEntry)) {
	var iter uint32
	if e.lib.entryChildren(e.obj, plane, &iter) != 0 {
		return
	}
	e.lib.drain(iter, visit)
}

func (e registryEntry) name() string {
	buf := make([]byte, 128)
	if e.lib.entryName(e.obj, &buf[0]) != 0 {
		return ""
	}
	return cString(buf)
}

func (e registryEntry) id() uint64 {
	var id uint64
	e.lib.entryID(e.obj, &id)
	return id
}

func (e registryEntry) property(key string) any {
	k := e.lib.cfStringCreate(0, key, cfStringEncodingUTF8)
	if k == 0 {
		return nil
	}
	defer e.lib.cfRelease(k)
	ref := e.lib.entryProperty(e.obj, k, 0, 0)
	if ref == 0 {
		return nil
	}
	defer e.lib.cfRelease(ref)
	return e.lib.goValue(ref)
}
