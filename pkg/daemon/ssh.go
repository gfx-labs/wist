package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	proxyCommand = "wist daemon proxy"
	proxyPrefix  = "wist-proxy/1 "
	maxGreeting  = 8 << 10
	proxyTimeout = 30 * time.Second
)

type sshStream struct {
	io.Reader
	io.Writer
	close func()
}

func (s *sshStream) Close() error {
	s.close()
	return nil
}

// DialSSH opens an ACP stream to host and returns the remote user's home.
// Closing the stream or cancelling ctx stops ssh, not the remote daemon.
func DialSSH(ctx context.Context, host string) (io.ReadWriteCloser, string, error) {
	if host == "" || strings.HasPrefix(host, "-") {
		return nil, "", fmt.Errorf("invalid SSH host %q", host)
	}
	// Own the read end so Wait can reap ssh without discarding unread data.
	stdout, out, err := os.Pipe()
	if err != nil {
		return nil, "", err
	}
	sshCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(
		sshCtx,
		"ssh",
		"-T",
		"--",
		host,
		proxyCommand,
	)
	var stderr sshStderr
	cmd.Stdout, cmd.Stderr = out, &stderr
	stdin, err := cmd.StdinPipe()
	if err == nil {
		// Give the proxy EOF first, then let os/exec kill an unresponsive ssh.
		cmd.Cancel = stdin.Close
		cmd.WaitDelay = 250 * time.Millisecond
		err = cmd.Start()
	}
	_ = out.Close()
	if err != nil {
		cancel()
		_ = stdout.Close()
		return nil, "", fmt.Errorf("start ssh: %w", err)
	}
	context.AfterFunc(sshCtx, func() { _ = stdout.Close() })
	done := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()
	closeSSH := func() {
		cancel()
		<-done
	}

	// Older wist versions may run a foreground daemon instead of a proxy.
	timer := time.AfterFunc(proxyTimeout, cancel)
	r := bufio.NewReaderSize(stdout, maxGreeting)
	home, err := readGreeting(r)
	if !timer.Stop() {
		err = context.DeadlineExceeded
	}
	if err == nil && ctx.Err() == nil {
		return &sshStream{Reader: r, Writer: stdin, close: closeSSH}, home, nil
	}
	closeSSH()
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if waitErr != nil && !errors.Is(waitErr, context.Canceled) {
		err = fmt.Errorf("%w: %w", err, waitErr)
	}
	if detail := strings.TrimSpace(stderr.String()); detail != "" {
		err = fmt.Errorf("%w: %s", err, detail)
	}
	return nil, "", fmt.Errorf(
		"ssh %q: %s greeting failed (check remote wist version): %w",
		host,
		proxyCommand,
		err,
	)
}

// Drain stderr throughout the session but retain only startup diagnostics.
type sshStderr struct{ strings.Builder }

func (s *sshStderr) Write(p []byte) (int, error) {
	_, _ = s.Builder.Write(p[:min(len(p), 4096-s.Len())])
	return len(p), nil
}

func readGreeting(r *bufio.Reader) (string, error) {
	line, err := r.ReadSlice('\n')
	if err != nil {
		return "", err
	}
	quoted, ok := strings.CutPrefix(string(line[:len(line)-1]), proxyPrefix)
	if !ok {
		return "", errors.New("unexpected proxy greeting")
	}
	home, err := strconv.Unquote(quoted)
	validHome := filepath.IsAbs(home) && !strings.ContainsRune(home, 0)
	if err != nil || !validHome {
		return "", errors.New("invalid remote home directory")
	}
	return home, nil
}

// Proxy connects the calling SSH session's stdin and stdout to the daemon.
func Proxy(ctx context.Context, socket string, spawn []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	greeting := proxyPrefix + strconv.Quote(home) + "\n"
	if !filepath.IsAbs(home) || len(greeting) > maxGreeting {
		return errors.New("invalid or oversized home directory")
	}
	startup, cancel := context.WithTimeout(ctx, proxyTimeout)
	conn, _, err := Dial(startup, socket, spawn)
	cancel()
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := io.WriteString(os.Stdout, greeting); err != nil {
		return err
	}

	// Don't wait for the daemon to hang up when the SSH client disconnects.
	done := make(chan error, 2)
	copyStream := func(dst io.Writer, src io.Reader) {
		_, err := io.Copy(dst, src)
		done <- err
	}
	go copyStream(conn, os.Stdin)
	go copyStream(os.Stdout, conn)
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
