//go:build !linux && !darwin

package gops

func readCPUStaticLive() cpuStatic   { return cpuStatic{} }
func readCPUDynamicLive() cpuDynamic { return cpuDynamic{} }
