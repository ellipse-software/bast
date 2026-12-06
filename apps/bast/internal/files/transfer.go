package files

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	transferWorkers  = 4
	transferAttempts = 3
)

// transferStall is how long a file may sit with no new bytes before the
// handles are closed and the file is retried. Tests shorten it.
var transferStall = 45 * time.Second

// copyFlightHook is a test seam. Production leaves it nil.
// delta is +1 when a worker takes a file and -1 when that file finishes.
var copyFlightHook func(delta int)

// copyAttemptHook is a test seam. A non-nil error fails that attempt before
// the file is opened. Production leaves it nil.
var copyAttemptHook func(attempt int) error

var errStalled = errors.New("transfer stalled")

// Progress reports transfer status to the UI.
// Done, Total, Bytes, and CurrentName keep their existing meaning: items
// finished, items discovered, bytes copied, and the active name.
type Progress struct {
	CurrentName string
	Done        int
	Total       int
	Bytes       int64

	BytesFound int64
	FileSize   int64
	FileDone   int64
	Failures   int
	WalkDone   bool
}

// ProgressFunc is called during transfers. Returning a non-nil error cancels.
type ProgressFunc func(Progress) error

// TransferFailures is a finished job where one or more files failed and the
// rest were still copied. Context cancellation and same-path rejection are
// not reported this way.
type TransferFailures struct {
	n    int
	last error
}

func (e *TransferFailures) Error() string {
	if e == nil || e.n <= 0 {
		return "transfer failed"
	}
	if e.n == 1 && e.last != nil {
		return e.last.Error()
	}
	return fmt.Sprintf("%d failed", e.n)
}

func (e *TransferFailures) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.last
}

func (e *TransferFailures) Count() int {
	if e == nil {
		return 0
	}
	return e.n
}

// Endpoint is one side of a transfer (local disk or an SFTP session).
type Endpoint struct {
	Session *Session // nil means local
}

func (e Endpoint) local() bool { return e.Session == nil }

// TransferAny copies sources into destDir between any local/remote combination.
// When move is true, each source is removed only after that source copied
// without a failed file. A failed file does not cancel the rest of the job.
func TransferAny(ctx context.Context, src, dst Endpoint, sources []string, destDir string, move bool, progress ProgressFunc) error {
	if len(sources) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if progress == nil {
		progress = func(Progress) error { return nil }
	}
	srcSide, err := sideFor(src)
	if err != nil {
		return err
	}
	dstSide, err := sideFor(dst)
	if err != nil {
		return err
	}
	return runTransfer(ctx, srcSide, dstSide, sources, destDir, move, progress)
}

// Transfer copies sources into destDir. When move is true, sources are removed
// after a successful copy. localToRemote selects direction for a single remote session.
func Transfer(ctx context.Context, session *Session, sources []string, destDir string, localToRemote, move bool, progress ProgressFunc) error {
	if session == nil {
		return errors.New("sftp session is closed")
	}
	if localToRemote {
		return TransferAny(ctx, Endpoint{}, Endpoint{Session: session}, sources, destDir, move, progress)
	}
	return TransferAny(ctx, Endpoint{Session: session}, Endpoint{}, sources, destDir, move, progress)
}

type writeSeekCloser interface {
	io.WriteCloser
	Seek(offset int64, whence int) (int64, error)
}

type fsSide interface {
	stat(path string) (os.FileInfo, error)
	statFollow(path string) (os.FileInfo, error)
	readDir(path string) ([]os.FileInfo, error)
	mkdir(path string, mode os.FileMode) error
	chmod(path string, mode os.FileMode) error
	openRead(path string) (io.ReadSeekCloser, error)
	openWrite(path string, mode os.FileMode, trunc bool) (writeSeekCloser, error)
	remove(path string) error
	join(base, name string) (string, error)
	clean(path string) (string, error)
	same(a, b string) bool
	contained(parent, child string) bool
	samePlace(other fsSide) bool
}

type localSide struct{}

