// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package instance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/guest/hostroot"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/resources"
	"golang.org/x/sys/unix"
)

// NativeExecSpec 描述一次原生客体执行。客体继承调用方提供的标准流。
// 初始化句柄只由可信 init 和显式配置的出口代理持有。
type NativeExecSpec struct {
	Program string
	Args    []string
	Dir     string
	Env     map[string]string
	Stdin   *os.File
	Stdout  *os.File
	Stderr  *os.File

	controllingTTY bool
}

// NativeExit 是原生客体进程的退出状态。
type NativeExit struct {
	Code   int
	Signal syscall.Signal
}

// NativeVM 是 linux/amd64 原生后端的最小生命周期实现。
type NativeVM struct {
	root           string
	scratch        string
	helper         *os.File
	mountpoint     string
	rootMount      *os.File
	files          *os.Root
	egressDir      *os.File
	cgroupParent   string
	cgroup         string
	processTimeout time.Duration
	egress         *nativeEgress

	mu        sync.Mutex
	closed    bool
	processes map[int]*NativeProcess
	sessions  map[*NativeSession]struct{}
	mounts    map[string]nativeMount
}

type nativeMount struct {
	source string
	file   *os.File
	dev    uint64
	inode  uint64
}

type nativeBackendFactory struct{}

func (nativeBackendFactory) Backend() Backend { return BackendNativeAMD64 }

func (nativeBackendFactory) New(ctx context.Context, opts Options) (BackendInstance, error) {
	machine, err := newNativeVM(ctx, opts)
	if err != nil {
		return nil, err
	}
	return machine, nil
}

func validateNativeOptions(opts Options) error {
	if opts.Session.Work != 0 || opts.Process.Work != 0 {
		return ErrNativeWorkBudgetUnsupported
	}
	session := opts.Session
	session.Memory = 0 // enforced by memory.max
	if session != (resources.Limits{}) || opts.Process != (resources.Limits{}) || opts.ShmBytes > 0 {
		return ErrNativeResourceBudgetUnsupported
	}
	if opts.MemoryBytes != 0 && opts.Session.Memory > opts.MemoryBytes {
		return fmt.Errorf("session memory budget %d exceeds VM memory %d: %w", opts.Session.Memory, opts.MemoryBytes, errno.Invalid)
	}
	if !opts.AllowGuestRWX {
		return ErrNativeStrictWXUnsupported
	}
	return nil
}

func newNativeVM(ctx context.Context, opts Options) (_ *NativeVM, err error) {
	if err := validateNativeOptions(opts); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.ProcessTimeout > ^uint64(0)>>1 {
		return nil, fmt.Errorf("ProcessTimeout exceeds duration range: %w", errno.Invalid)
	}
	base, err := delegatedCgroupDirectory(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNativeCapability, err)
	}
	machine := &NativeVM{
		processTimeout: time.Duration(opts.ProcessTimeout), //nolint:gosec // checked against MaxInt64 above
		processes:      map[int]*NativeProcess{}, sessions: map[*NativeSession]struct{}{}, mounts: map[string]nativeMount{},
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, machine.cleanup())
		}
	}()
	machine.cgroupParent, machine.cgroup, err = createNativeCgroup(base, opts)
	if err != nil {
		return nil, err
	}
	machine.scratch, err = os.MkdirTemp("", "assistant-native-")
	if err != nil {
		return nil, fmt.Errorf("create native control directory: %w", err)
	}
	machine.mountpoint, err = nativeMountpoint(machine.scratch)
	if err != nil {
		return nil, err
	}
	machine.helper, err = createNativeInit()
	if err != nil {
		return nil, err
	}
	machine.rootMount, err = createNativeRoot(ctx, machine.helper)
	if err != nil {
		return nil, err
	}
	machine.root = nativeFDPath(machine.rootMount)
	if err := hostroot.Extract(ctx, hostroot.Archive(), machine.root); err != nil {
		return nil, fmt.Errorf("extract native root filesystem: %w", err)
	}
	machine.files, err = os.OpenRoot(machine.root)
	if err != nil {
		return nil, fmt.Errorf("open native filesystem: %w", err)
	}
	if opts.HostNetwork != nil || opts.Egress != nil {
		machine.egressDir, err = createNativeRoot(ctx, machine.helper)
		if err != nil {
			return nil, err
		}
		machine.egress, err = startNativeEgress(nativeFDPath(machine.egressDir), opts.HostNetwork, opts.Egress)
		if err != nil {
			return nil, err
		}
	}
	return machine, nil
}

