package system

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const (
	// DefaultLogMaxBytes is the default file size threshold (10 MiB) that triggers log rotation.
	DefaultLogMaxBytes int64 = 10 << 20
	// DefaultLogBackups is the default number of compressed archive generations retained per log.
	DefaultLogBackups = 3
)

func copyCompressedLogTail(srcPath string, origInfo os.FileInfo, maxBytes int64) (string, error) {
	src, err := os.OpenFile(srcPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()

	srcInfo, err := src.Stat()
	if err != nil {
		return "", err
	}
	if !srcInfo.Mode().IsRegular() || !os.SameFile(origInfo, srcInfo) {
		return "", fmt.Errorf("refusing to rotate changed or non-regular file %s", srcPath)
	}
	if srcInfo.Size() > maxBytes {
		if _, err := src.Seek(srcInfo.Size()-maxBytes, io.SeekStart); err != nil {
			return "", err
		}
	}

	tmpFile, err := os.CreateTemp(filepath.Dir(srcPath), ".fleet-rotate-*.gz.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	gz := gzip.NewWriter(tmpFile)
	if _, err := io.Copy(gz, io.LimitReader(src, maxBytes)); err != nil {
		_ = gz.Close()
		_ = tmpFile.Close()
		return "", err
	}
	if err := gz.Close(); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	mode := origInfo.Mode().Perm()
	if mode == 0 {
		mode = 0o644
	}
	if err := tmpFile.Chmod(mode); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if IsRoot() {
		if st, ok := origInfo.Sys().(*syscall.Stat_t); ok {
			_ = tmpFile.Chown(int(st.Uid), int(st.Gid))
		}
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}
	cleanup = false
	return tmpName, nil
}

func shiftLogBackups(path string, backups int) error {
	for i := backups - 1; i >= 1; i-- {
		src := fmt.Sprintf("%s.%d.gz", path, i)
		dst := fmt.Sprintf("%s.%d.gz", path, i+1)
		if err := os.Rename(src, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func truncateRotatedLog(path string, origInfo os.FileInfo) error {
	dst, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()

	dstInfo, err := dst.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(origInfo, dstInfo) {
		return fmt.Errorf("refusing to truncate replaced file %s", path)
	}
	return dst.Truncate(0)
}

// RotateLogFile compresses the newest maxBytes tail of path into <path>.1.gz, shifts older
// backups up to backups generations, and truncates path in place so open O_APPEND descriptors
// (such as launchd StandardOutPath/StandardErrorPath) continue writing cleanly without restart.
func RotateLogFile(path string, maxBytes int64, backups int) (bool, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultLogMaxBytes
	}
	if backups <= 0 {
		backups = DefaultLogBackups
	}
	origInfo, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if !origInfo.Mode().IsRegular() {
		return false, fmt.Errorf("refusing to rotate non-regular file %s", path)
	}
	if origInfo.Size() < maxBytes {
		return false, nil
	}

	tmpName, err := copyCompressedLogTail(path, origInfo, maxBytes)
	if err != nil {
		return false, err
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()

	if err := shiftLogBackups(path, backups); err != nil {
		return false, err
	}
	if err := os.Rename(tmpName, path+".1.gz"); err != nil {
		return false, err
	}
	cleanupTmp = false

	if err := truncateRotatedLog(path, origInfo); err != nil {
		return false, err
	}
	return true, nil
}

// RotateLogFiles rotates each path in logPaths and returns the list of rotated paths plus any joined errors.
func RotateLogFiles(logPaths []string, maxBytes int64, backups int) ([]string, error) {
	var rotated []string
	var errs []error
	for _, p := range logPaths {
		if p == "" {
			continue
		}
		ok, err := RotateLogFile(p, maxBytes, backups)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
			continue
		}
		if ok {
			rotated = append(rotated, p)
		}
	}
	return rotated, errors.Join(errs...)
}
