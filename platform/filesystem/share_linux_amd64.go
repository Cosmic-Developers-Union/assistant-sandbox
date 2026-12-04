// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package filesystem

import (
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"strings"
	"syscall"
	"time"

	"github.com/hugelgupf/p9/fsimpl/templatefs"
	"github.com/hugelgupf/p9/p9"
	"golang.org/x/sys/unix"
)

// Share9P serves the caller-authorized directory over an existing connection.
func Share9P(root *os.Root, channel io.ReadWriteCloser, readOnly bool) error {
	server := p9.NewServer(share9P{root: root, readOnly: readOnly})
	// Keep stream reads on Go's normal descriptor path, which handles
	// partial reads from the guest.
	return server.Handle(struct{ io.ReadCloser }{channel}, channel)
}

type share9P struct {
	root     *os.Root
	readOnly bool
}

func (share share9P) Attach() (p9.File, error) {
	return &shareFile{share: share, name: "."}, nil
}

type shareFile struct {
	p9.DefaultWalkGetAttr
	templatefs.NoopFile

	share share9P
	name  string
	file  *os.File
}

func (fid *shareFile) StatFS() (p9.FSStat, error) {
	// Report the filesystem backing this export using its pinned root.
	root, err := fid.share.root.OpenFile(".", unix.O_PATH, 0)
	if err != nil {
		return p9.FSStat{}, err
	}
	defer func() { _ = root.Close() }()

	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(root.Fd()), &stat); err != nil {
		return p9.FSStat{}, err
	}
	blockSize := stat.Frsize
	if blockSize <= 0 {
		blockSize = stat.Bsize
	}
	return p9.FSStat{
		Type:            uint32(stat.Type), //nolint:gosec // The filesystem magic is a 32-bit value.
		BlockSize:       uint32(blockSize), //nolint:gosec // Linux filesystem block sizes fit in 32 bits.
		Blocks:          stat.Blocks,
		BlocksFree:      stat.Bfree,
		BlocksAvailable: stat.Bavail,
		Files:           stat.Files,
		FilesFree:       stat.Ffree,
		FSID:            uint64(uint32(stat.Fsid.Val[0])) | uint64(uint32(stat.Fsid.Val[1]))<<32, //nolint:gosec // Preserve the opaque 32-bit words.
		NameLength:      uint32(stat.Namelen),                                                    //nolint:gosec // Linux filename limits fit in 32 bits.
	}, nil
}

func shareName(directory, name string) (string, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return "", syscall.EINVAL
	}
	return path.Join(directory, name), nil
}

func shareQID(info os.FileInfo) p9.QID {
	stat := info.Sys().(*syscall.Stat_t)
	return p9.QID{Type: p9.ModeFromOS(info.Mode()).QIDType(), Path: stat.Ino ^ (stat.Dev << 32)}
}

func (fid *shareFile) Walk(names []string) ([]p9.QID, p9.File, error) {
	name := fid.name
	var qids []p9.QID
	for _, step := range names {
		next, err := shareName(name, step)
		if err != nil {
			return nil, nil, err
		}
		info, err := fid.share.root.Lstat(next)
		if err != nil {
			return nil, nil, err
		}
		name = next
		qids = append(qids, shareQID(info))
	}
	return qids, &shareFile{share: fid.share, name: name}, nil
}

func (fid *shareFile) GetAttr(mask p9.AttrMask) (p9.QID, p9.AttrMask, p9.Attr, error) {
	var info os.FileInfo
	var err error
	if fid.file == nil {
		info, err = fid.share.root.Lstat(fid.name)
	} else {
		info, err = fid.file.Stat()
	}
	if err != nil {
		return p9.QID{}, p9.AttrMask{}, p9.Attr{}, err
	}
	stat := info.Sys().(*syscall.Stat_t)
	result := p9.Attr{
		Mode: p9.ModeFromOS(info.Mode()), Size: uint64(max(0, stat.Size)), NLink: p9.NLink(stat.Nlink),
		BlockSize: uint64(max(0, stat.Blksize)), Blocks: uint64(max(0, stat.Blocks)),
		MTimeSeconds: uint64(max(0, stat.Mtim.Sec)), MTimeNanoSeconds: uint64(max(0, stat.Mtim.Nsec)),
		ATimeSeconds: uint64(max(0, stat.Atim.Sec)), ATimeNanoSeconds: uint64(max(0, stat.Atim.Nsec)),
		CTimeSeconds: uint64(max(0, stat.Ctim.Sec)), CTimeNanoSeconds: uint64(max(0, stat.Ctim.Nsec)),
	}
	mask.BTime, mask.Gen, mask.DataVersion = false, false, false
	return shareQID(info), mask, result, nil
}

