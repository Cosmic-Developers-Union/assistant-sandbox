// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package guest

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/shell"
)

func TestBootUsesExplicitWorkspaceAndReapsShell(t *testing.T) {
	dir := t.TempDir()
	var output bytes.Buffer
	kernel, parent, err := New(dir, []string{"VALUE=显式"}, strings.NewReader(""), &output, &output)
	if err != nil {
		t.Fatal(err)
	}
	if err := shell.Run(t.Context(), kernel, parent, `bash -c 'printf "%s" "$VALUE"'`, dir, []string{"VALUE=显式"}, strings.NewReader(""), &output, &output); err != nil {
		t.Fatal(err, output.String())
	}
	if output.String() != "显式" || len(kernel.Processes()) != 1 {
		t.Fatal(output.String(), kernel.Processes())
	}
	if _, _, err := New(filepath.Join(dir, "missing"), nil, nil, nil, nil); err == nil {
		t.Fatal("接受不存在的工作区")
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := New(file, nil, nil, nil, nil); err == nil {
		t.Fatal("接受文件作为工作区")
	}
}
