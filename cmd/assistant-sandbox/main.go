package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"

	nativeshell "github.com/Cosmic-Developers-Union/assistant-sandbox/guest/native"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/platform/filesystem"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

var version = "dev"

const (
	guestHome      = "/root"
	guestWorkspace = guestHome + "/workspace"
)

type nativeCLIConfig struct {
	shell          nativeshell.Shell
	environment    map[string]string
	command        string
	session        bool
	interactive    bool
	work           bool
	workspace      string
	mountWorkspace bool
	readOnly       bool
	volumes        []diskMount
	stdin          io.Reader
	stdout         io.Writer
	stderr         io.Writer
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "bash" {
		args = args[1:]
	}
	flags := pflag.NewFlagSet("assistant-sandbox", pflag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "独立挂载到 $HOME/workspace 的宿主目录（默认使用临时工作区）")
	diskArgs := flags.StringArray("disk", nil, "启用持久化的 QCOW2 文件，或 /客体挂载点=镜像路径（可重复）")
	command := flags.StringP("command", "c", "", "shell 脚本（默认 Bash）；未指定时读取标准输入")
	shellName := flags.String("shell", "bash", "原生客体 shell: bash 或 sh（zsh 暂不支持）")
	cpus := flags.Int("cpus", 1, "客体 CPU 数（当前支持 1）")
	memory := flags.String("memory", "4g", "客体内存 (256m..16g，例如 300m/1.5g/16g)")
	noPTY := flags.Bool("no-pty", false, "禁用宿主 PTY，仅用于排查终端兼容问题")
	readOnly := flags.Bool("read-only", false, "以只读方式挂载宿主工作区")
	allowGuestRWX := flags.Bool("allow-guest-rwx", true, "允许客体 JIT 使用可写可执行页（当前后端要求启用）")
	session := flags.Bool("session", false, "从 stdin 运行 shell 并保持同一 VM 会话")
	work := flags.Bool("work", false, "通过标准输入输出处理 Responses Shell 和 Computer Use 工具调用")
	dryRun := flags.Bool("dry-run", false, "显示执行配置")
	debug := flags.Bool("debug", false, "输出调试信息")
	verbose := flags.Bool("verbose", false, "显示版本和实际执行后端")
	backendName := flags.String("backend", "auto", "执行后端: auto 或 linux/amd64")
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
	if *work && (flags.Changed("command") || flags.Changed("shell")) {
		return 1, errors.New("--work cannot be combined with --command or --shell")
	}
	switch *backendName {
	case "auto", "linux/amd64":
	default:
		return 1, fmt.Errorf("unsupported backend %q (available: auto, linux/amd64)", *backendName)
	}
	if *cpus != 1 {
		return 1, errors.New("this backend supports one guest CPU")
	}
	if !*allowGuestRWX {
		return 1, errors.New("this backend does not support strict guest W^X")
	}
	memoryBytes, err := parseMemory(*memory)
	if err != nil {
		return 1, err
	}
	selectedShell, err := nativeshell.Parse(*shellName)
	if err != nil {
		return 1, err
	}
	workspace := "临时内存 " + guestWorkspace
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
	if *work || (!*session && *command == "" && stdinIsTerminal(stdin)) {
		*session = true
	}
	if *command == "" && !*session {
		data, err := io.ReadAll(io.LimitReader(stdin, (64<<10)+1))
		if err != nil {
			return 1, err
		}
		*command = string(data)
	}
	interactive := !*work && *session && !*noPTY && terminalPair(stdin, stdout)
	terminalName := "dumb"
	if interactive {
		terminalName = os.Getenv("TERM")
		if terminalName == "" || terminalName == "dumb" {
			terminalName = "xterm-256color"
		}
	}
	environmentMap := map[string]string{
		"HOME": guestHome, "PATH": "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin",
		"LANG": "C.UTF-8", "LC_ALL": "C.UTF-8", "USER": "root", "LOGNAME": "root",
		"TMPDIR": "/tmp", "SHELL": selectedShell.Program(), "TERM": terminalName,
		"XDG_CONFIG_HOME":           guestHome + "/.config",
		"XDG_DATA_HOME":             guestHome + "/.local/share",
		"XDG_STATE_HOME":            guestHome + "/.local/state",
		"XDG_CACHE_HOME":            guestHome + "/.cache",
		"XDG_RUNTIME_DIR":           "/run/user/0",
		"HISTFILE":                  guestHome + "/.local/state/bash/history",
		"ASSISTANT_SANDBOX_BACKEND": "linux/amd64",
	}
	if selectedShell == nativeshell.Bash {
		environmentMap["PS1"] = `sandbox:${PWD}\$ `
	}
	config := nativeCLIConfig{
		shell: selectedShell, environment: environmentMap, command: *command,
		session: *session, interactive: interactive, work: *work, workspace: workspace,
		mountWorkspace: mountWorkspace, readOnly: *readOnly, volumes: volumes,
		stdin: stdin, stdout: stdout, stderr: stderr,
	}
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return 1, fmt.Errorf("no Linux guest backend for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	var disk *filesystem.QCOWDisk
	if diskPath != "" {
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
	}
	return runAMD64CLI(ctx, config, disk, memoryBytes, *verbose, *debug)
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