func (localSide) stat(p string) (os.FileInfo, error) { return os.Lstat(p) }
func (localSide) statFollow(p string) (os.FileInfo, error) {
	return os.Stat(p)
}
func (localSide) readDir(p string) ([]os.FileInfo, error) {
	entries, err := os.ReadDir(p)
	if err != nil {
		return nil, err
	}
	out := make([]os.FileInfo, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, nil
}
func (localSide) mkdir(p string, mode os.FileMode) error {
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o755
	}
	if err := os.MkdirAll(p, perm); err != nil {
		return err
	}
	_ = os.Chmod(p, perm)
	return nil
}
func (localSide) chmod(p string, mode os.FileMode) error {
	_ = os.Chmod(p, mode.Perm())
	return nil
}
func (localSide) openRead(p string) (io.ReadSeekCloser, error) { return os.Open(p) }
func (localSide) openWrite(p string, mode os.FileMode, trunc bool) (writeSeekCloser, error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	flags := os.O_CREATE | os.O_WRONLY
	if trunc {
		flags |= os.O_TRUNC
	}
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o644
	}
	return os.OpenFile(p, flags, perm)
}
func (localSide) remove(p string) error { return RemoveLocal(p) }
func (localSide) join(base, name string) (string, error) {
	return JoinLocal(base, name)
}
func (localSide) clean(p string) (string, error) { return CleanLocal(p) }
func (localSide) same(a, b string) bool          { return SameLocalPath(a, b) }
func (localSide) contained(parent, child string) bool {
	return LocalPathContained(parent, child)
}
func (localSide) samePlace(other fsSide) bool {
	_, ok := other.(localSide)
	return ok
}

type remoteSide struct {
	session *Session
}

func (r remoteSide) stat(p string) (os.FileInfo, error) { return LstatRemote(r.session, p) }
func (r remoteSide) statFollow(p string) (os.FileInfo, error) {
	return StatRemote(r.session, p)
}
func (r remoteSide) readDir(p string) ([]os.FileInfo, error) {
	return r.session.client.ReadDir(p)
}
func (r remoteSide) mkdir(p string, mode os.FileMode) error {
	if err := r.session.client.MkdirAll(p); err != nil {
		return err
	}
	_ = r.session.client.Chmod(p, mode.Perm())
	return nil
}
func (r remoteSide) chmod(p string, mode os.FileMode) error {
	_ = r.session.client.Chmod(p, mode.Perm())
	return nil
}
func (r remoteSide) openRead(p string) (io.ReadSeekCloser, error) {
	return r.session.client.Open(p)
}
func (r remoteSide) openWrite(p string, mode os.FileMode, trunc bool) (writeSeekCloser, error) {
	parent := path.Dir(p)
	if parent != "." && parent != "/" {
		if err := r.session.client.MkdirAll(parent); err != nil {
			return nil, err
		}
	}
	flags := os.O_CREATE | os.O_WRONLY
	if trunc {
		flags |= os.O_TRUNC
	}
	return r.session.client.OpenFile(p, flags)
}
func (r remoteSide) remove(p string) error { return RemoveRemote(r.session, p) }
func (r remoteSide) join(base, name string) (string, error) {
	return JoinRemote(base, name)
}
func (r remoteSide) clean(p string) (string, error) { return CleanRemote(p) }
func (r remoteSide) same(a, b string) bool          { return SameRemotePath(a, b) }
func (r remoteSide) contained(parent, child string) bool {
	return RemotePathContained(parent, child)
}
func (r remoteSide) samePlace(other fsSide) bool {
	o, ok := other.(remoteSide)
	return ok && o.session == r.session
}

func sideFor(e Endpoint) (fsSide, error) {
	if e.Session == nil {
		return localSide{}, nil
	}
	if e.Session.client == nil {
		return nil, errors.New("sftp session is closed")
	}
	return remoteSide{session: e.Session}, nil
}

type fileTask struct {
	src  string
	dest string
	mode os.FileMode
	size int64
}

type xferState struct {
	mu       sync.Mutex
	cb       sync.Mutex
	p        Progress
	lastErr  error
	progress ProgressFunc
	cancel   context.CancelFunc
}

func (st *xferState) emit() error {
	st.mu.Lock()
	snap := st.p
	st.mu.Unlock()
	st.cb.Lock()
	err := st.progress(snap)
	st.cb.Unlock()
	if err != nil {
		if st.cancel != nil {
			st.cancel()
		}
		return err
	}
	return nil
}

