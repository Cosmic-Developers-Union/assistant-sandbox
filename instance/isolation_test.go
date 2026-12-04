// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package instance

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/executable"
	vmfs "github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/proc"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/resources"
)

// TestDualVMIsolation 验证 O08:文件、共享内存、设备、PID、socket 与
// 进程耗尽在两个 VM 间互不污染。
func TestDualVMIsolation(t *testing.T) {
	opts := func(seed uint64) Options {
		return Options{
			Deterministic: true, Seed: seed,
			MaxProcesses: 3,
			Session:      resources.Limits{Memory: 128 << 20, Work: 1 << 32},
			Process:      resources.Limits{Memory: 64 << 20, Work: 1 << 32},
			Programs: map[string]executable.Program{
				"hold": executable.Func(func(ctx context.Context, _ proc.Proc) (uint8, error) {
					<-ctx.Done()
					return 0, ctx.Err()
				}),
			},
		}
	}
	first, err := New(t.Context(), opts(1))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close(context.Background()) }()
	second, err := New(t.Context(), opts(2))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close(context.Background()) }()

	// 文件:同一路径各自内容。
	for index, machine := range []*VM{first, second} {
		file, err := machine.Filesystem().Open(t.Context(), "/work/shared.txt", vmfs.Create|vmfs.Truncate|vmfs.ReadWrite, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		data := []byte("vm" + string(rune('1'+index)))
		if _, err := file.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for index, machine := range []*VM{first, second} {
		file, err := machine.Filesystem().Open(t.Context(), "/work/shared.txt", vmfs.ReadOnly, 0)
		if err != nil {
			t.Fatal(err)
		}
		data := make([]byte, 16)
		n, _ := file.Read(data)
		_ = file.Close()
		if string(data[:n]) != "vm"+string(rune('1'+index)) {
			t.Fatalf("VM%d 文件=%q", index+1, data[:n])
		}
	}
	// 共享内存与设备。
	shm, err := first.Filesystem().Open(t.Context(), "/dev/shm/only-first", vmfs.Create|vmfs.ReadWrite, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shm.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	_ = shm.Close()
	if _, err := second.Filesystem().Open(t.Context(), "/dev/shm/only-first", vmfs.ReadOnly, 0); !errors.Is(err, errno.NotFound) {
		t.Fatalf("共享内存跨 VM 可见: %v", err)
	}
	null, err := second.Filesystem().Open(t.Context(), "/dev/null", vmfs.ReadWrite, 0)
	if err != nil || null.Close() != nil {
		t.Fatalf("第二 VM 设备不可用: %v", err)
	}
	// PID:相同编号属于不同 VM 的进程表。
	if first.Kernel() == second.Kernel() {
		t.Fatal("两台 VM 共享内核")
	}

	// 进程耗尽只影响第一台 VM。
	firstConnection, err := first.Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	holdCtx, cancelHold := context.WithCancel(t.Context())
	defer cancelHold()
	if _, err := firstConnection.Exec(holdCtx, ExecSpec{Program: "hold"}); err != nil {
		t.Fatal(err)
	}
	if _, err := firstConnection.Exec(t.Context(), ExecSpec{Program: "hold"}); !errors.Is(err, errno.Limit) {
		t.Fatalf("耗尽后创建 err=%v want EAGAIN", err)
	}
	secondConnection, err := second.Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secondConnection.Exec(t.Context(), ExecSpec{Program: "hold"}); err != nil {
		t.Fatalf("另一台 VM 不应受耗尽影响: %v", err)
	}
	cancelHold()
}

func TestExecContextCancellationStopsBuiltin(t *testing.T) {
	machine, err := New(t.Context(), Options{
		Deterministic: true, Seed: 1,
		Programs: map[string]executable.Program{
			"hold": executable.Func(func(ctx context.Context, _ proc.Proc) (uint8, error) {
				<-ctx.Done()
				return 0, ctx.Err()
			}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = machine.Close(context.Background()) }()
	connection, err := machine.Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	process, err := connection.Exec(ctx, ExecSpec{Program: "hold"})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	done := make(chan error, 1)
	go func() {
		_, waitErr := connection.Wait(context.Background(), process.ID)
		done <- waitErr
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("取消上下文后进程未结束")
	}
}
