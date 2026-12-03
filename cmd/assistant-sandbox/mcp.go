package main

import (
	"context"
	"errors"
	"io"

	sandboxmcp "github.com/Cosmic-Developers-Union/assistant-sandbox/adapters/mcp"
	sandbox "github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go"
	"github.com/spf13/pflag"
)

func runMCP(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	flags := pflag.NewFlagSet("assistant-sandbox mcp", pflag.ContinueOnError)
	flags.SetOutput(stderr)
	dir := flags.String("dir", "", "Host workspace shared as /root/workspace")
	readOnly := flags.Bool("read-only", false, "Share the workspace read-only")
	disks := flags.StringArray("disk", nil, "QCOW2 system disk or /guest/mount=IMAGE")
	engine := flags.String("engine", "auto", "Guest engine: auto, uml, or qemu")
	memory := flags.String("memory", "4g", "Guest memory")
	desktop := flags.Bool("desktop", false, "Enable the MCP desktop tool")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return 0, nil
		}
		return 2, err
	}
	if flags.NArg() != 0 {
		return 2, errors.New("mcp does not accept positional arguments")
	}
	if *readOnly && *dir == "" {
		return 2, errors.New("--read-only requires --dir")
	}
	bytes, err := parseMemory(*memory)
	if err != nil {
		return 2, err
	}
	system, volumes, err := parseDisks(*disks, *dir != "")
	if err != nil {
		return 2, err
	}
	runtime, err := cliRuntime()
	if err != nil {
		return 1, err
	}
	if err := sandboxmcp.Serve(ctx, runtime, sandbox.Options{
		Directory: *dir, ReadOnly: *readOnly, System: system, Mounts: sdkMounts(volumes),
		Engine: *engine, MemoryMiB: bytes >> 20,
	}, *desktop, version, stdin, stdout, stderr); err != nil {
		return 1, err
	}
	return 0, nil
}
