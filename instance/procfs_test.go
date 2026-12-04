// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package instance

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/executable"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fd"
	vmfs "github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/proc"
)

func readProcFile(t *testing.T, machine *VM, ctx context.Context, name string) string {
	t.Helper()
	file, err := machine.Filesystem().Open(ctx, name, vmfs.ReadOnly, 0)
	if err != nil {
		t.Fatalf("打开 %s: %v", name, err)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("读取 %s: %v", name, err)
	}
	return string(data)
}

// TestProcfsReflectsLiveProcessesPerVM 验证 N06/N07:/proc 是每 VM 独立
// 的动态视图,/proc/self 指向调用进程,exe/cwd/fd/status/cmdline
// 与实际状态一致;进程回收后条目消失。
func TestProcfsReflectsLiveProcessesPerVM(t *testing.T) {
	machine, err := New(t.Context(), Options{
		Programs: map[string]executable.Program{"probe": executable.Func(func(ctx context.Context, _ proc.Proc) (uint8, error) {
			<-ctx.Done()
			return 0, ctx.Err()
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = machine.Close(context.Background()) })
	other := newTestVM(t)
	connection, err := machine.Connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	process, err := connection.Exec(runCtx, ExecSpec{Program: "probe", Dir: "/work", Streams: fd.Streams{}})
	if err != nil {
		t.Fatal(err)
	}

	caller := proc.WithContext(t.Context(), process)
	status := readProcFile(t, machine, caller, "/proc/self/status")
	if !strings.Contains(status, "Pid:\t"+itoaPID(process.ID)) || !strings.Contains(status, "Name:\tprobe") {
		t.Fatalf("status=%q", status)
	}
	cmdline := readProcFile(t, machine, caller, "/proc/self/cmdline")
	if !strings.HasPrefix(cmdline, "probe") {
		t.Fatalf("cmdline=%q", cmdline)
	}
	if exe, err := machine.Filesystem().Readlink(caller, "/proc/self/exe"); err != nil || exe != "probe" {
		t.Fatalf("exe=%q err=%v", exe, err)
	}
	if cwd, err := machine.Filesystem().Readlink(caller, "/proc/self/cwd"); err != nil || cwd != "/work" {
		t.Fatalf("cwd=%q err=%v", cwd, err)
	}
	descriptors, err := machine.Filesystem().ReadDir(caller, "/proc/self/fd")
	if err != nil || len(descriptors) != 3 {
		t.Fatalf("fd=%v err=%v", descriptors, err)
	}
	stat := readProcFile(t, machine, caller, "/proc/self/stat")
	fields := strings.Fields(stat)
	if len(fields) < 22 || fields[0] != itoaPID(process.ID) || !strings.HasPrefix(fields[1], "(probe)") {
		t.Fatalf("stat=%q", stat)
	}

	// 每台 VM 独立:另一台 VM 看不到该 PID。
	if _, err := other.Filesystem().Stat(t.Context(), "/proc/"+itoaPID(process.ID)); !errors.Is(err, errno.NotFound) {
		t.Fatalf("跨 VM /proc 可见 err=%v", err)
	}
	// 退出并回收后条目及时消失。
	cancel()
	if _, err := connection.Wait(t.Context(), process.ID); err != nil {
		t.Fatalf("等待回收: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := machine.Filesystem().Stat(t.Context(), "/proc/"+itoaPID(process.ID))
		if errors.Is(err, errno.NotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("回收后 /proc 条目仍存在: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestProcfsSnapshotSkipsProcessesReapedAfterList(t *testing.T) {
	machine := newTestVM(t)
	var initProcess proc.Proc
	for _, candidate := range machine.Kernel().Processes() {
		if candidate.ID == machine.Kernel().Init() {
			initProcess = candidate
			break
		}
	}
	if initProcess.ID == 0 {
		t.Fatal("missing init process")
	}
	child, err := machine.Kernel().Begin(initProcess.ID, "/bin/true", nil, "/work", nil, fd.Streams{})
	if err != nil {
		t.Fatal(err)
	}
	if err := machine.Kernel().Finish(initProcess.ID, child.ID, vm.ExitStatus{}); err != nil {
		t.Fatal(err)
	}
	if _, err := machine.Kernel().Reap(child.ID); err != nil {
		t.Fatal(err)
	}
	provider := kernelProcfs{kernel: machine.Kernel(), machine: machine}
	entries, err := provider.entries(t.Context(), []proc.Proc{initProcess, child})
	if err != nil {
		t.Fatalf("stale process snapshot failed: %v", err)
	}
	if len(entries) != 1 || entries[0].ID != initProcess.ID {
		t.Fatalf("entries=%+v, want only PID %d", entries, initProcess.ID)
	}
}

func itoaPID(pid proc.PID) string {
	if pid == 0 {
		return "0"
	}
	var buffer [20]byte
	index := len(buffer)
	for pid > 0 {
		index--
		buffer[index] = byte('0' + pid%10)
		pid /= 10
	}
	return string(buffer[index:])
}

// TestProcSystemViewsReflectVMConfiguration 验证 N08:meminfo/cpuinfo/
// mounts 报告客体配置与挂载表,不读取宿主 /proc。
func TestProcSystemViewsReflectVMConfiguration(t *testing.T) {
	machine, err := New(t.Context(), Options{
		Deterministic: true, Seed: 1,
		MemoryBytes: 256 << 20,
		CPUs:        2,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = machine.Close(context.Background()) }()
	meminfo := readProcFile(t, machine, t.Context(), "/proc/meminfo")
	if !strings.Contains(meminfo, "MemTotal:") || !strings.Contains(meminfo, "262144 kB") {
		t.Fatalf("meminfo=%q", meminfo)
	}
	cpuinfo := readProcFile(t, machine, t.Context(), "/proc/cpuinfo")
	if strings.Count(cpuinfo, "processor") != 2 || !strings.Contains(cpuinfo, "Assistant Sandbox Process Model") {
		t.Fatalf("cpuinfo=%q", cpuinfo)
	}
	mounts := readProcFile(t, machine, t.Context(), "/proc/mounts")
	for _, point := range []string{"/", "/dev", "/proc"} {
		if !strings.Contains(mounts, " "+point+" ") {
			t.Fatalf("mounts 缺少 %s:\n%s", point, mounts)
		}
	}
	stat := readProcFile(t, machine, t.Context(), "/proc/stat")
	if !strings.HasPrefix(stat, "cpu ") || !strings.Contains(stat, "btime ") ||
		!strings.Contains(stat, "processes ") {
		t.Fatalf("stat=%q", stat)
	}
	if uptime := readProcFile(t, machine, t.Context(), "/proc/uptime"); !strings.Contains(uptime, ".") {
		t.Fatalf("uptime=%q", uptime)
	}
	if loadavg := readProcFile(t, machine, t.Context(), "/proc/loadavg"); !strings.Contains(loadavg, "/") {
		t.Fatalf("loadavg=%q", loadavg)
	}
}