func createNativeCgroup(base string, opts Options) (string, string, error) {
	parent, err := os.MkdirTemp(base, "assistant-sandbox-")
	if err != nil {
		return "", "", fmt.Errorf("create native cgroup parent: %w", err)
	}
	leaf := filepath.Join(parent, "vm")
	if err := os.Mkdir(leaf, 0o750); err != nil {
		_ = os.Remove(parent)
		return "", "", fmt.Errorf("create native cgroup: %w", err)
	}
	cleanup := func() {
		_ = os.Remove(leaf)
		_ = os.Remove(parent)
	}
	if err := os.WriteFile(filepath.Join(parent, "cgroup.subtree_control"), []byte("+cpu +memory +pids"), 0o600); err != nil { //nolint:gosec // parent is created under the delegated cgroup base
		cleanup()
		return "", "", fmt.Errorf("enable native cgroup controllers: %w", err)
	}
	memory := opts.Session.Memory
	if memory == 0 {
		memory = opts.MemoryBytes
	}
	if memory == 0 {
		memory = 1 << 30
	}
	cpus := opts.CPUs
	if cpus == 0 {
		cpus = 2
	}
	pids := opts.MaxProcesses
	if pids == 0 {
		pids = defaultMaxProcesses
	}
	limits := map[string]string{
		"memory.max":      strconv.FormatUint(memory, 10),
		"memory.swap.max": "0",
		"cpu.max":         fmt.Sprintf("%d 100000", cpus*100000),
		"pids.max":        strconv.Itoa(pids),
	}
	for name, value := range limits {
		if err := os.WriteFile(filepath.Join(leaf, name), []byte(value), 0o600); err != nil { //nolint:gosec // leaf is the per-VM cgroup
			cleanup()
			return "", "", fmt.Errorf("set native cgroup %s: %w", name, err)
		}
	}
	return parent, leaf, nil
}

// NativeStatus 是 cgroup v2 的实际资源计量。
type NativeStatus struct {
	MemoryCurrent   uint64
	MemoryMax       uint64
	CPUUsageMicros  uint64
	CPUQuotaMicros  uint64
	CPUPeriodMicros uint64
	PidsCurrent     uint64
	PidsMax         uint64
}

// Status 读取该 VM 的 cgroup 计量与配额。
func (v *NativeVM) Status(ctx context.Context) (NativeStatus, error) {
	if err := ctx.Err(); err != nil {
		return NativeStatus{}, err
	}
	memoryCurrent, err := readNativeUint(filepath.Join(v.cgroup, "memory.current"))
	if err != nil {
		return NativeStatus{}, err
	}
	memoryMax, err := readNativeUint(filepath.Join(v.cgroup, "memory.max"))
	if err != nil {
		return NativeStatus{}, err
	}
	quota, period, err := v.readNativeCPUQuota()
	if err != nil {
		return NativeStatus{}, err
	}
	cpuData, err := os.ReadFile(filepath.Join(v.cgroup, "cpu.stat"))
	if err != nil {
		return NativeStatus{}, err
	}
	var cpuUsage uint64
	for line := range strings.SplitSeq(string(cpuData), "\n") {
		key, value, ok := strings.Cut(line, " ")
		if ok && key == "usage_usec" {
			cpuUsage, _ = strconv.ParseUint(value, 10, 64)
			break
		}
	}
	pidsCurrent, err := readNativeUint(filepath.Join(v.cgroup, "pids.current"))
	if err != nil {
		return NativeStatus{}, err
	}
	pidsMax, err := readNativeUint(filepath.Join(v.cgroup, "pids.max"))
	if err != nil {
		return NativeStatus{}, err
	}
	return NativeStatus{
		MemoryCurrent: memoryCurrent, MemoryMax: memoryMax,
		CPUUsageMicros: cpuUsage, CPUQuotaMicros: quota, CPUPeriodMicros: period,
		PidsCurrent: pidsCurrent, PidsMax: pidsMax,
	}, nil
}

