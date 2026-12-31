package backend

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// limitedBuffer keeps the first limit bytes written to it and silently
// discards the rest, so a chatty command cannot exhaust memory.
type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.buf.Len()
	if len(p) > remaining {
		b.buf.Write(p[:max(remaining, 0)])
		b.truncated = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

func withTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d > 0 {
		return context.WithTimeout(ctx, d)
	}
	return context.WithCancel(ctx)
}

// runProcess runs name with args in its own process group. The whole group
// is killed when the process exits, so nothing it started in the group
// outlives it, and when the timeout expires, which marks the result
// TimedOut; when ctx itself ends, ctx.Err() is returned.
func runProcess(ctx context.Context, timeout time.Duration, dir string, stdin io.Reader, name string, args ...string) (Result, error) {
	return runCapped(ctx, MaxOutput, timeout, dir, stdin, name, args...)
}

// runCapped is runProcess capturing at most limit bytes per stream.
func runCapped(ctx context.Context, limit int, timeout time.Duration, dir string, stdin io.Reader, name string, args ...string) (Result, error) {
	runCtx, cancel := withTimeout(ctx, timeout)
	defer cancel()

	stdout := &limitedBuffer{limit: limit}
	stderr := &limitedBuffer{limit: limit}
	outR, outW, err := os.Pipe()
	if err != nil {
		return Result{}, err
	}
	defer outR.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		outW.Close()
		return Result{}, err
	}
	defer errR.Close()
	cmd := exec.CommandContext(runCtx, name, args...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	// With *os.File outputs, Wait returns when the process exits instead of
	// waiting for every process that inherited the pipes.
	cmd.Stdout, cmd.Stderr = outW, errW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

	start := time.Now()
	err = cmd.Start()
	outW.Close()
	errW.Close()
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return Result{}, ctx.Err()
	case errors.Is(err, context.DeadlineExceeded):
		// Start refuses to run a command whose timeout has already expired.
		return Result{TimedOut: true, ExitCode: ExitTimeout}, nil
	default:
		return Result{}, err
	}
	var copying sync.WaitGroup
	copying.Go(func() { io.Copy(stdout, outR) })
	copying.Go(func() { io.Copy(stderr, errR) })
	err = cmd.Wait()
	duration := time.Since(start)
	timedOut := runCtx.Err() != nil
	// A container stops when its shell exits: end the jobs left in the
	// background the same way, so they neither print later nor keep running.
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	// shortcut: a process that left the group (setsid) keeps running and can
	// hold the pipes open, so do not wait for EOF: stop the copies and take
	// only what is already in the pipes. Track it if it must be stopped too.
	outR.SetReadDeadline(time.Now())
	errR.SetReadDeadline(time.Now())
	copying.Wait()
	drain(stdout, outR)
	drain(stderr, errR)
	res := Result{
		Stdout:    stdout.buf.String(),
		Stderr:    stderr.buf.String(),
		Truncated: stdout.truncated || stderr.truncated,
		Duration:  duration,
	}
	switch {
	case ctx.Err() != nil:
		return res, ctx.Err()
	case timedOut:
		res.TimedOut = true
		res.ExitCode = ExitTimeout
		return res, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		res.ExitCode = exitCode(exitErr)
		return res, nil
	}
	return res, err
}

// drain copies what the pipe r holds right now to w, without waiting for more.
// It reads once, so that a process that never stops writing cannot hold it.
func drain(w io.Writer, r *os.File) {
	conn, err := r.SyscallConn()
	if err != nil {
		return
	}
	r.SetReadDeadline(time.Time{}) // an expired deadline makes conn.Read fail
	buf := make([]byte, 1<<20)     // the largest pipe an unprivileged Linux process can set
	conn.Read(func(fd uintptr) bool {
		if n, _ := syscall.Read(int(fd), buf); n > 0 {
			w.Write(buf[:n])
		}
		return true // never wait for the pipe to become readable
	})
}

// exitCode reports 128+signal for signalled processes, like a shell does.
func exitCode(err *exec.ExitError) int {
	if ws, ok := err.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return err.ExitCode()
}
