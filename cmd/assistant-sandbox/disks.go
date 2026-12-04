// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package main

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

type diskMount struct {
	target string
	image  string
}

func parseDisks(arguments []string, sharedWork bool) (system string, mounts []diskMount, err error) {
	targets := map[string]bool{}
	for _, argument := range arguments {
		target, image, attached := strings.Cut(argument, "=")
		if argument == "" {
			return "", nil, errors.New("--disk requires an image path")
		}
		if !attached || !path.IsAbs(target) || target == "/" {
			if attached && target == "/" {
				argument = image
				if argument == "" {
					return "", nil, errors.New("--disk /=… requires a system image path")
				}
			}
			if system != "" {
				return "", nil, errors.New("only one --disk may specify the system image")
			}
			system = argument
			continue
		}
		if path.Clean(target) != target || image == "" {
			return "", nil, fmt.Errorf("invalid disk mount %q, expected /guest/mount=image.qcow2", argument)
		}
		if target == "/work" {
			target = guestWorkspace
		}
		for _, reserved := range []string{"/dev", "/proc", "/run", "/sys"} {
			if target == reserved || strings.HasPrefix(target, reserved+"/") {
				return "", nil, fmt.Errorf("disk mount %q would overlap a runtime filesystem", target)
			}
		}
		if target == guestHome {
			return "", nil, errors.New("a data disk cannot replace the guest home directory")
		}
		if target == guestWorkspace && sharedWork {
			return "", nil, errors.New("--dir and --disk both configure $HOME/workspace")
		}
		if targets[target] {
			return "", nil, fmt.Errorf("disk mount point %q is used more than once", target)
		}
		targets[target] = true
		mounts = append(mounts, diskMount{target: target, image: image})
	}
	slices.SortFunc(mounts, func(a, b diskMount) int { return strings.Compare(a.target, b.target) })
	return system, mounts, nil
}
