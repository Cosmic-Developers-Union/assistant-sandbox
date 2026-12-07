// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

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
	"github.com/Cosmic-Developers-Union/assistant-sandbox/internal/nanocli"
	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var version = "dev"

const (
	guestHome      = "/root"
	guestWorkspace = guestHome + "/workspace"
)

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	root := newGuestCommand("assistant-sandbox", "Run Bash or launch the Debian desktop", false)
	root.SilenceUsage = true
	root.SilenceErrors = true
	root.SetIn(stdin)
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.SetArgs(append([]string{}, args...))
	root.AddCommand(
		newGuestCommand("bash", "Run Bash inside the sandbox", false),
		newGuestCommand("desktop", "Launch the Debian desktop", true),
		newExecCommand(), newDoctorCommand(), newHostCommand(), newMCPCommand(),
		newSelfCommand(), newImagesCommand(), newEnginesCommand(),
		&cobra.Command{
			Use: "nano", Short: "Run the lightweight shell", DisableFlagParsing: true,
			RunE: withExitCode(func(cmd *cobra.Command, args []string) (int, error) {
				input, output := cmd.InOrStdin(), cmd.OutOrStdout()
				return nanocli.Run(cmd.Context(), args, terminalPair(input, output), input, output, cmd.ErrOrStderr())
			}),
		},
	)
	err := root.ExecuteContext(ctx)
	var status commandExit
	if errors.As(err, &status) {
		return status.code, status.cause
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

type commandExit struct {
	code  int
	cause error
}

func (e commandExit) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return fmt.Sprintf("exit status %d", e.code)
}

func withExitCode(run func(*cobra.Command, []string) (int, error)) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		code, err := run(cmd, args)
		if code != 0 {
			return commandExit{code: code, cause: err}
		}
		return err
	}
}

func newGuestCommand(name, summary string, desktopByDefault bool) *cobra.Command {
	cmd := &cobra.Command{Use: name, Short: summary, Args: cobra.NoArgs}
	flags := cmd.Flags()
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
	desktop := flags.Bool("desktop", desktopByDefault, "启用客体桌面并打印 noVNC 地址")
	openDesktop := flags.Bool("open", false, "在默认浏览器中打开客体桌面")
	attach := attachFlags(flags)
	egress, publish := networkFlags(flags)
	dryRun := flags.Bool("dry-run", false, "显示执行配置")
	debug := flags.Bool("debug", false, "输出调试信息")
	verbose := flags.Bool("verbose", false, "显示版本和实际执行后端")
	engine := flags.String("engine", "auto", "执行引擎: auto、uml 或 qemu")
	backendName := flags.String("backend", "auto", "执行后端: auto 或 linux/amd64")
	showVersion := flags.BoolP("version", "V", false, "显示版本")
	cmd.RunE = withExitCode(func(cmd *cobra.Command, _ []string) (int, error) {
		ctx := cmd.Context()
		stdin, stdout, stderr := cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
		if *showVersion {
			_, _ = fmt.Fprintf(stdout, "assistant-sandbox %s\n", version)
			return 0, nil
		}
		if *readOnly && *dir == "" {
			return 1, errors.New("--read-only requires --dir")
		}
		hasCommand := flags.Changed("command")
		if *openDesktop && !*desktop {
			return 1, errors.New("--open requires --desktop")
		}
		if *desktop && (hasCommand || *session || *noPTY || flags.Changed("shell")) {
			return 1, errors.New("--desktop opens the guest terminal in the browser; remove --command, --session, --no-pty and --shell")
		}
		if hasCommand && *session {
			return 1, errors.New("--command and --session cannot be used together")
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
			_, _ = fmt.Fprintf(stderr, "工作区=%s shell=%s 只读=%t cpus=%d memory=%s desktop=%t\n",
				workspace, selectedShell, *readOnly, *cpus, *memory, *desktop)
		}
		if *dryRun {
			return 0, nil
		}
		if *attach.address != "" || *attach.id != "" {
			if !*desktop {
				return 2, errors.New("--host and --sandbox require --desktop")
			}
			if flags.Changed("engine") || flags.Changed("memory") || flags.Changed("dir") ||
				flags.Changed("disk") || flags.Changed("allow-egress") || flags.Changed("publish") || *readOnly {
				return 2, errors.New("configure workspace, disks, memory and network when creating the sandbox")
			}
			guest, err := attach.connect(ctx)
			if err != nil {
				return 1, err
			}
			viewer, err := guest.DesktopURL(ctx)
			if err != nil {
				return 1, err
			}
			return 0, showDesktopURL(viewer, *openDesktop, stdout, stderr)
		}
		r, err := cliRuntime(ctx, stderr)
		if err != nil {
			return 1, err
		}
		config := sandbox.Options{
			Engine: *engine, Shell: string(selectedShell), Term: os.Getenv("TERM"),
			Directory: *dir, ReadOnly: *readOnly, System: diskPath,
			Mounts: sdkMounts(volumes), MemoryMiB: memoryBytes >> 20, Debug: *debug,
			AllowEgress: *egress, Publish: *publish,
		}
		if *desktop {
			return runDesktop(ctx, r, config, *openDesktop, stdout, stderr)
		}
		// 终端里的裸 `assistant-sandbox` 不能把 stdin 读到 EOF:用户会
		// 输入命令但永远没有 EOF,表现为卡住。交互终端自动进入逐行会话;
		// 管道/文件输入仍保留“无 -c 时读取完整脚本”的语义。
		if !*session && !hasCommand && stdinIsTerminal(stdin) {
			*session = true
		}
		if !hasCommand && !*session {
			data, err := io.ReadAll(io.LimitReader(stdin, (64<<10)+1))
			if err != nil {
				return 1, err
			}
			*command = string(data)
		}
		interactive := *session && !*noPTY && terminalPair(stdin, stdout)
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
		config.Mode = mode
		config.Script = *command
		return r.Run(ctx, config, stdin, stdout, stderr)
	})
	return cmd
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
