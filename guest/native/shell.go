// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

// Package native selects the guest shell exposed by the Linux CLI.
package native

import (
	"errors"
	"fmt"
)

// Shell 是 CLI 支持的原生客体 shell。
type Shell string

const (
	Bash Shell = "bash"
	Sh   Shell = "sh"
)

// Parse 解析原生 shell 名称。zsh 暂不提供客体资产。
func Parse(name string) (Shell, error) {
	switch Shell(name) {
	case Bash:
		return Bash, nil
	case Sh:
		return Sh, nil
	case "zsh":
		return "", errors.New("当前支持 Bash 和 POSIX sh")
	default:
		return "", fmt.Errorf("不支持的 shell %q(可用: bash, sh)", name)
	}
}

// Program 返回客体中的原生 shell 路径。
func (s Shell) Program() string {
	if s == Sh {
		return "/bin/sh"
	}
	return "/bin/bash"
}
