package files

import (
	"errors"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/pkg/sftp"
)

// ListRemote lists directory entries at dir on the session.
func ListRemote(session *Session, dir string, showHidden bool) ([]Entry, error) {
	dir, err := CleanRemote(dir)
	if err != nil {
		return nil, err
	}
	entries, err := session.client.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(entries))
	for _, info := range entries {
		name := info.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		full, err := JoinRemote(dir, name)
		if err != nil {
			continue
		}
		out = append(out, Entry{
			Name:    name,
			Path:    full,
			IsDir:   info.IsDir(),
			Size:    info.Size(),
			Mode:    info.Mode(),
			ModTime: info.ModTime(),
		})
	}
	sortEntries(out)
	return out, nil
}

// MkdirRemote creates a directory on the remote session.
func MkdirRemote(session *Session, path string) error {
	path, err := CleanRemote(path)
	if err != nil {
		return err
	}
	return session.client.Mkdir(path)
}

// RenameRemote renames a remote path.
func RenameRemote(session *Session, oldPath, newPath string) error {
	oldPath, err := CleanRemote(oldPath)
	if err != nil {
		return err
	}
	newPath, err = CleanRemote(newPath)
	if err != nil {
		return err
	}
	return session.client.Rename(oldPath, newPath)
}

// RemoveRemote removes a remote file or recursively removes a directory.
// Symlinks are removed as links and are never followed into their targets.
func RemoveRemote(session *Session, path string) error {
	path, err := CleanRemote(path)
	if err != nil {
		return err
	}
	info, err := session.client.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return session.client.Remove(path)
	}
	return removeRemoteDir(session.client, path)
}

func removeRemoteDir(client *sftp.Client, dir string) error {
	entries, err := client.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, info := range entries {
		child, err := JoinRemote(dir, info.Name())
		if err != nil {
			return err
		}
		childInfo, err := client.Lstat(child)
		if err != nil {
			return err
		}
		if childInfo.Mode()&os.ModeSymlink != 0 {
			if err := client.Remove(child); err != nil {
				return err
			}
			continue
		}
		if childInfo.IsDir() {
			if err := removeRemoteDir(client, child); err != nil {
				return err
			}
			continue
		}
		if err := client.Remove(child); err != nil {
			return err
		}
	}
	return client.RemoveDirectory(dir)
}

// StatRemote returns file info for a remote path (follows symlinks).
func StatRemote(session *Session, path string) (os.FileInfo, error) {
	path, err := CleanRemote(path)
	if err != nil {
		return nil, err
	}
	return session.client.Stat(path)
}

// LstatRemote returns file info for a remote path without following symlinks.
func LstatRemote(session *Session, path string) (os.FileInfo, error) {
	path, err := CleanRemote(path)
	if err != nil {
		return nil, err
	}
	return session.client.Lstat(path)
}

// ConnectionLost reports whether err means the SFTP transport is gone.
// Permission and missing-path errors are not connection loss.
func ConnectionLost(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, sftp.ErrSSHFxConnectionLost) ||
		errors.Is(err, sftp.ErrSSHFxNoConnection) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, syscall.ECONNRESET) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNABORTED) ||
		errors.Is(err, syscall.ETIMEDOUT) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "connection lost"),
		strings.Contains(lower, "connection reset"),
		strings.Contains(lower, "broken pipe"),
		strings.Contains(lower, "use of closed network connection"),
		strings.Contains(lower, "connection aborted"),
		strings.Contains(lower, "unexpected eof"),
		strings.Contains(lower, "no connection"),
		strings.Contains(lower, "i/o timeout"),
		strings.Contains(lower, "network is unreachable"),
		strings.Contains(lower, "no route to host"),
		strings.Contains(lower, "connection refused"):
		return true
	default:
		return false
	}
}

// resumeRemoteDir opens restore when it is still a directory.
// A missing path falls back to home. A dead transport is returned as an error.
func resumeRemoteDir(home, restore string, stat func(string) (os.FileInfo, error)) (string, bool, error) {
	if strings.TrimSpace(restore) == "" {
		return home, false, nil
	}
	cleaned, err := CleanRemote(restore)
	if err != nil {
		return home, true, nil
	}
	info, err := stat(cleaned)
	if err != nil {
		if ConnectionLost(err) {
			return "", false, err
		}
		return home, true, nil
	}
	if info == nil || !info.IsDir() {
		return home, true, nil
	}
	return cleaned, false, nil
}
