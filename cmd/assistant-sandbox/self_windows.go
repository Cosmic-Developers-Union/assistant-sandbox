// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func replaceStandalone(staged, executable string) error {
	backup := filepath.Join(filepath.Dir(executable), ".assistant-sandbox-previous.exe")
	if err := os.Remove(backup); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove previous CLI backup: %w", err)
	}
	// Windows permits moving the running image aside. Keep it until the next update
	// so a failed rename can be rolled back and the running file can close normally.
	if err := os.Rename(executable, backup); err != nil {
		return fmt.Errorf("move installed CLI aside: %w", err)
	}
	if err := os.Rename(staged, executable); err != nil {
		restoreErr := os.Rename(backup, executable)
		if restoreErr != nil {
			restoreErr = fmt.Errorf("could not restore the previous CLI from %s: %w", backup, restoreErr)
		}
		return errors.Join(fmt.Errorf("replace installed CLI: %w", err), restoreErr)
	}
	return nil
}
