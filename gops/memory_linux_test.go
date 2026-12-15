//go:build linux

package gops

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestMemoryCountersUsedAndAvailable(t *testing.T) {
	tests := []struct {
		name          string
		counters      memoryCounters
		wantUsed      uint64
		wantAvailable uint64
	}{
		{
			name: "no gpu pool",
			counters: memoryCounters{
				total: 16000000, free: 4000000, buffers: 1000, rawCached: 3000000,
				sreclaimable: 200000, shared: 300000, available: 7000000,
			},
			wantUsed:      8799000 + 300000,
			wantAvailable: 7000000,
		},
		{
			name: "gpu pool counted as available",
			counters: memoryCounters{
				total: 63411580, free: 10000000, buffers: 1000, rawCached: 8000000,
				sreclaimable: 1000000, shared: 500000, available: 21930336, gpuReclaim: 24407784,
			},
			wantUsed:      63411580 - 19001000 - 24407784 + 500000,
			wantAvailable: 21930336 + 24407784,
		},
		{
			name: "available plus gpu pool never exceeds total",
			counters: memoryCounters{
				total: 100, free: 10, rawCached: 10, available: 40, gpuReclaim: 70,
			},
			wantUsed:      10,
			wantAvailable: 100,
		},
		{
			name: "gpu pool larger than memory outside free and cache is ignored",
			counters: memoryCounters{
				total: 31997424, free: 4639528, buffers: 336, rawCached: 7051732,
				sreclaimable: 292536, shared: 407640, available: 10744916, gpuReclaim: 47276080,
			},
			wantUsed:      31997424 - 11984132 + 407640,
			wantAvailable: 10744916,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			used, available := tt.counters.usedAndAvailable()
			assert.Equal(t, tt.wantUsed, used)
			assert.Equal(t, tt.wantAvailable, available)
			assert.LessOrEqual(t, available, tt.counters.total)
		})
	}
}
