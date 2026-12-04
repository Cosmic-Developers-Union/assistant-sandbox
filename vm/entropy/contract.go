// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package entropy

import "context"

type Source interface {
	Read(context.Context, []byte) (int, error)
}
