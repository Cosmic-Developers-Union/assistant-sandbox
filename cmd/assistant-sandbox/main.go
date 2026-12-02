package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"time"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/memfs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/qcowfs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/filesystem/readonly"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/guest/devroot"
	nativeshell "github.com/Cosmic-Developers-Union/assistant-sandbox/guest/native"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/instance"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/platform/filesystem"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fd"
	vmfs "github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fs"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/resources"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

var version = "dev"

type nativeCLIConfig struct {
	shell          nativeshell.Shell
	environment    map[string]string
	command        string
	session        bool
	interactive    bool
	workspace      string
	mountWorkspace bool
	readOnly       bool
	volumes        []diskMount
	stdin          io.Reader
	stdout         io.Writer
	stderr         io.Writer
}

// run 只调用公开 VM API(instance/guest native):单次执行在同一
// VM 内核中运行真实客体 shell,不再创建第二套运行时。
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "bash" {
		args = args[1:]
	}
	flags := pflag.NewFlagSet("assistant-sandbox", pflag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "独立挂载到 /work 的宿主目录（默认使用临时工作区）")
	diskArgs := flags.StringArray("disk", nil, "启用持久化的 QCOW2 文件，或 /客体挂载点=镜像路径（可重复）")
	command := flags.StringP("command", "c", "", "shell 脚本（默认 Bash）；未指定时读取标准输入")
	shellName := flags.String("shell", "bash", "原生客体 shell: bash 或 sh（zsh 暂不支持）")
	tools := flags.String("tools", "dev", "开发工具包: dev 或 minimal")
	cpus := flags.Int("cpus", 2, "客体 CPU 数 (1..8)")
	memory := flags.String("memory", "4g", "客体内存 (256m..16g，例如 300m/1.5g/16g)")
	noPTY := flags.Bool("no-pty", false, "禁用宿主 PTY，仅用于排查终端兼容问题")
	readOnly := flags.Bool("read-only", false, "以只读方式挂载宿主工作区")
	allowGuestRWX := flags.Bool("allow-guest-rwx", true, "允许开发环境中的客体 JIT 使用可写可执行页；设为 false 启用严格 W^X")
	session := flags.Bool("session", false, "从 stdin 运行 shell 并保持同一 VM 会话")
	dryRun := flags.Bool("dry-run", false, "显示执行配置")
	debug := flags.Bool("debug", false, "输出调试信息")
	verbose := flags.Bool("verbose", false, "显示版本和实际执行后端")
	backendName := flags.String("backend", "auto", "执行后端: auto、linux/amd64 或 riscv64")
	showVersion := flags.BoolP("version", "V", false, "显示版本")
	help := flags.BoolP("help", "h", false, "显示帮助")
	if err := flags.Parse(args); err != nil {
		return 1, err
	}
	if *help {
		flags.PrintDefaults()
		return 0, nil
	}
	if *showVersion {
		_, _ = fmt.Fprintf(stdout, "assistant-sandbox %s\n", version)
		return 0, nil
	}
	if flags.NArg() != 0 {
		return 1, fmt.Errorf("不支持位置参数: %v", flags.Args())
	}
	if *readOnly && *dir == "" {
		return 1, errors.New("--read-only requires --dir")
	}
	if *tools != "dev" && *tools != "minimal" {
		return 1, fmt.Errorf("不支持的开发工具包 %q（可用: dev, minimal）", *tools)
	}
	requestedBackend := instance.BackendAuto
	switch *backendName {
	case "auto":
	case "riscv64":
		requestedBackend = instance.BackendRISC64
	case "linux/amd64":
		requestedBackend = instance.BackendNativeAMD64
	default:
		return 1, fmt.Errorf("不支持的后端 %q（可用: auto, riscv64, linux/amd64）", *backendName)
	}
	memoryBytes, err := parseMemory(*memory)
	if err != nil {
		return 1, err
	}
	selectedShell, err := nativeshell.Parse(*shellName)
	if err != nil {
		return 1, err
	}
	workspace := "未挂载（临时内存 /work）"
	mountWorkspace := *dir != ""
	if mountWorkspace {
		absolute, err := filepath.Abs(*dir)
		if err != nil {
			return 1, err
		}
		workspace = absolute
	}
	diskPath, volumes, err := parseDisks(*diskArgs, mountWorkspace)
	if err != nil {
		return 1, err
	}
	if mountWorkspace {
		for _, volume := range volumes {
			if err := validateDiskWorkspace(volume.image, workspace); err != nil {
				return 1, err
			}
		}
	}
	if *debug || *dryRun {
		_, _ = fmt.Fprintf(stderr, "工作区=%s shell=%s 只读=%t cpus=%d memory=%s\n",
			workspace, selectedShell, *readOnly, *cpus, *memory)
	}
	if *dryRun {
		return 0, nil
	}
	// 终端里的裸 `assistant-sandbox` 不能把 stdin 读到 EOF:用户会
	// 输入命令但永远没有 EOF,表现为卡住。交互终端自动进入逐行会话;
	// 管道/文件输入仍保留“无 -c 时读取完整脚本”的语义。
	if !*session && *command == "" && stdinIsTerminal(stdin) {
		*session = true
	}
	if *command == "" && !*session {
		data, err := io.ReadAll(io.LimitReader(stdin, (64<<10)+1))
		if err != nil {
			return 1, err
		}
		*command = string(data)
	}
	interactive := *session && !*noPTY && terminalPair(stdin, stdout)
	terminalName := "dumb"
	if interactive {
		terminalName = os.Getenv("TERM")
		if terminalName == "" || terminalName == "dumb" {
			terminalName = "xterm-256color"
		}
	}
	options := instance.Options{Backend: requestedBackend}
	options.MemoryBytes = memoryBytes
	options.CPUs = *cpus
	options.AllowGuestRWX = *allowGuestRWX && (*tools == "dev" || flags.Changed("allow-guest-rwx"))
	if *tools == "minimal" {
		if requestedBackend == instance.BackendNativeAMD64 {
			return 1, fmt.Errorf("--tools=minimal requires the riscv64 backend: %w", instance.ErrBackendUnavailable)
		}
		options.Backend = instance.BackendRISC64
	}
	if *tools == "dev" && options.Backend != instance.BackendNativeAMD64 {
		options.Session = resources.Limits{Memory: memoryBytes, Work: 1 << 38}
		options.Process = resources.Limits{Memory: memoryBytes, Work: 1 << 38}
	}
	environmentMap := map[string]string{
		"HOME": instance.WorkRoot, "PATH": "/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin",
		"LANG": "C.UTF-8", "LC_ALL": "C.UTF-8", "USER": "sandbox",
		"LOGNAME": "sandbox", "TMPDIR": "/tmp", "SHELL": selectedShell.Program(),
		"TERM": terminalName,
	}
	if selectedShell == nativeshell.Bash {
		environmentMap["PS1"] = `sandbox:${PWD}\$ `
	}
	if *tools == "dev" {
		environmentMap["PYTHONHOME"] = "/usr"
		environmentMap["NODE_ICU_DATA"] = "/usr/share/icu/76.1"
	}
	if options.AllowGuestRWX {
		environmentMap["ASSISTANT_SANDBOX_NODE_STANDARD"] = "1"
	}
	config := nativeCLIConfig{
		shell: selectedShell, environment: environmentMap, command: *command,
		session: *session, interactive: interactive, workspace: workspace,
		mountWorkspace: mountWorkspace, readOnly: *readOnly, volumes: volumes,
		stdin: stdin, stdout: stdout, stderr: stderr,
	}
	var disk *filesystem.QCOWDisk
	if diskPath != "" {
		if *tools != "dev" {
			return 1, errors.New("--disk requires --tools=dev")
		}
		if mountWorkspace {
			if err := validateDiskWorkspace(diskPath, workspace); err != nil {
				return 1, err
			}
		}
		disk, err = filesystem.OpenQCOWDisk(diskPath)
		if err != nil {
			return 1, err
		}
		defer func() { _ = disk.Close() }()
		delete(environmentMap, "PYTHONHOME")
		delete(environmentMap, "NODE_ICU_DATA")
		if !mountWorkspace {
			environmentMap["HOME"] = "/root"
		}
	}

	var amd64Err error
	if options.Backend != instance.BackendRISC64 && options.AllowGuestRWX &&
		(!flags.Changed("cpus") || *cpus == 1) {
		environmentMap["ASSISTANT_SANDBOX_BACKEND"] = string(instance.BackendNativeAMD64)
		handled, code, err := runAMD64CLI(ctx, config, disk, memoryBytes, *verbose, *debug)
		if handled {
			return code, err
		}
		amd64Err = err
	}
	if len(volumes) > 0 {
		return 1, errors.Join(fmt.Errorf("independent QCOW2 mounts require linux/amd64: %w", instance.ErrBackendUnavailable), amd64Err)
	}
	if *readOnly || disk != nil {
		if options.Backend == instance.BackendNativeAMD64 {
			return 1, fmt.Errorf("linux/amd64 filesystem configuration is unavailable: %w", instance.ErrBackendUnavailable)
		}
		options.Backend = instance.BackendRISC64
	}
	if disk != nil {
		closeArchive, err := configureDebianArchive(&options)
		if err != nil {
			return 1, err
		}
		defer closeArchive()
	}

	started := time.Now()
	selection, err := instance.Open(ctx, options)
	if options.Backend == instance.BackendAuto && errors.Is(err, instance.ErrNativeWorkBudgetUnsupported) {
		// Auto keeps the instruction budget for RISC-V and
		// uses the cgroup CPU quota when native execution is available.
		options.Session.Work = 0
		options.Process = resources.Limits{}
		selection, err = instance.Open(ctx, options)
	}
	if err != nil {
		return 1, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = selection.Close(closeCtx)
	}()
	environmentMap["ASSISTANT_SANDBOX_BACKEND"] = string(selection.Backend)
	if amd64Err != nil {
		selection.NativeUnavailable = errors.Join(selection.NativeUnavailable, amd64Err)
	}
	if *debug {
		_, _ = fmt.Fprintf(stderr, "debug: 创建 VM 用时 %s backend=%s\n", time.Since(started), selection.Backend)
	}
	if interactive || *verbose {
		_, _ = fmt.Fprintf(stderr, "assistant-sandbox %s (%s)\n", version, selection.Backend)
	}
	if selection.NativeUnavailable != nil {
		_, _ = fmt.Fprintf(stderr, "assistant-sandbox: warning: using the slower RISC-V compatibility backend (%v)\n", selection.NativeUnavailable)
	}
	if handled, code, nativeErr := runNativeCLI(ctx, selection.Instance, config); handled {
		return code, nativeErr
	}
	machine, ok := selection.Instance.(*instance.VM)
	if !ok {
		return 1, fmt.Errorf("unsupported backend instance %T", selection.Instance)
	}
	if disk != nil {
		loaded, err := disk.Load(ctx, machine.Root())
		if err != nil {
			return 1, err
		}
		if !loaded {
			if err := devroot.InstallDebian(ctx, machine.Root()); err != nil {
				return 1, err
			}
		}
	} else {
		if err := nativeshell.Install(ctx, machine.Filesystem()); err != nil {
			return 1, err
		}
		if *debug {
			_, _ = fmt.Fprintf(stderr, "debug: 安装客体 shell 用时 %s\n", time.Since(started))
		}
		if *tools == "dev" {
			if err := devroot.Install(ctx, machine.Filesystem()); err != nil {
				return 1, err
			}
			if *debug {
				_, _ = fmt.Fprintf(stderr, "debug: 安装开发工具用时 %s\n", time.Since(started))
			}
		}
	}
	storageLimit := int64(memoryBytes) //nolint:gosec // parseMemory caps the allocation at 16 GiB.
	store, err := qcowfs.NewStore(storageLimit)
	if err != nil {
		return 1, err
	}
	machine.Root().SetFileStorage(storageLimit, func() memfs.FileStorage { return store.NewFile() })
	if mountWorkspace {
		var mount vmfs.System = filesystem.NewMountFilesystem(workspace)
		if *readOnly {
			mount, err = readonly.New(mount)
			if err != nil {
				return 1, err
			}
		}
		if err := machine.Mounts().Mount(instance.WorkRoot, mount); err != nil {
			return 1, err
		}
	}
	if !mountWorkspace {
		volatile, err := memfs.New(machine.Root().Clock(), memfs.Options{})
		if err != nil {
			return 1, err
		}
		volatile.SetFileStorage(storageLimit, func() memfs.FileStorage { return store.NewFile() })
		if err := machine.Mounts().Mount(instance.WorkRoot, volatile); err != nil {
			return 1, err
		}
	}

	code, runErr := runPortableShell(ctx, machine, config, *debug, started)
	if disk != nil && runErr == nil && ctx.Err() == nil {
		shutdown, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := machine.Shutdown(shutdown); err != nil {
			return 1, err
		}
		if err := disk.Save(ctx, machine.Root()); err != nil {
			return 1, err
		}
	}
	return code, runErr
}

