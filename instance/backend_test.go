// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package instance

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"
)

type stubBackendInstance struct {
	closes   int
	closeErr error
}

func (s *stubBackendInstance) Close(context.Context) error {
	s.closes++
	return s.closeErr
}

type stubBackendFactory struct {
	kind     Backend
	instance BackendInstance
	err      error
	calls    int
	options  Options
}

func (s *stubBackendFactory) Backend() Backend { return s.kind }

func (s *stubBackendFactory) New(_ context.Context, opts Options) (BackendInstance, error) {
	s.calls++
	s.options = opts
	return s.instance, s.err
}

func TestBackendSelectionTable(t *testing.T) {
	full := BackendCapabilities{
		GOOS: "linux", GOARCH: "amd64",
		Namespaces: true, Seccomp: true, CgroupV2: true, CgroupDelegated: true,
	}
	missingCgroup := full
	missingCgroup.CgroupDelegated = false
	tests := []struct {
		name          string
		requested     Backend
		environment   backendEnvironment
		capabilities  BackendCapabilities
		probeErr      error
		strictWX      bool
		nativeFactory bool
		want          Backend
		wantErr       error
		wantProbe     bool
	}{
		{
			name: "amd64 auto with capabilities", requested: BackendAuto,
			environment: backendEnvironment{"linux", "amd64"}, capabilities: full,
			nativeFactory: true, want: BackendNativeAMD64, wantProbe: true,
		},
		{
			name: "amd64 auto without cgroup delegation", requested: BackendAuto,
			environment: backendEnvironment{"linux", "amd64"}, capabilities: missingCgroup,
			nativeFactory: true, wantProbe: true, wantErr: ErrNativeCapability,
		},
		{
			name: "amd64 auto probe error", requested: BackendAuto,
			environment: backendEnvironment{"linux", "amd64"}, capabilities: full,
			probeErr: errors.New("probe failed"), nativeFactory: true,
			wantProbe: true, wantErr: ErrNativeCapability,
		},
		{
			name: "other architecture auto", requested: BackendAuto,
			environment:   backendEnvironment{"linux", "arm64"},
			nativeFactory: true, wantErr: ErrNativeArchitecture,
		},

		{
			name: "explicit native missing capability", requested: BackendNativeAMD64,
			environment: backendEnvironment{"linux", "amd64"}, capabilities: missingCgroup,
			nativeFactory: true, wantErr: ErrNativeCapability, wantProbe: true,
		},
		{
			name: "explicit native other architecture", requested: BackendNativeAMD64,
			environment:   backendEnvironment{"linux", "arm64"},
			nativeFactory: true, wantErr: ErrNativeArchitecture,
		},
		{
			name: "explicit native unregistered", requested: BackendNativeAMD64,
			environment: backendEnvironment{"linux", "amd64"}, capabilities: full,
			wantErr: ErrBackendUnavailable,
		},
		{
			name: "amd64 auto unregistered", requested: BackendAuto,
			environment: backendEnvironment{"linux", "amd64"},
			wantErr:     ErrBackendUnavailable,
		},
		{
			name: "strict W^X auto", requested: BackendAuto, strictWX: true,
			environment: backendEnvironment{"linux", "amd64"}, capabilities: full,
			nativeFactory: true, wantErr: ErrNativeStrictWXUnsupported,
		},
		{
			name: "strict W^X explicit native", requested: BackendNativeAMD64, strictWX: true,
			environment: backendEnvironment{"linux", "amd64"}, capabilities: full,
			nativeFactory: true, wantErr: ErrNativeStrictWXUnsupported,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			native := &stubBackendFactory{kind: BackendNativeAMD64, instance: new(stubBackendInstance)}
			var factory BackendFactory
			if test.nativeFactory {
				factory = native
			}
			probeCalls := 0
			probe := func(context.Context) (BackendCapabilities, error) {
				probeCalls++
				return test.capabilities, test.probeErr
			}
			selection, err := selectBackend(t.Context(), Options{
				Backend: test.requested, AllowGuestRWX: !test.strictWX,
			}, probe, test.environment, factory)
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("error=%v want %v", err, test.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			} else if selection.Backend != test.want {
				t.Fatalf("backend=%s want %s", selection.Backend, test.want)

			}
			if (probeCalls > 0) != test.wantProbe {
				t.Fatalf("probe calls=%d want=%t", probeCalls, test.wantProbe)
			}
			if test.want == BackendNativeAMD64 && native.options.Backend != BackendNativeAMD64 {
				t.Fatalf("factory backend=%q", native.options.Backend)
			}
		})
	}
}

func TestBackendCreationFailureClosesPartialInstance(t *testing.T) {
	createErr := errors.New("create failed")
	partial := new(stubBackendInstance)
	factory := &stubBackendFactory{kind: BackendNativeAMD64, instance: partial, err: createErr}
	_, err := selectBackend(t.Context(), Options{Backend: BackendNativeAMD64, AllowGuestRWX: true},
		func(context.Context) (BackendCapabilities, error) {
			return BackendCapabilities{GOOS: "linux", GOARCH: "amd64", Namespaces: true, Seccomp: true, CgroupV2: true, CgroupDelegated: true}, nil
		}, backendEnvironment{"linux", "amd64"}, factory)
	if !errors.Is(err, createErr) {
		t.Fatalf("error=%v want create error", err)
	}
	if partial.closes != 1 {
		t.Fatalf("partial instance closes=%d want 1", partial.closes)
	}
}

func TestNativeBackendProbe(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("native probe requires linux/amd64")
	}
	capabilities, err := probeNativeBackend(t.Context())
	if err != nil {
		if os.Getenv("ASSISTANT_REQUIRE_NATIVE") == "1" {
			t.Fatalf("required native capabilities unavailable: %v", err)
		}
		// CI 或受限宿主可以缺少能力；选择层会把它转换为具名错误。
		t.Logf("native capabilities unavailable: %v", err)
		return
	}
	if !capabilities.available() {
		t.Fatalf("successful probe returned unavailable capabilities: %+v", capabilities)
	}
}

func TestOpenRejectsRetiredBackend(t *testing.T) {
	if _, err := Open(t.Context(), Options{Backend: "riscv64"}); !errors.Is(err, ErrBackendUnavailable) {
		t.Fatalf("error=%v, want unavailable backend", err)
	}
}
