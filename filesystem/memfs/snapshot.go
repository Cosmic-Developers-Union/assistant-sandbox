// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package memfs

import (
	"context"

	"github.com/Cosmic-Developers-Union/assistant-sandbox/vm/errno"
	vmfs "github.com/Cosmic-Developers-Union/assistant-sandbox/vm/fs"
)

type snapshot struct {
	root *inode
}

func (f *FS) Snapshot(ctx context.Context) (vmfs.Snapshotted, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.st.mu.Lock()
	defer f.st.mu.Unlock()
	root, err := cloneTree(ctx, f.st.root, make(map[*inode]*inode))
	if err != nil {
		return nil, err
	}
	return &snapshot{root: root}, nil
}

func (s *snapshot) Restore(ctx context.Context, target vmfs.System) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dst, ok := target.(*FS)
	if !ok {
		return errno.NotSupported
	}
	copied, err := cloneTree(ctx, s.root, make(map[*inode]*inode))
	if err != nil {
		return err
	}
	dst.st.mu.Lock()
	defer dst.st.mu.Unlock()

	stale := map[*inode]struct{}{}
	for node := range dst.st.live {
		if node.opened == 0 {
			node.releaseContent()
			continue
		}
		node.nlink = 0
		stale[node] = struct{}{}
	}
	dst.st.root = copied
	copied.parent = copied
	fixParents(copied)
	dst.st.live = liveSet(copied)
	for node := range stale {
		dst.st.live[node] = struct{}{}
	}
	dst.st.nodes = uint64(len(dst.st.live))
	for node := range dst.st.live {
		dst.st.nextID = max(dst.st.nextID, node.id)
	}
	return nil
}

func cloneTree(ctx context.Context, node *inode, seen map[*inode]*inode) (*inode, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if previous := seen[node]; previous != nil {
		return previous, nil
	}
	copied := *node
	seen[node] = &copied
	copied.opened = 0
	copied.storage = nil
	copied.storageSize = 0
	if node.children != nil {
		children := make(map[string]*inode, len(node.children))
		for name, child := range node.children {
			cloned, err := cloneTree(ctx, child, seen)
			if err != nil {
				return nil, err
			}
			children[name] = cloned
		}
		copied.children = children
	}
	if size := node.size(); size > 0 {
		copied.data = make([]byte, size)
		if _, err := node.readContent(copied.data, 0); err != nil {
			return nil, err
		}
	}
	return &copied, nil
}

func fixParents(node *inode) {
	for name, child := range node.children {
		child.parent = node
		child.name = name
		fixParents(child)
	}
}
