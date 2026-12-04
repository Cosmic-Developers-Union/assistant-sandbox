// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package instance

func registeredNativeFactory() BackendFactory { return nativeBackendFactory{} }