func (st *xferState) noteDiscovered(name string, size int64, dir bool) error {
	st.mu.Lock()
	st.p.Total++
	st.p.CurrentName = name
	if !dir {
		st.p.BytesFound += size
		st.p.FileSize = size
		st.p.FileDone = 0
	}
	st.mu.Unlock()
	return st.emit()
}

func (st *xferState) finishDir() error {
	st.mu.Lock()
	st.p.Done++
	st.mu.Unlock()
	return st.emit()
}

func (st *xferState) finishFile() error {
	st.mu.Lock()
	st.p.Done++
	st.mu.Unlock()
	return st.emit()
}

func (st *xferState) failItem(err error) error {
	st.mu.Lock()
	st.p.Done++
	st.p.Failures++
	st.lastErr = err
	st.mu.Unlock()
	if emitErr := st.emit(); emitErr != nil {
		return emitErr
	}
	return nil
}

func (st *xferState) failUndiscovered(name string, err error) error {
	st.mu.Lock()
	st.p.Total++
	st.p.Done++
	st.p.Failures++
	st.p.CurrentName = name
	st.lastErr = err
	st.mu.Unlock()
	if emitErr := st.emit(); emitErr != nil {
		return emitErr
	}
	return nil
}

func (st *xferState) setCurrent(name string, size, done int64) {
	st.mu.Lock()
	st.p.CurrentName = name
	st.p.FileSize = size
	st.p.FileDone = done
	st.mu.Unlock()
}

func (st *xferState) addBytes(delta, fileDone int64) error {
	if delta == 0 && fileDone == 0 {
		return nil
	}
	st.mu.Lock()
	st.p.Bytes += delta
	st.p.FileDone = fileDone
	st.mu.Unlock()
	return st.emit()
}

func (st *xferState) markWalkDone() error {
	st.mu.Lock()
	st.p.WalkDone = true
	st.mu.Unlock()
	return st.emit()
}

func (st *xferState) failureCount() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.p.Failures
}

func (st *xferState) result(ctx context.Context, fatal error) error {
	if fatal != nil {
		if errors.Is(fatal, context.Canceled) {
			return context.Canceled
		}
		return fatal
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.p.Failures == 0 {
		return nil
	}
	return &TransferFailures{n: st.p.Failures, last: st.lastErr}
}

type transferEngine struct {
	ctx    context.Context
	cancel context.CancelFunc
	src    fsSide
	dst    fsSide
	st     *xferState
	jobs   chan fileTask
	tasks  sync.WaitGroup
}

func runTransfer(ctx context.Context, src, dst fsSide, sources []string, destDir string, move bool, progress ProgressFunc) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st := &xferState{progress: progress, cancel: cancel}
	engine := &transferEngine{
		ctx:    ctx,
		cancel: cancel,
		src:    src,
		dst:    dst,
		st:     st,
		jobs:   make(chan fileTask, transferWorkers),
	}
	var workers sync.WaitGroup
	for range transferWorkers {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for task := range engine.jobs {
				engine.runTask(task)
			}
		}()
	}

	var fatal error
	for i, source := range sources {
		if err := ctx.Err(); err != nil {
			fatal = err
			break
		}
		before := st.failureCount()
		name := BaseName(source)
		dest, err := dst.join(destDir, name)
		if err != nil {
			fatal = err
			break
		}
		err = engine.walk(source, dest, nil)
		if err != nil {
			cancel()
			engine.tasks.Wait()
			fatal = err
			break
		}
		if i == len(sources)-1 {
			if err := st.markWalkDone(); err != nil {
				cancel()
				engine.tasks.Wait()
				fatal = err
				break
			}
		}
		engine.tasks.Wait()
		if err := ctx.Err(); err != nil {
			fatal = err
			break
		}
		if move && st.failureCount() == before {
			cleaned, cleanErr := src.clean(source)
			if cleanErr != nil {
				fatal = cleanErr
				break
			}
			if err := src.remove(cleaned); err != nil {
				fatal = fmt.Errorf("remove after move: %w", err)
				break
			}
		}
	}
	close(engine.jobs)
	workers.Wait()
	if fatal == nil {
		if err := st.emit(); err != nil {
			fatal = err
		}
	}
	return st.result(ctx, fatal)
}

