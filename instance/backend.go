// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package instance

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"
)

// Backend 标识 VM 执行后端。零值表示自动选择。
type Backend string

const (
	BackendAuto        Backend = ""
	BackendNativeAMD64 Backend = "linux/amd64"
)

var (
	// ErrNativeArchitecture 表示原生后端只能在 linux/amd64 宿主使用。
	ErrNativeArchitecture = errors.New("native backend requires linux/amd64")
	// ErrNativeCapability 表示缺少 namespace、seccomp 或 cgroup 委派能力。
	ErrNativeCapability = errors.New("native backend capability unavailable")
	// ErrBackendUnavailable 表示请求的后端尚未注册或镜像不可用。
	ErrBackendUnavailable = errors.New("requested backend unavailable")
	// ErrNativeWorkBudgetUnsupported 表示原生后端无法执行指令预算。
	ErrNativeWorkBudgetUnsupported = errors.New("native backend does not support instruction Work budgets")
	// ErrNativeResourceBudgetUnsupported signals unsupported per-session or per-process limits.
	ErrNativeResourceBudgetUnsupported = errors.New("native backend does not support the requested resource budgets")
	// ErrNativeStrictWXUnsupported signals that the native backend cannot enforce strict W^X.
	ErrNativeStrictWXUnsupported = errors.New("native backend does not support strict guest W^X")
)

// BackendInstance 是选择层需要的最小生命周期契约；具体后端可额外实现
// Filesystem、Connect 等公开能力。
type BackendInstance interface {
	Close(context.Context) error
}

// BackendFactory 创建一个后端实例。实现可以在返回 error 时同时返回已分配
// 的实例，选择层会调用 Close 完成回滚。
type BackendFactory interface {
	Backend() Backend
	New(context.Context, Options) (BackendInstance, error)
}

// BackendCapabilities 是原生后端的宿主能力快照。
type BackendCapabilities struct {
	GOOS            string
	GOARCH          string
	Namespaces      bool
	Seccomp         bool
	CgroupV2        bool
	CgroupDelegated bool
}

func (c BackendCapabilities) available() bool {
	return c.GOOS == "linux" && c.GOARCH == "amd64" &&
		c.Namespaces && c.Seccomp && c.CgroupV2 && c.CgroupDelegated
}

type backendProbe func(context.Context) (BackendCapabilities, error)

// Selection 保存实际选中的后端与其生命周期实例。
type Selection struct {
	Backend  Backend
	Instance BackendInstance
}

func (s *Selection) Close(ctx context.Context) error {
	if s == nil || s.Instance == nil {
		return nil
	}
	return s.Instance.Close(ctx)
}

// Open creates a Linux backend when it can meet the requested capabilities.
//
// Deprecated: Use the Rust runtime through github.com/Cosmic-Developers-Union/assistant-sandbox/sdk/go.
func Open(ctx context.Context, opts Options) (*Selection, error) {
	return selectBackend(ctx, opts, probeNativeBackend, backendEnvironment{runtime.GOOS, runtime.GOARCH}, registeredNativeFactory())
}

type backendEnvironment struct {
	goos   string
	goarch string
}

func selectBackend(
	ctx context.Context,
	opts Options,
	probe backendProbe,
	environment backendEnvironment,
	factory BackendFactory,
) (*Selection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.Backend != BackendAuto && opts.Backend != BackendNativeAMD64 {
		return nil, fmt.Errorf("unknown backend %q: %w", opts.Backend, ErrBackendUnavailable)
	}
	switch {
	case environment.goos != "linux" || environment.goarch != "amd64":
		return nil, ErrNativeArchitecture
	case factory == nil:
		return nil, ErrBackendUnavailable
	case !opts.AllowGuestRWX:
		return nil, ErrNativeStrictWXUnsupported
	}
	if err := checkNativeCapabilities(ctx, probe); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts.Backend = factory.Backend()
	instance, err := factory.New(ctx, opts)
	if err != nil {
		if instance != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			err = errors.Join(err, instance.Close(cleanupCtx))
		}
		return nil, err
	}
	if instance == nil {
		return nil, fmt.Errorf("%w: %s factory returned nil", ErrBackendUnavailable, opts.Backend)
	}
	return &Selection{Backend: opts.Backend, Instance: instance}, nil
}

func checkNativeCapabilities(ctx context.Context, probe backendProbe) error {
	capabilities, err := probe(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNativeCapability, err)
	}
	if !capabilities.available() {
		return fmt.Errorf("%w: %+v", ErrNativeCapability, capabilities)
	}
	return nil
}
