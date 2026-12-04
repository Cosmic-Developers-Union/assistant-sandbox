// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package bg

import (
	"context"
	"fmt"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/userland/commandio"
	"mvdan.cc/sh/v3/interp"
)

func Run(ctx context.Context, args []string) error {
	h := commandio.Context(ctx)
	flags := commandio.Flags(ctx, "bg")
	if err := commandio.Parse(flags, args); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(h.Stderr, "bg: 客体没有作业控制（shell 不启动后台任务）")
	return interp.ExitStatus(1)
}