func runPortableShell(ctx context.Context, machine *instance.VM, config nativeCLIConfig, debug bool, started time.Time) (int, error) {
	connection, err := machine.Connect(ctx)
	if err != nil {
		return 1, err
	}
	if debug {
		_, _ = fmt.Fprintf(config.stderr, "debug: 建立连接用时 %s\n", time.Since(started))
	}
	if config.session {
		if config.interactive {
			return runPTY(ctx, machine, connection, config.shell, config.environment, config.stdin.(*os.File), config.stdout.(*os.File))
		}
		args := []string{"-s"}
		if config.shell == nativeshell.Bash {
			args = append([]string{"--noprofile", "--norc"}, args...)
		}
		process, err := connection.Exec(ctx, instance.ExecSpec{
			Program: config.shell.Program(),
			Args:    args,
			Dir:     instance.WorkRoot,
			Env:     config.environment,
			Streams: fd.Streams{Input: config.stdin, Output: config.stdout, Error: config.stderr},
		})
		if err != nil {
			return 1, err
		}
		state, err := connection.Wait(ctx, process.ID)
		if err != nil {
			return 1, err
		}
		return int(state.ExitCode), nil
	}
	shellArgs := []string{"-c", config.command}
	if config.shell == nativeshell.Bash {
		shellArgs = []string{"--noprofile", "--norc", "-c", config.command}
	}
	process, err := connection.Exec(ctx, instance.ExecSpec{
		Program: config.shell.Program(),
		Args:    shellArgs,
		Dir:     instance.WorkRoot,
		Env:     config.environment,
		Streams: fd.Streams{Output: config.stdout, Error: config.stderr},
	})
	if err != nil {
		return 1, err
	}
	if debug {
		_, _ = fmt.Fprintf(config.stderr, "debug: 启动 shell 用时 %s\n", time.Since(started))
	}
	state, err := connection.Wait(ctx, process.ID)
	if err != nil {
		return 1, err
	}
	if debug {
		_, _ = fmt.Fprintf(config.stderr, "debug: shell 退出用时 %s\n", time.Since(started))
	}
	return int(state.ExitCode), nil
}

func validateDiskWorkspace(diskPath, workspace string) error {
	absolute, err := filepath.Abs(diskPath)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return err
	}
	shared, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(shared, parent)
	if err == nil && filepath.IsLocal(relative) {
		return errors.New("the QCOW2 disk must be outside the shared workspace")
	}
	return nil
}

func stdinIsTerminal(r io.Reader) bool {
	file, ok := r.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), interruptSignals()...)
	code, err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	cancel()
	if err != nil {
		fmt.Fprintf(os.Stderr, "assistant-sandbox: %v\n", err)
		code = 1
	}
	os.Exit(code)
}