func readNativeUint(name string) (uint64, error) {
	data, err := os.ReadFile(name) //nolint:gosec // name is a file in the per-VM cgroup control directory
	if err != nil {
		return 0, err
	}
	value := strings.TrimSpace(string(data))
	if value == "max" {
		return ^uint64(0), nil
	}
	return strconv.ParseUint(value, 10, 64)
}

func (v *NativeVM) readNativeCPUQuota() (uint64, uint64, error) {
	data, err := os.ReadFile(filepath.Join(v.cgroup, "cpu.max"))
	if err != nil {
		return 0, 0, err
	}
	quotaText, periodText, ok := strings.Cut(strings.TrimSpace(string(data)), " ")
	if !ok {
		return 0, 0, fmt.Errorf("invalid cpu.max %q", data)
	}
	quota, err := strconv.ParseUint(quotaText, 10, 64)
	if err != nil {
		return 0, 0, err
	}
	period, err := strconv.ParseUint(periodText, 10, 64)
	return quota, period, err
}

// Root 返回宿主进程访问客体根的路径，在 VM 存活期间有效。
func (v *NativeVM) Root() string { return v.root }

// Mount 把宿主授权目录 bind mount 到客体绝对路径。宿主符号链接在
// 注册时解析；客体侧符号链接和 .. 不能越出该 bind mount。
func (v *NativeVM) Mount(host, guest string) error {
	absoluteHost, err := filepath.Abs(host)
	if err != nil {
		return fmt.Errorf("resolve native mount source: %w", err)
	}
	resolvedHost, err := filepath.EvalSymlinks(absoluteHost)
	if err != nil {
		return fmt.Errorf("resolve native mount source: %w", err)
	}
	cleanGuest := path.Clean(guest)
	if !path.IsAbs(cleanGuest) || cleanGuest == "/" || strings.Contains(cleanGuest, "=") {
		return fmt.Errorf("native mount target must be an absolute non-root path: %w", errno.Invalid)
	}
	for _, reserved := range []string{"/dev", "/proc"} {
		if cleanGuest == reserved || strings.HasPrefix(cleanGuest, reserved+"/") {
			return fmt.Errorf("native mount target is reserved: %w", errno.Invalid)
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return errno.Cancelled
	}
	for target := range v.mounts {
		if target == cleanGuest || strings.HasPrefix(target, cleanGuest+"/") || strings.HasPrefix(cleanGuest, target+"/") {
			return fmt.Errorf("native mount target overlaps %s: %w", target, errno.AddressInUse)
		}
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, resolvedHost, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return fmt.Errorf("open native mount source: %w", err)
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return fmt.Errorf("stat native mount source: %w", err)
	}
	v.mounts[cleanGuest] = nativeMount{
		source: resolvedHost, file: os.NewFile(uintptr(fd), "native mount source"),
		dev: stat.Dev, inode: stat.Ino,
	}
	return nil
}

// Mounts 返回当前授权挂载的副本。
func (v *NativeVM) Mounts() map[string]string {
	v.mu.Lock()
	defer v.mu.Unlock()
	mounts := make(map[string]string, len(v.mounts))
	for target, source := range v.mounts {
		mounts[target] = source.source
	}
	return mounts
}

// Exec 在隔离 namespace 中启动客体程序，并在 init 完成 pivot_root、
// capabilities 清除和 seccomp 安装后才返回。
func (v *NativeVM) Exec(ctx context.Context, spec NativeExecSpec) (*NativeProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if spec.Program == "" || !strings.HasPrefix(spec.Program, "/") {
		return nil, fmt.Errorf("native guest program must be absolute: %w", ErrNativeArchitecture)
	}
	for name, value := range spec.Env {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, '\x00') {
			return nil, fmt.Errorf("invalid native environment entry %q: %w", name, errno.Invalid)
		}
	}
	if spec.Dir == "" {
		spec.Dir = "/"
	}
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return nil, errno.Cancelled
	}
	locked := true
	defer func() {
		if locked {
			v.mu.Unlock()
		}
	}()

	stdin, closeStdin, err := nativeFileOrDefault(spec.Stdin, os.O_RDONLY)
	if err != nil {
		return nil, err
	}
	stdout, closeStdout, err := nativeFileOrDefault(spec.Stdout, os.O_WRONLY)
	if err != nil {
		if closeStdin {
			_ = stdin.Close()
		}
		return nil, err
	}
	stderr, closeStderr, err := nativeFileOrDefault(spec.Stderr, os.O_WRONLY)
	if err != nil {
		if closeStdin {
			_ = stdin.Close()
		}
		if closeStdout {
			_ = stdout.Close()
		}
		return nil, err
	}
	controlReader, controlWriter, err := os.Pipe()
	if err != nil {
		closeNativeFiles(stdin, closeStdin, stdout, closeStdout, stderr, closeStderr)
		return nil, fmt.Errorf("create native control pipe: %w", err)
	}
	gateReader, gateWriter, err := os.Pipe()
	if err != nil {
		_ = controlReader.Close()
		_ = controlWriter.Close()
		closeNativeFiles(stdin, closeStdin, stdout, closeStdout, stderr, closeStderr)
		return nil, fmt.Errorf("create native start gate: %w", err)
	}
	arguments := []string{"assistant-init", "--rootfs", v.mountpoint, "--chdir", spec.Dir}
	if spec.controllingTTY {
		arguments = append(arguments, "--pty")
	}
	for _, guest := range slices.Sorted(maps.Keys(v.mounts)) {
		source := v.mounts[guest]
		arguments = append(arguments, "--mount", fmt.Sprintf("%s=%d:%d:%s", guest, source.dev, source.inode, source.source))
	}
	environment := maps.Clone(spec.Env)
	if environment == nil {
		environment = map[string]string{}
	}
	files := []*os.File{stdin, stdout, stderr, controlWriter, gateReader, v.rootMount, v.egressDir, v.helper}
	if v.egress != nil {
		arguments = append(arguments, "--egress")
		maps.Copy(environment, v.egress.environment())
	}
	for _, value := range nativeEnvironment(environment) {
		arguments = append(arguments, "--env", value)
	}
	arguments = append(arguments, "--", spec.Program)
	arguments = append(arguments, spec.Args...)
	attributes := &os.ProcAttr{
		Dir: "/", Env: []string{"GOMAXPROCS=1"}, Files: files,
		Sys: nativeProcessAttributes(nativeNamespaces),
	}
	process, err := os.StartProcess(nativeInitPath, arguments, attributes)

	_ = controlWriter.Close()
	_ = gateReader.Close()
	closeNativeFiles(stdin, closeStdin, stdout, closeStdout, stderr, closeStderr)
	if err != nil {
		_ = controlReader.Close()
		_ = gateWriter.Close()
		return nil, fmt.Errorf("start native guest: %w", err)
	}
	handle := &NativeProcess{
		process: process,
		done:    make(chan struct{}),
		vm:      v,
		timeout: v.processTimeout,
	}
	if handle.timeout > 0 {
		handle.timer = time.AfterFunc(handle.timeout, func() { _ = handle.Cancel() })
	}
	v.processes[process.Pid] = handle
	go handle.wait()
	// Keep Close from deleting the leaf while the process is being admitted.
	admitErr := admitNativeProcess(v.cgroup, process.Pid, gateWriter)
	v.mu.Unlock()
	locked = false
	if admitErr != nil {
		_ = controlReader.Close()
		abortNativeProcess(handle)
		return nil, admitErr
	}
	if err := awaitNativeReady(ctx, controlReader); err != nil {
		abortNativeProcess(handle)
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil, errno.Cancelled
	}
	return handle, nil
}

