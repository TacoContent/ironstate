// Package remoteexec is the controller side of remote apply
// (docs/_plans/remote-apply.md): it packages a playbook into a job, starts
// an 'ironstate agent' over a Transport, and collects its event stream.
package remoteexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync/atomic"
	"time"
)

// RemoteCommand is a structured command for a Transport; never a shell
// string built from user input.
type RemoteCommand struct {
	Program string
	Args    []string
	Windows bool
	// Script, when set, is a fixed PowerShell script instead of a program invocation.
	Script string
	// LoadProfile enables profile loading for a Windows script that launches an agent.
	LoadProfile bool
}

// Transport runs commands on one target.
type Transport interface {
	// Exec runs cmd, streaming stdin/stdout/stderr, and returns its exit
	// code. err is reserved for failures to run it at all.
	Exec(ctx context.Context, cmd RemoteCommand, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	Close() error
}

// FileUploader transfers a local file through the SSH file-transfer subsystem.
// Windows OpenSSH targets use this instead of raw exec-channel stdin.
type FileUploader interface {
	UploadFile(ctx context.Context, localPath, remotePath string) error
}

// LocalTransport runs the agent as a local child process (no SSH). Used by
// tests and by the reserved 'local' target.
type LocalTransport struct {
	// Env is appended to the current process environment.
	Env []string
}

// Exec implements Transport.
func (t LocalTransport) Exec(ctx context.Context, cmd RemoteCommand, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	c := exec.CommandContext(ctx, cmd.Program, cmd.Args...) //nolint:gosec // program is the ironstate binary chosen by the controller
	c.Env = append(os.Environ(), t.Env...)
	c.Stdin = stdin
	c.Stdout = stdout
	c.Stderr = stderr
	c.WaitDelay = waitDelay
	isolateSignals(c)
	return runCommand(c)
}

// waitDelay bounds how long Exec waits for I/O after the process exits.
const waitDelay = 5 * time.Second

// runCommand copies stdin itself: exec.Cmd would otherwise wait for its own
// copy to finish, which hangs forever when the process has exited but the
// reader is still open (RunHost's control channel).
func runCommand(c *exec.Cmd) (int, error) {
	var stdin *stdinReader
	var pipe io.WriteCloser
	if c.Stdin != nil {
		stdin, c.Stdin = &stdinReader{r: c.Stdin}, nil
		var err error
		if pipe, err = c.StdinPipe(); err != nil {
			return -1, err
		}
	}
	if err := c.Start(); err != nil {
		return -1, err
	}
	if stdin != nil {
		go func() {
			// A write error only means the process stopped reading.
			_, _ = io.Copy(pipe, stdin)
			_ = pipe.Close()
		}()
	}
	err := c.Wait()
	if stdin != nil {
		// A failed read truncates what the process received.
		if readErr := stdin.err.Load(); readErr != nil {
			return -1, fmt.Errorf("read stdin: %w", *readErr)
		}
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		return c.ProcessState.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// stdinReader records a read failure so runCommand can report it.
type stdinReader struct {
	r   io.Reader
	err atomic.Pointer[error]
}

func (s *stdinReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.err.Store(&err)
	}
	return n, err
}

// Close implements Transport.
func (LocalTransport) Close() error { return nil }