func (fid *shareFile) Open(flags p9.OpenFlags) (p9.QID, uint32, error) {
	if fid.share.readOnly && flags.Mode() != p9.ReadOnly {
		return p9.QID{}, 0, syscall.EROFS
	}
	file, err := fid.openRegular(flags.OSFlags())
	if err != nil {
		return p9.QID{}, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return p9.QID{}, 0, err
	}
	fid.file = file
	return shareQID(info), 0, nil
}

func (fid *shareFile) openRegular(flags int) (*os.File, error) {
	pinned, err := fid.pinRegular()
	if err != nil {
		return nil, err
	}
	defer func() { _ = pinned.Close() }()
	return os.OpenFile(shareHandlePath(pinned), flags, 0) //nolint:gosec // Reopen the checked, directory-confined handle.
}

func (fid *shareFile) pinRegular() (*os.File, error) {
	pinned, err := fid.share.root.OpenFile(fid.name, unix.O_PATH|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := pinned.Stat()
	if err != nil {
		_ = pinned.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		_ = pinned.Close()
		return nil, syscall.EPERM
	}
	return pinned, nil
}

func shareHandlePath(file *os.File) string { return fmt.Sprintf("/proc/self/fd/%d", file.Fd()) }

func (fid *shareFile) Close() error {
	if fid.file == nil {
		return nil
	}
	return fid.file.Close()
}

func (fid *shareFile) ReadAt(data []byte, offset int64) (int, error) {
	if fid.file == nil {
		return 0, syscall.EBADF
	}
	return fid.file.ReadAt(data, offset)
}

func (fid *shareFile) WriteAt(data []byte, offset int64) (int, error) {
	if fid.share.readOnly {
		return 0, syscall.EROFS
	}
	if fid.file == nil {
		return 0, syscall.EBADF
	}
	return fid.file.WriteAt(data, offset)
}

func (fid *shareFile) FSync() error {
	if fid.file == nil {
		return syscall.EBADF
	}
	return fid.file.Sync()
}

func (fid *shareFile) Readlink() (string, error) { return fid.share.root.Readlink(fid.name) }

func (fid *shareFile) Readdir(offset uint64, count uint32) (p9.Dirents, error) {
	dir, err := fid.openRegular(os.O_RDONLY | unix.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	if offset >= uint64(len(entries)) {
		return nil, nil
	}
	entries = entries[offset:min(uint64(len(entries)), offset+uint64(count)/24+1)]
	result := make(p9.Dirents, 0, len(entries))
	for index, entry := range entries {
		info, err := fid.share.root.Lstat(path.Join(fid.name, entry.Name()))
		if err != nil {
			continue
		}
		qid := shareQID(info)
		result = append(result, p9.Dirent{QID: qid, Type: qid.Type, Offset: offset + uint64(index) + 1, Name: entry.Name()})
	}
	return result, nil
}

func (fid *shareFile) Create(name string, flags p9.OpenFlags, mode p9.FileMode, _ p9.UID, _ p9.GID) (p9.File, p9.QID, uint32, error) {
	if fid.share.readOnly {
		return nil, p9.QID{}, 0, syscall.EROFS
	}
	child, err := shareName(fid.name, name)
	if err != nil {
		return nil, p9.QID{}, 0, err
	}
	file, err := fid.share.root.OpenFile(child, flags.OSFlags()|os.O_CREATE|os.O_EXCL, mode.OSMode().Perm())
	if err != nil {
		return nil, p9.QID{}, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, p9.QID{}, 0, err
	}
	return &shareFile{share: fid.share, name: child, file: file}, shareQID(info), 0, nil
}

func (fid *shareFile) Mkdir(name string, mode p9.FileMode, _ p9.UID, _ p9.GID) (p9.QID, error) {
	if fid.share.readOnly {
		return p9.QID{}, syscall.EROFS
	}
	child, err := shareName(fid.name, name)
	if err != nil {
		return p9.QID{}, err
	}
	if err := fid.share.root.Mkdir(child, mode.OSMode().Perm()); err != nil {
		return p9.QID{}, err
	}
	info, err := fid.share.root.Lstat(child)
	if err != nil {
		return p9.QID{}, err
	}
	return shareQID(info), nil
}

func (fid *shareFile) UnlinkAt(name string, flags uint32) error {
	if fid.share.readOnly {
		return syscall.EROFS
	}
	child, err := shareName(fid.name, name)
	if err != nil {
		return err
	}
	info, err := fid.share.root.Lstat(child)
	if err != nil {
		return err
	}
	if info.IsDir() != (flags&unix.AT_REMOVEDIR != 0) {
		if info.IsDir() {
			return syscall.EISDIR
		}
		return syscall.ENOTDIR
	}
	return fid.share.root.Remove(child)
}

func (fid *shareFile) RenameAt(oldName string, destination p9.File, newName string) error {
	if fid.share.readOnly {
		return syscall.EROFS
	}
	target, ok := destination.(*shareFile)
	if !ok || target.share.root != fid.share.root {
		return syscall.EXDEV
	}
	oldPath, err := shareName(fid.name, oldName)
	if err != nil {
		return err
	}
	newPath, err := shareName(target.name, newName)
	if err != nil {
		return err
	}
	return fid.share.root.Rename(oldPath, newPath)
}

func (fid *shareFile) Renamed(directory p9.File, name string) {
	fid.name = path.Join(directory.(*shareFile).name, name)
}

func (fid *shareFile) SetAttr(mask p9.SetAttrMask, attr p9.SetAttr) error {
	if fid.share.readOnly {
		return syscall.EROFS
	}
	if mask.UID || mask.GID {
		return syscall.EPERM
	}
	if mask.Permissions {
		pinned, err := fid.pinRegular()
		if err != nil {
			return err
		}
		err = os.Chmod(shareHandlePath(pinned), attr.Permissions.OSMode().Perm())
		_ = pinned.Close()
		if err != nil {
			return err
		}
	}
	if mask.Size {
		if attr.Size > math.MaxInt64 {
			return syscall.EFBIG
		}
		file, err := fid.openRegular(os.O_WRONLY)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		if err := file.Truncate(int64(attr.Size)); err != nil {
			return err
		}
	}
	if mask.ATime || mask.MTime {
		file, err := fid.openRegular(os.O_RDONLY)
		if err != nil {
			return err
		}
		defer func() { _ = file.Close() }()
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if attr.ATimeSeconds > math.MaxInt64 || attr.MTimeSeconds > math.MaxInt64 ||
			attr.ATimeNanoSeconds >= 1_000_000_000 || attr.MTimeNanoSeconds >= 1_000_000_000 {
			return syscall.EOVERFLOW
		}
		stat := info.Sys().(*syscall.Stat_t)
		atime, mtime := time.Unix(stat.Atim.Sec, stat.Atim.Nsec), info.ModTime()
		if mask.ATime {
			atime = time.Now()
			if mask.ATimeNotSystemTime {
				atime = time.Unix(int64(attr.ATimeSeconds), int64(attr.ATimeNanoSeconds))
			}
		}
		if mask.MTime {
			mtime = time.Now()
			if mask.MTimeNotSystemTime {
				mtime = time.Unix(int64(attr.MTimeSeconds), int64(attr.MTimeNanoSeconds))
			}
		}
		times := []unix.Timespec{{Sec: atime.Unix(), Nsec: int64(atime.Nanosecond())}, {Sec: mtime.Unix(), Nsec: int64(mtime.Nanosecond())}}
		return unix.UtimesNanoAt(int(file.Fd()), "", times, unix.AT_EMPTY_PATH)
	}
	return nil
}

func (fid *shareFile) Symlink(target, name string, _ p9.UID, _ p9.GID) (p9.QID, error) {
	if fid.share.readOnly {
		return p9.QID{}, syscall.EROFS
	}
	child, err := shareName(fid.name, name)
	if err != nil {
		return p9.QID{}, err
	}
	if err := fid.share.root.Symlink(target, child); err != nil {
		return p9.QID{}, err
	}
	info, err := fid.share.root.Lstat(child)
	if err != nil {
		return p9.QID{}, err
	}
	return shareQID(info), nil
}

func (fid *shareFile) Link(existing p9.File, name string) error {
	if fid.share.readOnly {
		return syscall.EROFS
	}
	target, ok := existing.(*shareFile)
	if !ok || target.share.root != fid.share.root {
		return syscall.EXDEV
	}
	child, err := shareName(fid.name, name)
	if err != nil {
		return err
	}
	return fid.share.root.Link(target.name, child)
}
