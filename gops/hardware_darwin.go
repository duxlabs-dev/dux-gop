//go:build darwin

package gops

import (
	"cmp"

	"github.com/duxlabs-dev/dux-gop/models"
	"golang.org/x/sys/unix"
)

func getBIOSInfo() models.BIOSInfo {
	model, _ := unix.Sysctl("hw.model")
	return models.BIOSInfo{
		Vendor:      "Apple",
		Motherboard: cmp.Or(model, "Unknown"),
		Version:     cmp.Or(firmwareVersion(), "N/A"),
	}
}

func firmwareVersion() string {
	var version string
	for _, path := range []string{ioDeviceTreePlane + ":/chosen", ioDeviceTreePlane + ":/"} {
		withRegistryPath(path, func(e registryEntry) {
			for _, key := range []string{"system-firmware-version", "firmware-version"} {
				switch v := e.property(key).(type) {
				case []byte:
					version = cmp.Or(version, cString(v))
				case string:
					version = cmp.Or(version, v)
				}
			}
		})
	}
	return version
}

func getDistroName() string {
	version, err := unix.Sysctl("kern.osproductversion")
	if err != nil {
		return "macOS"
	}
	return "macOS " + version
}

func initSystem() string { return "launchd" }
