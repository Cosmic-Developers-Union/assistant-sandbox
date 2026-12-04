// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package hostroot

import (
	"embed"
	"fmt"
	"io"
	"io/fs"
)

func embeddedParts(assets embed.FS, pattern string) (io.Reader, error) {
	names, err := fs.Glob(assets, pattern)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("missing image parts for %s", pattern)
	}
	readers := make([]io.Reader, 0, len(names))
	for _, name := range names {
		part, err := assets.Open(name)
		if err != nil {
			return nil, err
		}
		readers = append(readers, part)
	}
	return io.MultiReader(readers...), nil
}
