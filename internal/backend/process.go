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

// runProcess runs name with args in its own process group. When the
// timeout expires the whole group is killed and the result is marked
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
	if err != nil {
		return Result{}, err
	}
	var copying sync.WaitGroup
	copying.Go(func() { io.Copy(stdout, outR) })
	copying.Go(func() { io.Copy(stderr, errR) })
	err = cmd.Wait()
	duration := time.Since(start)
	// A container stops when its shell exits: end the jobs left in the
	// background the same way, so they neither print later nor keep running.
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	// shortcut: a process that left the group (setsid) can still hold the
	// pipes; stop reading after a grace period instead of tracking it.
	deadline := time.Now().Add(2 * time.Second)
	outR.SetReadDeadline(deadline)
	errR.SetReadDeadline(deadline)
	copying.Wait()
	res := Result{
		Stdout:    stdout.buf.String(),
		Stderr:    stderr.buf.String(),
		Truncated: stdout.truncated || stderr.truncated,
		Duration:  duration,
	}
	switch {
	case ctx.Err() != nil:
		return res, ctx.Err()
	case runCtx.Err() != nil:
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

// exitCode reports 128+signal for signalled processes, like a shell does.
func exitCode(err *exec.ExitError) int {
	if ws, ok := err.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return err.ExitCode()
}
