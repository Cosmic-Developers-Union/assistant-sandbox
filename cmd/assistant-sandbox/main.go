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

	"github.com/Cosmic-Developers-Union/assistant-sandbox/adapters/responses"
	nativeshell "github.com/Cosmic-Developers-Union/assistant-sandbox/guest/native"
	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/nanocli"
	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

var version = "dev"

const (
	guestHome      = "/root"
	guestWorkspace = guestHome + "/workspace"
)

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "serve" {
		return runHost(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "desktop" {
		return runDesktop(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "nano" {
		return nanocli.Run(ctx, args[1:], terminalPair(stdin, stdout), stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "exec" {
		return runSDKCLI(ctx, args[1:], stdout, stderr)
	}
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
	engine := flags.String("engine", "auto", "执行引擎: auto、uml 或 qemu")
	backendName := flags.String("backend", "auto", "执行后端: auto 或 linux/amd64")
	showVersion := flags.BoolP("version", "V", false, "显示版本")
	help := flags.BoolP("help", "h", false, "显示帮助")
	if err := flags.Parse(args); err != nil {
		return 1, err
	}
	if *help {
		_, _ = fmt.Fprintln(stderr, "assistant-sandbox exec --help   并发执行命令")
		_, _ = fmt.Fprintln(stderr, "assistant-sandbox desktop      打开客体桌面\nassistant-sandbox nano         启动轻量 Shell")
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
	mode := sandbox.ModeCommand
	switch {
	case interactive:
		mode = sandbox.ModeTerminal
	case *session:
		mode = sandbox.ModeScript
	}
	if interactive || *verbose {
		_, _ = fmt.Fprintf(stderr, "assistant-sandbox %s (linux/amd64)\n", version)
	}
	if *debug {
		selected := *engine
		if selected == "auto" {
			selected = "uml"
			if runtime.GOOS == "windows" {
				selected = "qemu"
			}
		}
		_, _ = fmt.Fprintf(stderr, "debug: backend=linux/amd64 engine=%s\n", selected)
	}
	if interactive {
		terminal := stdin.(*os.File)
		state, err := term.MakeRaw(int(terminal.Fd()))
		if err != nil {
			return 1, err
		}
		defer func() { _ = term.Restore(int(terminal.Fd()), state) }()
	}
	r, err := cliRuntime()
	if err != nil {
		return 1, err
	}
	config := sandbox.Options{
		Mode: mode, Engine: *engine, Shell: string(selectedShell), Script: *command, Term: os.Getenv("TERM"),
		Directory: *dir, ReadOnly: *readOnly, System: diskPath,
		Mounts: sdkMounts(volumes), MemoryMiB: memoryBytes >> 20, Debug: *debug,
	}
	if *work {
		guest, err := r.Create(ctx, config, stderr)
		if err != nil {
			return 1, err
		}
		if input, ok := stdin.(*os.File); ok {
			stop := context.AfterFunc(ctx, func() { _ = input.Close() })
			defer stop()
		}
		err = responses.Serve(ctx, guest, stdin, stdout)
		err = errors.Join(err, guest.Destroy())
		if err != nil {
			return 1, err
		}
		return 0, nil
	}
	return r.Run(ctx, config, stdin, stdout, stderr)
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
