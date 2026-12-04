// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package shell

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
	"testing"
)

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type failedReader struct{}

func (failedReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestLoopProtocolFailuresAndTermination(t *testing.T) {
	for _, input := range []string{`{`, `{"ID":0,"Command":"true","OutputLimit":1}`, `{"ID":1,"Command":"true","OutputLimit":0}`, `{"ID":1,"Command":"true","OutputLimit":1048577}`, `{"ID":1,"Command":"true","OutputLimit":1,"extra":true}`} {
		if err := loop(t.Context(), strings.NewReader(input+"\n"), new(bytes.Buffer), t.TempDir(), nil); err == nil {
			t.Fatal(input)
		}
	}
	for _, command := range []string{"if", "echo denied &", "exit 7", "printf 'too much output'"} {
		request := map[string]any{"ID": 1, "Command": command, "OutputLimit": 4}
		data, _ := json.Marshal(request)
		var out bytes.Buffer
		if err := loop(t.Context(), strings.NewReader(string(data)+"\n"), &out, t.TempDir(), nil); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), `"Code":`) || !strings.Contains(out.String(), `"ID":1`) {
			t.Fatal(out.String())
		}
	}
	if err := loop(t.Context(), strings.NewReader(""), io.Discard, "/missing-directory", nil); err == nil {
		t.Fatal("无效目录")
	}
	if err := loop(t.Context(), failedReader{}, io.Discard, t.TempDir(), nil); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if err := loop(t.Context(), strings.NewReader("{\"ID\":1,\"Command\":\"true\",\"OutputLimit\":8}\n"), failedWriter{}, t.TempDir(), nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