func (e *transferEngine) runTask(task fileTask) {
	defer e.tasks.Done()
	if copyFlightHook != nil {
		copyFlightHook(1)
		defer copyFlightHook(-1)
	}
	if e.ctx.Err() != nil {
		return
	}
	err := e.copyFile(task)
	if err == nil {
		_ = e.st.finishFile()
		return
	}
	if errors.Is(err, context.Canceled) || e.ctx.Err() != nil {
		return
	}
	_ = e.st.failItem(err)
}

func (e *transferEngine) walk(src, dest string, info os.FileInfo) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	var err error
	src, err = e.src.clean(src)
	if err != nil {
		return err
	}
	dest, err = e.dst.clean(dest)
	if err != nil {
		return err
	}
	if info == nil {
		info, err = e.src.stat(src)
		if err != nil {
			if e.ctx.Err() != nil {
				return e.ctx.Err()
			}
			return e.st.failUndiscovered(BaseName(src), err)
		}
	}
	link := info.Mode()&os.ModeSymlink != 0
	dir := info.IsDir() && !link
	if e.src.samePlace(e.dst) && (e.src.same(src, dest) || (dir && e.src.contained(src, dest))) {
		return errSamePath
	}
	size := int64(0)
	if !dir {
		size = info.Size()
		if link {
			if followed, ferr := e.src.statFollow(src); ferr == nil {
				size = followed.Size()
			}
		}
	}
	if err := e.st.noteDiscovered(BaseName(src), size, dir); err != nil {
		return err
	}
	if !dir {
		e.tasks.Add(1)
		select {
		case e.jobs <- fileTask{src: src, dest: dest, mode: info.Mode(), size: size}:
			return nil
		case <-e.ctx.Done():
			e.tasks.Done()
			return e.ctx.Err()
		}
	}
	if err := e.dst.mkdir(dest, info.Mode()); err != nil {
		if e.ctx.Err() != nil {
			return e.ctx.Err()
		}
		return e.st.failItem(err)
	}
	entries, err := e.src.readDir(src)
	if err != nil {
		if e.ctx.Err() != nil {
			return e.ctx.Err()
		}
		return e.st.failItem(err)
	}
	if err := e.st.finishDir(); err != nil {
		return err
	}
	for _, child := range entries {
		if err := e.ctx.Err(); err != nil {
			return err
		}
		from, err := e.src.join(src, child.Name())
		if err != nil {
			return err
		}
		to, err := e.dst.join(dest, child.Name())
		if err != nil {
			return err
		}
		if err := e.walk(from, to, child); err != nil {
			return err
		}
	}
	return nil
}

func (e *transferEngine) copyFile(task fileTask) error {
	var credited int64
	var last error
	for attempt := 1; attempt <= transferAttempts; attempt++ {
		if err := e.ctx.Err(); err != nil {
			return err
		}
		if copyAttemptHook != nil {
			last = copyAttemptHook(attempt)
			if last == nil {
				last = e.copyOnce(task, &credited)
			}
		} else {
			last = e.copyOnce(task, &credited)
		}
		if last == nil {
			return nil
		}
		if errors.Is(last, context.Canceled) || e.ctx.Err() != nil {
			if err := e.ctx.Err(); err != nil {
				return err
			}
			return last
		}
		if !retryableTransferErr(last) || attempt == transferAttempts {
			return last
		}
		if err := sleepBackoff(e.ctx, attempt); err != nil {
			return err
		}
	}
	return last
}

func (e *transferEngine) copyOnce(task fileTask, credited *int64) error {
	if err := e.ctx.Err(); err != nil {
		return err
	}
	info, err := e.dst.stat(task.dest)
	exists := err == nil
	var dstSize int64
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if exists {
		dstSize = info.Size()
	}
	skip, offset, trunc := resumePlan(task.size, dstSize, exists)
	e.st.setCurrent(BaseName(task.src), task.size, offset)
	if skip {
		return e.credit(task.size, credited)
	}
	if err := e.credit(offset, credited); err != nil {
		return err
	}
	in, err := e.src.openRead(task.src)
	if err != nil {
		return err
	}
	out, err := e.dst.openWrite(task.dest, task.mode, trunc)
	if err != nil {
		_ = in.Close()
		return err
	}
	if offset > 0 {
		if _, err := in.Seek(offset, io.SeekStart); err != nil {
			_ = in.Close()
			_ = out.Close()
			return err
		}
		if _, err := out.Seek(offset, io.SeekStart); err != nil {
			_ = in.Close()
			_ = out.Close()
			return err
		}
	}
	err = copyStream(e.ctx, out, in, func(n int) error {
		*credited += int64(n)
		return e.st.addBytes(int64(n), *credited)
	})
	cerr := ignoreClosed(in.Close())
	werr := ignoreClosed(out.Close())
	if err != nil {
		return err
	}
	if cerr != nil {
		return cerr
	}
	if werr != nil {
		return werr
	}
	return e.dst.chmod(task.dest, task.mode.Perm())
}

