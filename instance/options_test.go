// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package instance

import (
	"context"
	"testing"
)

func TestTopologyAndMemoryOptionsAcceptArbitraryValues(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		cpus    int
		memory  uint64
		session uint64
	}{
		{"最小", MinCPUs, MinMemoryBytes, MinMemoryBytes},
		{"任意中小值", 3, 300 << 20, 300 << 20},
		{"非 2 次幂", 7, 5_500_000_000, 5_500_000_000},
		{"最大", MaxCPUs, MaxMemoryBytes, MaxMemoryBytes},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			machine, err := New(t.Context(), Options{
				Deterministic: true,
				Seed:          1,
				CPUs:          testCase.cpus,
				MemoryBytes:   testCase.memory,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = machine.Close(context.Background()) }()
			status, err := machine.Status(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if status.Session.MemoryLimit != testCase.session {
				t.Fatalf("会话内存=%d want %d", status.Session.MemoryLimit, testCase.session)
			}
		})
	}
}

func TestTopologyAndMemoryOptionsRejectOutOfRange(t *testing.T) {
	for _, options := range []Options{
		{CPUs: -1},
		{CPUs: MaxCPUs + 1},
		{MemoryBytes: MinMemoryBytes - 1},
		{MemoryBytes: MaxMemoryBytes + 1},
	} {
		if machine, err := New(t.Context(), options); err == nil {
			_ = machine.Close(context.Background())
			t.Fatalf("Options=%+v 应失败", options)
		}
	}
}
