// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("ASSISTANT_SANDBOX_BUNDLE") == "" {
		// go test runs in the package directory. The test executable does not
		// have the bundle appended by make build.
		bundle, err := filepath.Abs("../../assistant-sandbox")
		if err == nil {
			err = os.Setenv("ASSISTANT_SANDBOX_BUNDLE", bundle)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}
