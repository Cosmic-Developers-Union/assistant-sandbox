// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

//go:build linux && amd64

package instance

import (
	"slices"
	"strings"
	"testing"
)

func TestNativeCgroupLocations(t *testing.T) {
	const hierarchy = `0::/user.slice/app.scope`
	const conventional = `42 25 0:37 / /sys/fs/cgroup ro,nosuid,nodev - cgroup2 cgroup rw`
	const delegated = `43 25 0:37 /user.slice /run/delegated\040cgroups rw,nosuid,nodev - cgroup2 cgroup rw`
	const otherSubtree = `44 25 0:37 /user.slice2 /run/other rw - cgroup2 cgroup rw`

	for _, test := range []struct {
		name, cgroup, mounts, wantErr string
		want                          []nativeCgroupLocation
	}{
		{
			name:   "writable bind mount beside read-only conventional mount",
			cgroup: hierarchy, mounts: conventional + "\n" + delegated + "\n" + otherSubtree,
			want: []nativeCgroupLocation{{current: "/run/delegated cgroups/app.scope", mountpoint: "/run/delegated cgroups"}},
		},
		{
			name:   "current cgroup is the mount root",
			cgroup: "0::/user.slice", mounts: delegated,
			want: []nativeCgroupLocation{{current: "/run/delegated cgroups", mountpoint: "/run/delegated cgroups"}},
		},
		{
			name:   "read-only mount",
			cgroup: hierarchy, mounts: conventional,
			wantErr: "cgroup v2 mount /sys/fs/cgroup is read-only",
		},
		{
			name:   "unrelated subtree",
			cgroup: hierarchy, mounts: otherSubtree,
			wantErr: "no visible cgroup v2 mount covers the current cgroup",
		},
		{
			name:   "current cgroup outside namespace",
			cgroup: "0::/../app.scope", mounts: delegated,
			wantErr: "current cgroup v2 path is unavailable",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			locations, err := nativeCgroupLocations(test.cgroup, test.mounts)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error=%v want %q", err, test.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(locations, test.want) {
				t.Fatalf("locations=%v error=%v want %v", locations, err, test.want)
			}
		})
	}
}
