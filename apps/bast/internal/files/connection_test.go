package files

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"
)

type statInfo struct{ dir bool }

func (s statInfo) Name() string       { return "name" }
func (s statInfo) Size() int64        { return 1 }
func (s statInfo) Mode() os.FileMode  { return 0o755 }
func (s statInfo) ModTime() time.Time { return time.Time{} }
func (s statInfo) IsDir() bool        { return s.dir }
func (s statInfo) Sys() any           { return nil }

func TestConnectionLost(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{name: "lost", err: sftp.ErrSSHFxConnectionLost, want: true},
		{name: "wrapped", err: fmt.Errorf("read dir: %w", sftp.ErrSSHFxConnectionLost), want: true},
		{name: "no connection", err: sftp.ErrSSHFxNoConnection, want: true},
		{name: "pipe eof", err: io.EOF, want: true},
		{name: "reset", err: syscall.ECONNRESET, want: true},
		{name: "reset text", err: errors.New("read: connection reset by peer"), want: true},
		{name: "broken pipe", err: errors.New("broken pipe"), want: true},
		{name: "denied", err: sftp.ErrSSHFxPermissionDenied, want: false},
		{name: "missing", err: sftp.ErrSSHFxNoSuchFile, want: false},
		{name: "sftp eof", err: sftp.ErrSSHFxEOF, want: false},
		{name: "permission text", err: errors.New("permission denied"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ConnectionLost(tc.err); got != tc.want {
				t.Fatalf("ConnectionLost(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestResumeRemoteDir(t *testing.T) {
	home := "/home/dev"
	stat := func(path string) (os.FileInfo, error) {
		switch path {
		case "/var/www":
			return statInfo{dir: true}, nil
		case "/var/file":
			return statInfo{dir: false}, nil
		case "/var/dead":
			return nil, sftp.ErrSSHFxConnectionLost
		default:
			return nil, os.ErrNotExist
		}
	}

	dir, fellBack, err := resumeRemoteDir(home, "/var/www", stat)
	if err != nil || fellBack || dir != "/var/www" {
		t.Fatalf("restore = %q fellBack=%v err=%v", dir, fellBack, err)
	}
	dir, fellBack, err = resumeRemoteDir(home, "/missing", stat)
	if err != nil || !fellBack || dir != home {
		t.Fatalf("missing = %q fellBack=%v err=%v", dir, fellBack, err)
	}
	dir, fellBack, err = resumeRemoteDir(home, "/var/file", stat)
	if err != nil || !fellBack || dir != home {
		t.Fatalf("file = %q fellBack=%v err=%v", dir, fellBack, err)
	}
	if _, _, err = resumeRemoteDir(home, "/var/dead", stat); !ConnectionLost(err) {
		t.Fatalf("dead transport err = %v", err)
	}
	dir, fellBack, err = resumeRemoteDir(home, "  ", stat)
	if err != nil || fellBack || dir != home {
		t.Fatalf("blank = %q fellBack=%v err=%v", dir, fellBack, err)
	}
}