func admitNativeProcess(cgroup string, pid int, gate *os.File) error {
	if gate != nil {
		defer func() { _ = gate.Close() }()
	}
	if err := os.WriteFile(filepath.Join(cgroup, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o600); err != nil { //nolint:gosec // cgroup is the per-VM control directory
		return fmt.Errorf("admit native guest to cgroup: %w", err)
	}
	if gate == nil {
		return nil
	}
	if _, err := gate.Write([]byte{1}); err != nil {
		return fmt.Errorf("release native start gate: %w", err)
	}
	return nil
}

func abortNativeProcess(handle *NativeProcess) {
	_ = handle.Cancel()
	select {
	case <-handle.done:
	case <-time.After(5 * time.Second):
	}
}

// Run 启动并等待一个短生命周期客体程序。
func (v *NativeVM) Run(ctx context.Context, spec NativeExecSpec) (NativeExit, error) {
	process, err := v.Exec(ctx, spec)
	if err != nil {
		return NativeExit{}, err
	}
	return process.Wait(ctx)
}

// NativeProcess 是原生客体进程句柄。
type NativeProcess struct {
	process *os.Process
	vm      *NativeVM
	done    chan struct{}
	result  NativeExit
	err     error
	timeout time.Duration
	timer   *time.Timer
}

// ID 返回宿主可见的进程号；客体 PID namespace 内该进程通常为 PID 1。
func (p *NativeProcess) ID() int { return p.process.Pid }

func (p *NativeProcess) wait() {
	if p.timer != nil {
		defer p.timer.Stop()
	}
	state, err := p.process.Wait()
	if err == nil {
		if status, ok := state.Sys().(syscall.WaitStatus); ok {
			if status.Exited() {
				p.result.Code = status.ExitStatus()
			} else if status.Signaled() {
				p.result.Signal = status.Signal()
				p.result.Code = 128 + int(status.Signal())
			}
		}
	}
	p.err = err
	if p.vm != nil {
		p.vm.mu.Lock()
		if p.vm.processes[p.process.Pid] == p {
			delete(p.vm.processes, p.process.Pid)
		}
		p.vm.mu.Unlock()
	}
	close(p.done)
}

// Wait 等待进程结束；取消等待不会终止进程。
func (p *NativeProcess) Wait(ctx context.Context) (NativeExit, error) {
	select {
	case <-p.done:
		return p.result, p.err
	case <-ctx.Done():
		return NativeExit{}, ctx.Err()
	}
}

// Signal 向客体 init 投递宿主信号。
func (p *NativeProcess) Signal(signal syscall.Signal) error {
	return p.process.Signal(signal)
}

// Cancel 强制终止当前客体进程；PID namespace init 退出时内核会清理
// 该命名空间内的全部后代。
func (p *NativeProcess) Cancel() error {
	return p.process.Kill()
}

// Shutdown 是 Close 的生命周期别名。
func (v *NativeVM) Shutdown(ctx context.Context) error { return v.Close(ctx) }

// Close 幂等关闭 VM：杀死全部活动进程与会话并删除私有根目录。
func (v *NativeVM) Close(ctx context.Context) error {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return nil
	}
	v.closed = true
	processes := make([]*NativeProcess, 0, len(v.processes))
	for _, process := range v.processes {
		processes = append(processes, process)
	}
	sessions := make([]*NativeSession, 0, len(v.sessions))
	for session := range v.sessions {
		sessions = append(sessions, session)
	}
	v.processes = map[int]*NativeProcess{}
	v.sessions = map[*NativeSession]struct{}{}
	v.mu.Unlock()
	for _, process := range processes {
		_ = process.process.Kill()
	}
	deadline, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	for _, process := range processes {
		select {
		case <-process.done:
		case <-deadline.Done():
		}
	}
	sessionCtx, cancelSessions := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancelSessions()
	for _, session := range sessions {
		_ = session.Close(sessionCtx)
	}
	return errors.Join(ctx.Err(), v.cleanup())
}

