//go:build darwin

package gops

import (
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/sensors"
)

func getCPUTemperatureCached() float64 {
	temps, err := sensors.SensorsTemperatures()
	if err != nil {
		return 0
	}
	return cpuTemperature(temps)
}

func cpuTemperature(temps []sensors.TemperatureStat) float64 {
	for _, match := range []func(name string) bool{
		func(name string) bool { return strings.Contains(name, "ACC MTR Temp") },
		func(name string) bool { return strings.HasPrefix(name, "PMU") && strings.Contains(name, " tdie") },
		func(name string) bool { return name == "TC0D" || name == "TC0P" },
	} {
		if t := hottest(temps, match); t > 0 {
			return t
		}
	}
	return 0
}

func hottest(temps []sensors.TemperatureStat, match func(name string) bool) float64 {
	const implausible = 130
	highest := 0.0
	for _, t := range temps {
		if match(t.SensorKey) && t.Temperature < implausible {
			highest = max(highest, t.Temperature)
		}
	}
	return highest
}

func getCurrentCPUFreq() float64 { return cpuTracker.static.maxMHz }

// The kernel counts 10ms ticks, so a shorter window often reads 0% on a lightly loaded machine.
const oneShotCPUWindow = 300 * time.Millisecond
