// Package devroot installs the embedded development rootfs assets used by
// the CLI: CPython, Node.js, npm, TinyCC and their runtime dependencies.
package devroot

import (
	"archive/tar"
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	stdfs "io/fs"
	"path"
	"runtime"
	"strings"
	"sync"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	vmfs "github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fs"
	"github.com/klauspost/compress/zstd"
)

const maxArchiveFileBytes = 128 << 20

//go:embed assets/*
var assets embed.FS

func asset(name string) ([]byte, error) {
	return assets.ReadFile("assets/" + name)
}

// Install 展开开发工具到客体根文件系统。重复调用可覆盖文件，但已存在
// 的符号链接和硬链接不会被替换。
func Install(ctx context.Context, system vmfs.System) error {
	if system == nil {
		return errno.Invalid
	}
	for _, dir := range []string{
		"/usr/bin", "/usr/include", "/usr/lib/python3.12",
		"/usr/lib/python3.12/site-packages", "/usr/lib/node_modules",
	} {
		if err := mkdirAll(ctx, system, dir); err != nil {
			return err
		}
	}
	pythonAPK, err := asset("python3-3.12.16-r0.tar.zst")
	if err != nil {
		return err
	}
	if err := extract(ctx, system, pythonAPK, "/", pythonAPKEntry); err != nil {
		return fmt.Errorf("安装 CPython: %w", err)
	}
	items := []struct {
		name      string
		dest      string
		onlyFiles bool
	}{
		{"python312-libs.tar.zst", "/", false},
		{"python312-pyc.tar.zst", "/usr/lib/python3.12", true},
		{"python312-dev-headers.tar.zst", "/", false},
		{"node22-runtime.tar.zst", "/", false},
		{"npm-11.6.4.tar.zst", "/", false},
		{"tcc-riscv64-toolchain.tar.zst", "/", false},
		{"git-2.56.1-runtime.tar.zst", "/", false},
		{"apk-tools-3.0.10-runtime.tar.zst", "/", false},
	}
	workers := min(runtime.GOMAXPROCS(0), len(items))
	semaphore := make(chan struct{}, workers)
	var (
		wait     sync.WaitGroup
		errorMu  sync.Mutex
		firstErr error
	)
	for _, item := range items {
		wait.Go(func() {
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			data, err := asset(item.name)
			if err == nil {
				err = extract(ctx, system, data, item.dest, func(name string) bool {
					return !item.onlyFiles || !strings.HasSuffix(name, "/")
				})
			}
			if err != nil {
				errorMu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("安装 %s: %w", item.name, err)
				}
				errorMu.Unlock()
			}
		})
	}
	wait.Wait()
	if firstErr != nil {
		return firstErr
	}
	for _, link := range [][2]string{
		{"/usr/bin/python", "python3.12"},
		{"/usr/bin/python3", "python3.12"},
		{"/usr/bin/cc", "tcc"},
		{"/usr/bin/gcc", "tcc"},
		{"/usr/bin/env", "/bin/env"},
		{"/usr/bin/apk", "/sbin/apk"},
	} {
		if err := symlink(ctx, system, link[1], link[0]); err != nil {
			return err
		}
	}
	if _, err := system.Stat(ctx, "/usr/bin/node-bin"); err != nil {
		if !errors.Is(err, errno.NotFound) && !errors.Is(err, stdfs.ErrNotExist) {
			return err
		}
		if err := system.Rename(ctx, "/usr/bin/node", "/usr/bin/node-bin"); err != nil {
			return fmt.Errorf("移动 Node.js: %w", err)
		}
	}
	if err := writeFile(ctx, system, "/usr/bin/node",
		[]byte("#!/bin/sh\n"+
			"case \" $* \" in\n"+
			"  *\" --jitless \"*) NODE_NO_WARNINGS=1 exec /usr/bin/node-bin \"$@\" ;;\n"+
			"esac\n"+
			"if [ \"${ASSISTANT_SANDBOX_NODE_STANDARD:-0}\" = \"1\" ]; then\n"+
			"  if [ \"$#\" -eq 0 ]; then exec /usr/bin/node-bin --single-threaded; fi\n"+
			"  exec /usr/bin/node-bin \"$@\"\n"+
			"fi\n"+
			"NODE_NO_WARNINGS=1 exec /usr/bin/node-bin --jitless \"$@\"\n"), 0o755); err != nil {
		return err
	}
	for name, content := range map[string]string{
		"/lib/apk/db/installed": "",
		"/etc/apk/world":        "",
		"/etc/apk/repositories": "",
	} {
		if err := writeFile(ctx, system, name, []byte(content), 0o644); err != nil {
			return err
		}
	}
	// 后台 auto-maintenance 会在当前执行器里留下 detach 子进程并阻塞
	// commit；开发工作流显式关闭它，保留前台 gc/fsck 可用。
	if err := writeFile(ctx, system, "/etc/gitconfig",
		[]byte("[maintenance]\n\tauto = false\n[gc]\n\tauto = 0\n"), 0o644); err != nil {
		return err
	}
	// 当前 VM 的 vfork 兼容路径会让嵌套构建子进程异常退出；开发工具
	// 统一走已验证的 fork 路径。
	if err := writeFile(ctx, system, "/usr/lib/python3.12/sitecustomize.py",
		[]byte("import subprocess\nsubprocess._USE_VFORK = False\n"), 0o644); err != nil {
		return err
	}
	return nil
}