func (v *NativeVM) cleanup() error {
	var cleanupErr error
	if v.egress != nil {
		cleanupErr = errors.Join(cleanupErr, v.egress.Close())
	}
	if v.cgroup != "" {
		if err := os.WriteFile(filepath.Join(v.cgroup, "cgroup.kill"), []byte("1"), 0o600); err != nil && !errors.Is(err, os.ErrNotExist) { //nolint:gosec // cgroup is the per-VM control directory
			cleanupErr = errors.Join(cleanupErr, err)
		}
		cleanupErr = errors.Join(cleanupErr, os.Remove(v.cgroup))
	}
	if v.cgroupParent != "" {
		cleanupErr = errors.Join(cleanupErr, os.Remove(v.cgroupParent))
	}
	if v.egressDir != nil {
		cleanupErr = errors.Join(cleanupErr, v.egressDir.Close())
	}
	if v.files != nil {
		cleanupErr = errors.Join(cleanupErr, v.files.Close())
	}
	if v.rootMount != nil {
		cleanupErr = errors.Join(cleanupErr, v.rootMount.Close())
	}
	if v.helper != nil {
		cleanupErr = errors.Join(cleanupErr, v.helper.Close())
	}
	for _, mount := range v.mounts {
		cleanupErr = errors.Join(cleanupErr, mount.file.Close())
	}
	return errors.Join(cleanupErr, os.RemoveAll(v.scratch))
}

