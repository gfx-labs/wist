// Package agent launches the ACP agent of a wist profile.
package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Options describes the agent process.
type Options struct {
	Bin  string   // agent binary
	Args []string // argument list for the agent process
	Env  []string // extra environment
	Cwd  string   // working directory
	Log  string   // file that receives the agent's stderr
	// Socket is a towa daemon's unix socket. When set, Start connects to
	// it, first starting a detached towa serve on it when nothing is
	// listening.
	Socket string
}

// DefaultLog is the default stderr log path of a profile's agent.
func DefaultLog(profile string) string {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "wist", profile+".log")
}

// Process is a running agent, or a connection to a towa daemon.
type Process struct {
	Cmd    *exec.Cmd // nil for a daemon connection
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	Log    *os.File
	Exited chan error // receives cmd.Wait's result once
}

// Spawn opens the log file and starts the agent. The process is killed
// when ctx is cancelled. Close the process with Stop.
func Spawn(ctx context.Context, o Options) (*Process, error) {
	if err := os.MkdirAll(filepath.Dir(o.Log), 0o700); err != nil {
		return nil, err
	}
	logFile, err := os.OpenFile(o.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(logFile, "\n--- wist %s: %s\n", time.Now().Format(time.RFC3339), o.Bin); err != nil {
		return nil, errors.Join(fmt.Errorf("write agent log header: %w", err), logFile.Close())
	}
	cmd := exec.CommandContext(ctx, o.Bin, o.Args...)
	cmd.Dir = o.Cwd
	if len(o.Env) > 0 {
		cmd.Env = append(os.Environ(), o.Env...)
	}
	cmd.Stderr = logFile
	// Keep the agent out of the terminal's process group so Ctrl+C reaches only us.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p := &Process{Cmd: cmd, Log: logFile, Exited: make(chan error, 1)}
	if p.Stdin, err = cmd.StdinPipe(); err != nil {
		logFile.Close()
		return nil, err
	}
	if p.Stdout, err = cmd.StdoutPipe(); err != nil {
		logFile.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		logFile.Close()
		return nil, fmt.Errorf("start %s: %w", o.Bin, err)
	}
	go func() { p.Exited <- cmd.Wait() }()
	return p, nil
}

// Stop closes the agent's stdin, waits up to grace for it to exit, kills
// it otherwise and closes the log. For a daemon connection it closes the
// connection and leaves the daemon running.
func (p *Process) Stop(grace time.Duration) {
	_ = p.Stdin.Close()
	if p.Cmd == nil {
		return
	}
	_ = p.Stdout.Close()
	select {
	case <-p.Exited:
	case <-time.After(grace):
		if p.Cmd.Process != nil {
			// Kill the whole process group started with Setpgid: true so child
			// processes do not outlive the agent.
			if err := syscall.Kill(-p.Cmd.Process.Pid, syscall.SIGKILL); err != nil {
				_ = p.Cmd.Process.Kill()
			}
		}
		select {
		case <-p.Exited:
		case <-time.After(time.Second):
		}
	}
	_ = p.Log.Close()
}

// Start connects to the towa daemon on o.Socket when it is set, and
// otherwise spawns the agent as a child.
func Start(ctx context.Context, o Options) (*Process, error) {
	if o.Socket == "" {
		return Spawn(ctx, o)
	}
	return Connect(ctx, o)
}

// Connect dials the towa daemon on o.Socket. When nothing listens there it
// starts "towa serve" on the socket in a session of its own, with wist's
// environment plus o.Env, so the daemon outlives wist. It then dials until
// the daemon answers or exits. o.Args reach only a daemon started here.
func Connect(ctx context.Context, o Options) (*Process, error) {
	var d net.Dialer
	dial := func() (*Process, error) {
		conn, err := d.DialContext(ctx, "unix", o.Socket)
		if err != nil {
			return nil, err
		}
		return &Process{Stdin: conn, Stdout: conn, Exited: make(chan error, 1)}, nil
	}
	nobody := func(err error) bool {
		return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
	}
	p, err := dial()
	if !nobody(err) {
		return p, err
	}
	if err := os.MkdirAll(filepath.Dir(o.Socket), 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(o.Log), 0o700); err != nil {
		return nil, err
	}
	logFile, err := os.OpenFile(o.Log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = logFile.Close() }()
	args := append([]string{"serve", "--listen.stdio=false", "--listen.unix.path=" + o.Socket}, o.Args...)
	_, _ = fmt.Fprintf(logFile, "\n--- wist %s: %s %s\n", time.Now().Format(time.RFC3339), o.Bin, strings.Join(args, " "))
	cmd := exec.Command(o.Bin, args...)
	cmd.Dir = o.Cwd
	cmd.Env = append(os.Environ(), o.Env...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", o.Bin, err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	// towa has no readiness signal on a detached start, so poll the socket.
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		p, err := dial()
		if !nobody(err) {
			return p, err
		}
		select {
		case err := <-exited:
			return nil, fmt.Errorf("%s serve on %s exited: %v (see %s)", o.Bin, o.Socket, err, o.Log)
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-tick.C:
		}
	}
}
