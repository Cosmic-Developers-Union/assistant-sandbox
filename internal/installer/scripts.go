// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package installer provides the standalone scripts shipped in official releases.
package installer

import _ "embed"

//go:embed install.sh
var Linux string

//go:embed install-windows.ps1
var Windows string