func (e *transferEngine) credit(upto int64, credited *int64) error {
	if upto <= *credited {
		return nil
	}
	delta := upto - *credited
	*credited = upto
	return e.st.addBytes(delta, upto)
}

// resumePlan decides how to write a destination that may already exist.
// A matching size is skipped. A shorter file resumes at its size. Anything
// missing or longer is rewritten from the start.
func resumePlan(srcSize, dstSize int64, exists bool) (skip bool, offset int64, trunc bool) {
	if !exists {
		return false, 0, true
	}
	if dstSize == srcSize {
		return true, 0, false
	}
	if dstSize > srcSize {
		return false, 0, true
	}
	return false, dstSize, false
}

func retryableTransferErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOSPC) {
		return false
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "permission denied") || strings.Contains(lower, "no space") {
		return false
	}
	if ConnectionLost(err) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.ErrShortWrite) ||
		errors.Is(err, errStalled) ||
		errors.Is(err, os.ErrDeadlineExceeded) ||
		errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	return strings.Contains(lower, "timeout") || strings.Contains(lower, "temporary")
}

func sleepBackoff(ctx context.Context, attempt int) error {
	timer := time.NewTimer(time.Duration(attempt) * 200 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func ignoreClosed(err error) error {
	if err == nil || errors.Is(err, os.ErrClosed) {
		return nil
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "file already closed") || strings.Contains(lower, "use of closed") {
		return nil
	}
	return err
}

type streamEvent struct {
	n    int
	err  error
	done bool
}

func copyStream(ctx context.Context, dst writeSeekCloser, src io.ReadSeekCloser, onBytes func(int) error) error {
	events := make(chan streamEvent, 32)
	var copied atomic.Int64
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = src.Close()
			_ = dst.Close()
		})
	}
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, readErr := src.Read(buf)
			if n > 0 {
				written, writeErr := dst.Write(buf[:n])
				if written > 0 {
					copied.Add(int64(written))
					events <- streamEvent{n: written}
				}
				if writeErr != nil {
					events <- streamEvent{err: writeErr, done: true}
					return
				}
				if written != n {
					events <- streamEvent{err: io.ErrShortWrite, done: true}
					return
				}
			}
			if errors.Is(readErr, io.EOF) {
				events <- streamEvent{done: true}
				return
			}
			if readErr != nil {
				events <- streamEvent{err: readErr, done: true}
				return
			}
		}
	}()

	timer := time.NewTimer(transferStall)
	defer timer.Stop()
	var last int64
	reset := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(transferStall)
	}
	for {
		select {
		case ev := <-events:
			if ev.n > 0 && onBytes != nil {
				if err := onBytes(ev.n); err != nil {
					closeBoth()
					_ = drainStream(events)
					return err
				}
			}
			if ev.n > 0 {
				last = copied.Load()
				reset()
			}
			if ev.done {
				return ev.err
			}
		case <-ctx.Done():
			closeBoth()
			err := drainStream(events)
			if err == nil {
				return nil
			}
			return ctx.Err()
		case <-timer.C:
			n := copied.Load()
			if n > last {
				last = n
				timer.Reset(transferStall)
				continue
			}
			closeBoth()
			err := drainStream(events)
			if err == nil {
				return nil
			}
			return errStalled
		}
	}
}

func drainStream(events <-chan streamEvent) error {
	for ev := range events {
		if ev.done {
			return ev.err
		}
	}
	return io.ErrUnexpectedEOF
}
