// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package bridge

import "context"

type Bridge interface {
	Call(context.Context, uint64, string, []byte) ([]byte, error)
}
