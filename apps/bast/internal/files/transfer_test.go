package files

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestResumePlan(t *testing.T) {
	skip, offset, trunc := resumePlan(10, 0, false)
	if skip || offset != 0 || !trunc {
		t.Fatalf("missing: skip=%v offset=%d trunc=%v", skip, offset, trunc)
	}
	skip, offset, trunc = resumePlan(10, 10, true)
	if !skip || offset != 0 || trunc {
		t.Fatalf("match: skip=%v offset=%d trunc=%v", skip, offset, trunc)
	}
	skip, offset, trunc = resumePlan(0, 0, true)
	if !skip {
		t.Fatal("empty match should skip")
	}
	skip, offset, trunc = resumePlan(10, 4, true)
	if skip || offset != 4 || trunc {
		t.Fatalf("resume: skip=%v offset=%d trunc=%v", skip, offset, trunc)
	}
	skip, offset, trunc = resumePlan(10, 12, true)
	if skip || offset != 0 || !trunc {
		t.Fatalf("rewrite: skip=%v offset=%d trunc=%v", skip, offset, trunc)
	}
}

func TestRetryableTransferErr(t *testing.T) {
	if retryableTransferErr(nil) || retryableTransferErr(context.Canceled) || retryableTransferErr(os.ErrPermission) || retryableTransferErr(os.ErrNotExist) || retryableTransferErr(syscall.ENOSPC) {
		t.Fatal("final errors were retryable")
	}
	if retryableTransferErr(errors.New("permission denied")) || retryableTransferErr(errors.New("no space left on device")) {
		t.Fatal("permission and disk-full text were retryable")
	}
	for _, err := range []error{errStalled, io.ErrUnexpectedEOF, io.ErrShortWrite, os.ErrDeadlineExceeded, context.DeadlineExceeded, errors.New("i/o timeout"), errors.New("temporary failure")} {
		if !retryableTransferErr(err) {
			t.Fatalf("%v should be retryable", err)
		}
	}
}