func nativeFileOrDefault(file *os.File, mode int) (*os.File, bool, error) {
	if file != nil {
		return file, false, nil
	}
	opened, err := os.OpenFile(os.DevNull, mode, 0)
	if err != nil {
		return nil, false, fmt.Errorf("open native stdio fallback: %w", err)
	}
	return opened, true, nil
}

func closeNativeFiles(stdin *os.File, closeStdin bool, stdout *os.File, closeStdout bool, stderr *os.File, closeStderr bool) {
	if closeStdin {
		_ = stdin.Close()
	}
	if closeStdout {
		_ = stdout.Close()
	}
	if closeStderr {
		_ = stderr.Close()
	}
}

func nativeEnvironment(explicit map[string]string) []string {
	values := map[string]string{
		"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin",
		"HOME": "/root",
		"LANG": "C.UTF-8",
	}
	maps.Copy(values, explicit)
	environment := make([]string, 0, len(values))
	for _, name := range slices.Sorted(maps.Keys(values)) {
		environment = append(environment, name+"="+values[name])
	}
	return environment
}

func awaitNativeReady(ctx context.Context, control *os.File) error {
	defer func() { _ = control.Close() }()
	type ready struct {
		line string
		err  error
	}
	result := make(chan ready, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(control, 4096))
		response := strings.TrimSpace(string(data))
		if err == nil && strings.HasPrefix(response, "READY ") && !strings.Contains(response, "\n") {
			response = "READY"
		}
		result <- ready{line: response, err: err}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case response := <-result:
		if response.err != nil {
			return fmt.Errorf("read native init status: %w", response.err)
		}
		if strings.Contains(response.line, "ERROR ") {
			return fmt.Errorf("native init failed: %s", response.line[strings.Index(response.line, "ERROR ")+len("ERROR "):])
		}
		if response.line == "READY" || strings.HasPrefix(response.line, "READY ") {
			return nil
		}
		return fmt.Errorf("invalid native init response %q", response.line)
	}
}
