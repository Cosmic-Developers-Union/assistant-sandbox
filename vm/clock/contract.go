// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package clock

import "context"

type Source interface {
	Wall(context.Context) (int64, error)
	Monotonic(context.Context) (uint64, error)
	Sleep(context.Context, uint64) error
}
