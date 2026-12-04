// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package language

import (
	"bytes"
	"io"
)

func newReader(data []byte) io.Reader { return bytes.NewReader(data) }
