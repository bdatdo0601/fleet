package paths

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
)

// LookupUIDGID returns numeric uid/gid for username.
func LookupUIDGID(username string) (int, int, error) {
	u, err := user.Lookup(username)
	if err != nil {
		return 0, 0, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.Atoi(u.Gid)
	if err != nil {
		return 0, 0, err
	}
	return uid, gid, nil
}

// EnsureDir creates dir and any missing parents, setting mode and optional ownership on newly created directories.
func EnsureDir(dir string, mode os.FileMode, uid, gid *int) error {
	if mode == 0 {
		mode = 0o755
	}
	var missing []string
	for cur := dir; ; cur = filepath.Dir(cur) {
		if _, err := os.Stat(cur); err == nil {
			break
		}
		missing = append(missing, cur)
		if filepath.Dir(cur) == cur {
			break
		}
	}
	if err := os.MkdirAll(dir, mode); err != nil {
		return err
	}
	isRoot := os.Geteuid() == 0
	for _, d := range slices.Backward(missing) {
		fi, lErr := os.Lstat(d)
		if lErr != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		_ = os.Chmod(d, mode)
		if isRoot && uid != nil && gid != nil {
			_ = os.Chown(d, *uid, *gid)
		}
	}
	return nil
}

func ensureOpenFilePerms(f *os.File, mode os.FileMode, uid, gid *int) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Mode().Perm() != mode.Perm() {
		if err := f.Chmod(mode); err != nil {
			return err
		}
	}
	if os.Geteuid() == 0 && uid != nil && gid != nil {
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != *uid || int(st.Gid) != *gid {
			if err := f.Chown(*uid, *gid); err != nil {
				return err
			}
		}
	}
	return nil
}

// WriteFileAtomic atomically writes data to path with mode and optional uid/gid ownership.
// Returns (false, nil) if path already has identical content (still verifying/repairing mode and ownership).
func WriteFileAtomic(path string, data []byte, mode os.FileMode, uid, gid *int) (bool, error) {
	if mode == 0 {
		mode = 0o644
	}
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("refusing to overwrite symlink %s", path)
	}
	if f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0); err == nil {
		existing, rErr := io.ReadAll(f)
		if rErr == nil && bytes.Equal(existing, data) {
			pErr := ensureOpenFilePerms(f, mode, uid, gid)
			_ = f.Close()
			if pErr != nil {
				return false, pErr
			}
			return false, nil
		}
		_ = f.Close()
	}
	dir := filepath.Dir(path)
	if err := EnsureDir(dir, 0o755, uid, gid); err != nil {
		return false, err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return false, err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return false, err
	}
	if os.Geteuid() == 0 && uid != nil && gid != nil {
		if err := f.Chown(*uid, *gid); err != nil {
			_ = f.Close()
			return false, err
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return false, err
	}
	cleanup = false
	return true, nil
}