func pythonAPKEntry(name string) bool {
	return name == "usr/bin/python3.12" ||
		name == "usr/lib/libpython3.12.so.1.0" ||
		strings.HasPrefix(name, "usr/lib/python3.12/") ||
		strings.HasPrefix(name, "usr/include/python3.12/")
}

func extract(
	ctx context.Context,
	system vmfs.System,
	archive []byte,
	destination string,
	include func(string) bool,
) error {
	reader, err := zstd.NewReader(bytes.NewReader(archive))
	if err != nil {
		return err
	}
	defer reader.Close()
	files := tar.NewReader(reader)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(strings.TrimPrefix(header.Name, "./"))
		if name == "." || strings.HasPrefix(name, "../") || path.IsAbs(name) {
			continue
		}
		if include != nil && !include(name) {
			continue
		}
		target := path.Join(destination, name)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := mkdirAll(ctx, system, target); err != nil {
				return err
			}
		case tar.TypeReg:
			if header.Size > maxArchiveFileBytes {
				return fmt.Errorf("%s 超过单文件上限", target)
			}
			mode := header.FileInfo().Mode().Perm()
			if mode == 0 {
				mode = 0o644
			}
			// 大文件直接流入客体文件系统，避免 io.ReadAll 的整文件
			// 临时切片与 zstd 窗口叠加导致低内存 runner OOM。
			if err := writeFileFrom(ctx, system, target,
				io.LimitReader(files, header.Size), header.Size, mode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := symlink(ctx, system, header.Linkname, target); err != nil {
				return err
			}
		case tar.TypeLink:
			source := path.Join(destination, path.Clean(header.Linkname))
			if err := link(ctx, system, source, target); err != nil {
				return err
			}
		}
	}
}

func mkdirAll(ctx context.Context, system vmfs.System, name string) error {
	if info, err := system.Stat(ctx, name); err == nil {
		if info.IsDir() {
			return nil
		}
		return fmt.Errorf("%s 不是目录", name)
	}
	if parent := path.Dir(name); parent != name {
		if err := mkdirAll(ctx, system, parent); err != nil {
			return err
		}
	}
	if err := system.Mkdir(ctx, name, 0o755); err != nil {
		if info, statErr := system.Stat(ctx, name); statErr == nil && info.IsDir() {
			return nil
		}
		return err
	}
	return nil
}

func writeFile(ctx context.Context, system vmfs.System, name string, data []byte, mode stdfs.FileMode) error {
	return writeFileFrom(ctx, system, name, bytes.NewReader(data), int64(len(data)), mode)
}

func writeFileFrom(ctx context.Context, system vmfs.System, name string, source io.Reader, size int64, mode stdfs.FileMode) error {
	if err := mkdirAll(ctx, system, path.Dir(name)); err != nil {
		return err
	}
	file, err := system.Open(ctx, name, vmfs.Create|vmfs.Truncate|vmfs.ReadWrite, mode)
	if err != nil {
		return fmt.Errorf("写入 %s: %w", name, err)
	}
	// Size is known from the embedded asset. Allocate the destination once
	// so copying a large ELF in chunks does not grow and copy memfs repeatedly.
	if truncater, ok := file.(interface{ Truncate(int64) error }); ok && size > 0 {
		if err := truncater.Truncate(size); err != nil && !errors.Is(err, errno.NotSupported) {
			_ = file.Close()
			return fmt.Errorf("分配 %s: %w", name, err)
		}
	}
	written, err := io.Copy(file, source)
	if err != nil || written != size {
		_ = file.Close()
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return fmt.Errorf("写入 %s: %w", name, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("关闭 %s: %w", name, err)
	}
	return nil
}

func symlink(ctx context.Context, system vmfs.System, target, name string) error {
	if err := mkdirAll(ctx, system, path.Dir(name)); err != nil {
		return err
	}
	if _, err := system.Lstat(ctx, name); err == nil {
		return nil
	}
	if err := system.Symlink(ctx, target, name); err != nil && !errors.Is(err, errno.Exist) {
		return fmt.Errorf("建立 %s: %w", name, err)
	}
	return nil
}

func link(ctx context.Context, system vmfs.System, source, target string) error {
	if err := mkdirAll(ctx, system, path.Dir(target)); err != nil {
		return err
	}
	if _, err := system.Lstat(ctx, target); err == nil {
		return nil
	}
	if err := system.Link(ctx, source, target); err != nil && !errors.Is(err, errno.Exist) {
		return fmt.Errorf("建立硬链接 %s -> %s: %w", target, source, err)
	}
	return nil
}