func TestTransferProgressBeforeWalkFinishes(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("bb"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var first Progress
	var saw bool
	var last Progress
	err := TransferAny(context.Background(), Endpoint{}, Endpoint{}, []string{src}, dstDir, false, func(p Progress) error {
		if !saw {
			saw = true
			first = p
			if _, statErr := os.Stat(filepath.Join(dstDir, "src", "sub", "b.txt")); !os.IsNotExist(statErr) {
				t.Fatalf("child existed on first progress: %v", statErr)
			}
		}
		last = p
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !saw {
		t.Fatal("expected progress")
	}
	if first.WalkDone {
		t.Fatal("first progress was after the walk finished")
	}
	if first.Total != 1 {
		t.Fatalf("first total = %d, want the root only", first.Total)
	}
	if !last.WalkDone {
		t.Fatal("last progress should know the walk finished")
	}
	if last.Done != last.Total || last.Total < 3 {
		t.Fatalf("last done=%d total=%d", last.Done, last.Total)
	}
	got, err := os.ReadFile(filepath.Join(dstDir, "src", "sub", "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "bb" {
		t.Fatalf("copied = %q", got)
	}
}

func TestTransferResumeSkipAndRewrite(t *testing.T) {
	root := t.TempDir()
	dstDir := filepath.Join(root, "dst")
	if err := os.Mkdir(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}

	shortSrc := filepath.Join(root, "short.bin")
	shortBody := []byte("abcdefghij")
	if err := os.WriteFile(shortSrc, shortBody, 0o644); err != nil {
		t.Fatal(err)
	}
	shortDst := filepath.Join(dstDir, "short.bin")
	if err := os.WriteFile(shortDst, shortBody[:4], 0o644); err != nil {
		t.Fatal(err)
	}

	matchSrc := filepath.Join(root, "match.bin")
	if err := os.WriteFile(matchSrc, []byte("same-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	matchDst := filepath.Join(dstDir, "match.bin")
	if err := os.WriteFile(matchDst, []byte("same-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(matchDst, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(matchDst, 0o644) })

	longSrc := filepath.Join(root, "long.bin")
	if err := os.WriteFile(longSrc, []byte("short"), 0o644); err != nil {
		t.Fatal(err)
	}
	longDst := filepath.Join(dstDir, "long.bin")
	if err := os.WriteFile(longDst, []byte("much-longer-than-source"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := TransferAny(context.Background(), Endpoint{}, Endpoint{}, []string{shortSrc, matchSrc, longSrc}, dstDir, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(shortDst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(shortBody) {
		t.Fatalf("resumed = %q", got)
	}
	got, err = os.ReadFile(matchDst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "same-bytes" {
		t.Fatalf("skipped = %q", got)
	}
	info, err := os.Stat(matchDst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o444 {
		t.Fatalf("skip rewrote mode %o", info.Mode().Perm())
	}
	got, err = os.ReadFile(longDst)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "short" {
		t.Fatalf("rewritten = %q", got)
	}
}

func TestTransferOneFailureDoesNotDropTheRest(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	dstDir := filepath.Join(root, "dst")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "good.txt"), []byte("good"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(src, "bad.txt")
	if err := os.WriteFile(bad, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bad, 0o644) })
	if f, err := os.Open(bad); err == nil {
		_ = f.Close()
		t.Skip("process can read a mode 000 file")
	}

	err := TransferAny(context.Background(), Endpoint{}, Endpoint{}, []string{src}, dstDir, true, nil)
	var failed *TransferFailures
	if !errors.As(err, &failed) || failed.Count() < 1 {
		t.Fatalf("err = %v, want a failure summary", err)
	}
	got, readErr := os.ReadFile(filepath.Join(dstDir, "src", "good.txt"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(got) != "good" {
		t.Fatalf("good = %q", got)
	}
	if _, statErr := os.Stat(filepath.Join(src, "good.txt")); statErr != nil {
		t.Fatalf("move removed the source after a failed child: %v", statErr)
	}
}

func TestTransferMoveRemovesSource(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "a.txt")
	dstDir := filepath.Join(root, "dst")
	if err := os.WriteFile(src, []byte("move-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := TransferAny(context.Background(), Endpoint{}, Endpoint{}, []string{src}, dstDir, true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatalf("source still present: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dstDir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "move-me" {
		t.Fatalf("moved = %q", got)
	}
}

func TestTransferRejectsSamePath(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "a.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := TransferAny(context.Background(), Endpoint{}, Endpoint{}, []string{file}, root, false, nil)
	if !errors.Is(err, errSamePath) {
		t.Fatalf("err = %v, want same path", err)
	}
	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Fatalf("file = %q", got)
	}

	dir := filepath.Join(root, "dir")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = TransferAny(context.Background(), Endpoint{}, Endpoint{}, []string{dir}, dir, false, nil)
	if !errors.Is(err, errSamePath) {
		t.Fatalf("dir err = %v, want same path", err)
	}
	got, err = os.ReadFile(filepath.Join(dir, "sub", "b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep" {
		t.Fatalf("nested = %q", got)
	}
}

func TestTransferPoolCapsAtFour(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src", "nested")
	dstDir := filepath.Join(root, "dst")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		name := string(rune('a' + i))
		if err := os.WriteFile(filepath.Join(src, name+".txt"), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	parent := filepath.Join(dstDir, "src", "nested")
	release := make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	defer letGo()

	var mu sync.Mutex
	inFlight := 0
	maxIn := 0
	var parentErr error
	entered := make(chan struct{}, 8)
	copyFlightHook = func(delta int) {
		if delta > 0 {
			if _, err := os.Stat(parent); err != nil {
				mu.Lock()
				if parentErr == nil {
					parentErr = err
				}
				mu.Unlock()
			}
			mu.Lock()
			inFlight++
			if inFlight > maxIn {
				maxIn = inFlight
			}
			mu.Unlock()
			entered <- struct{}{}
			<-release
			return
		}
		mu.Lock()
		inFlight--
		mu.Unlock()
	}
	defer func() { copyFlightHook = nil }()

	done := make(chan error, 1)
	go func() {
		done <- TransferAny(context.Background(), Endpoint{}, Endpoint{}, []string{filepath.Join(root, "src")}, dstDir, false, nil)
	}()
	for range transferWorkers {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for a worker")
		}
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	held := inFlight
	peak := maxIn
	miss := parentErr
	mu.Unlock()
	if miss != nil {
		t.Fatalf("parent missing while a file copy was in flight: %v", miss)
	}
	if held != transferWorkers || peak != transferWorkers {
		t.Fatalf("in flight=%d max=%d, want %d", held, peak, transferWorkers)
	}
	letGo()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("transfer did not finish")
	}
	mu.Lock()
	peak = maxIn
	mu.Unlock()
	if peak != transferWorkers {
		t.Fatalf("max in flight = %d, want %d", peak, transferWorkers)
	}
	for i := range 8 {
		name := string(rune('a' + i))
		if _, err := os.Stat(filepath.Join(parent, name+".txt")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTransferRetriesThenSucceeds(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "a.txt")
	dstDir := filepath.Join(root, "dst")
	if err := os.WriteFile(src, []byte("retry-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var calls int
	copyAttemptHook = func(attempt int) error {
		calls++
		if calls == 1 {
			if attempt != 1 {
				t.Errorf("first attempt = %d", attempt)
			}
			return errStalled
		}
		return nil
	}
	defer func() { copyAttemptHook = nil }()
	if err := TransferAny(context.Background(), Endpoint{}, Endpoint{}, []string{src}, dstDir, false, nil); err != nil {
		t.Fatal(err)
	}
	if calls < 2 {
		t.Fatalf("attempts = %d, want a retry", calls)
	}
	got, err := os.ReadFile(filepath.Join(dstDir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "retry-me" {
		t.Fatalf("copied = %q", got)
	}
}

func TestTransferStopsAfterThreeAttempts(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "a.txt")
	dstDir := filepath.Join(root, "dst")
	if err := os.WriteFile(src, []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	var calls int
	copyAttemptHook = func(int) error {
		calls++
		return errStalled
	}
	defer func() { copyAttemptHook = nil }()
	err := TransferAny(context.Background(), Endpoint{}, Endpoint{}, []string{src}, dstDir, false, nil)
	var failed *TransferFailures
	if !errors.As(err, &failed) || failed.Count() != 1 {
		t.Fatalf("err = %v", err)
	}
	if calls != transferAttempts {
		t.Fatalf("attempts = %d, want %d", calls, transferAttempts)
	}
}

func TestCancelClosesBlockedRead(t *testing.T) {
	src := newBlockingReader()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- copyStream(ctx, nopWriteSeek{}, src, func(int) error { return nil })
	}()
	select {
	case <-src.started:
	case <-time.After(2 * time.Second):
		t.Fatal("read did not start")
	}
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked read did not return after cancel")
	}
}

func TestStallClosesIdleRead(t *testing.T) {
	old := transferStall
	transferStall = 30 * time.Millisecond
	defer func() { transferStall = old }()
	src := newBlockingReader()
	errCh := make(chan error, 1)
	go func() {
		errCh <- copyStream(context.Background(), nopWriteSeek{}, src, func(int) error { return nil })
	}()
	select {
	case err := <-errCh:
		if !errors.Is(err, errStalled) {
			t.Fatalf("err = %v, want stalled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle read was not closed")
	}
}

type blockingReader struct {
	started   chan struct{}
	closed    chan struct{}
	startOnce sync.Once
	closeOnce sync.Once
}

func newBlockingReader() *blockingReader {
	return &blockingReader{
		started: make(chan struct{}),
		closed:  make(chan struct{}),
	}
}

func (b *blockingReader) Read(p []byte) (int, error) {
	b.startOnce.Do(func() { close(b.started) })
	<-b.closed
	return 0, io.ErrClosedPipe
}

func (b *blockingReader) Seek(int64, int) (int64, error) { return 0, nil }

func (b *blockingReader) Close() error {
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

type nopWriteSeek struct{}

func (nopWriteSeek) Write(p []byte) (int, error)    { return len(p), nil }
func (nopWriteSeek) Seek(int64, int) (int64, error) { return 0, nil }
func (nopWriteSeek) Close() error                   { return nil }
