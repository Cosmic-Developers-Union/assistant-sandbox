// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"errors"

	mcpserver "github.com/Cosmic-Developers-Union/assistant-sandbox/internal/mcpserver"
	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/cobra"
)

func newMCPCommand() *cobra.Command {
	cmd := &cobra.Command{Use: "mcp", Short: "Serve sandbox tools over MCP", Args: cobra.NoArgs}
	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return commandExit{code: 2, cause: err} })
	flags := cmd.Flags()
	dir := flags.String("dir", "", "Host workspace shared as /root/workspace")
	readOnly := flags.Bool("read-only", false, "Share the workspace read-only")
	disks := flags.StringArray("disk", nil, "QCOW2 system disk or /guest/mount=IMAGE")
	engine := flags.String("engine", "auto", "Guest engine: auto, uml, or qemu")
	memory := flags.String("memory", "4g", "Guest memory")
	desktop := flags.Bool("desktop", false, "Enable the MCP desktop tool")
	attach := attachFlags(flags)
	shell := flags.Uint64("shell-id", 0, "Attach to an existing Bash on the selected Host sandbox")
	egress, publish := networkFlags(flags)
	cmd.RunE = withExitCode(func(cmd *cobra.Command, args []string) (int, error) {
		ctx := cmd.Context()
		stdin, stdout, stderr := cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
		if *readOnly && *dir == "" {
			return 2, errors.New("--read-only requires --dir")
		}
		if *attach.address != "" || *attach.id != "" {
			if flags.Changed("engine") || flags.Changed("memory") || flags.Changed("dir") ||
				flags.Changed("disk") || flags.Changed("allow-egress") || flags.Changed("publish") || *readOnly {
				return 2, errors.New("configure workspace, disks, memory and network when creating the sandbox")
			}
			guest, err := attach.connect(ctx)
			if err != nil {
				return 1, err
			}
			if err := mcpserver.ServeHost(ctx, *guest, *shell, *desktop, version, stdin, stdout); err != nil {
				return 1, err
			}
			return 0, nil
		}
		if *shell != 0 {
			return 2, errors.New("--shell-id requires --host and --sandbox")
		}
		bytes, err := parseMemory(*memory)
		if err != nil {
			return 2, err
		}
		system, volumes, err := parseDisks(*disks, *dir != "")
		if err != nil {
			return 2, err
		}
		runtime, err := cliRuntime(ctx, stderr)
		if err != nil {
			return 1, err
		}
		if err := mcpserver.Serve(ctx, runtime, sandbox.Options{
			Directory: *dir, ReadOnly: *readOnly, System: system, Mounts: sdkMounts(volumes),
			Engine: *engine, MemoryMiB: bytes >> 20,
			AllowEgress: *egress, Publish: *publish,
		}, *desktop, version, stdin, stdout, stderr); err != nil {
			return 1, err
		}
		return 0, nil
	})
	return cmd
}
