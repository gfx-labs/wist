package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func fakeSSH(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nset -eu\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestSSHProxy(t *testing.T) {
	// Run the real stdio endpoint in place of the remote CLI.
	if socket := os.Getenv("WIST_TEST_PROXY"); socket != "" {
		if err := Proxy(t.Context(), socket, nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile(socket+".done", nil, 0o600); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	socket := filepath.Join(t.TempDir(), "daemon.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const host = "user@host; echo $HOME"
	const home = "/home/A B/$USER\n'quoted'"
	t.Setenv("WIST_TEST_BIN", exe)
	t.Setenv("WIST_TEST_PROXY", socket)
	t.Setenv("HOME", home)
	fakeSSH(t, `
[ "$#" = 4 ] && [ "$1" = -T ] && [ "$2" = -- ] &&
[ "$3" = 'user@host; echo $HOME' ] && [ "$4" = 'wist daemon proxy' ] || exit 2
exec "$WIST_TEST_BIN" -test.run='^TestSSHProxy$'
`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, got, err := DialSSH(ctx, host)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if got != home {
		t.Fatalf("remote home = %q, want %q", got, home)
	}
	peer, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	check := func(dst io.Writer, src io.Reader, msg string) {
		t.Helper()
		if _, err := io.WriteString(dst, msg); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(msg))
		if _, err := io.ReadFull(src, buf); err != nil {
			t.Fatal(err)
		}
		if string(buf) != msg {
			t.Fatalf("received %q, want %q", buf, msg)
		}
	}
	check(stream, peer, "{\"id\":1}\n")
	check(peer, stream, "{\"result\":42}\n")
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(socket + ".done"); err != nil {
		t.Fatal("proxy did not return on stdin EOF with the daemon still connected")
	}
}

func TestDialSSHRejectsOption(t *testing.T) {
	fakeSSH(t, `echo 'wist-proxy/1 "/home/user"'`)
	stream, _, err := DialSSH(t.Context(), "-V")
	if err == nil {
		stream.Close()
		t.Fatal("accepted ssh option as host")
	}
}

func TestDialSSHFailure(t *testing.T) {
	for _, tc := range []struct {
		name, script, want string
	}{
		{name: "old wist", script: `echo 'unknown command proxy' >&2; exit 1`, want: "unknown command proxy"},
		{name: "banner", script: `echo welcome`, want: "wist daemon proxy"},
		{name: "relative", script: `echo 'wist-proxy/1 "relative"'`, want: "home"},
		{name: "oversized", script: `printf 'wist-proxy/1 "/%20000s"\n' x`, want: "greeting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeSSH(t, tc.script)
			stream, _, err := DialSSH(t.Context(), "host")
			if err == nil {
				stream.Close()
				t.Fatal("accepted invalid proxy greeting")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q missing %q", err, tc.want)
			}
		})
	}
}

func TestDialSSHReapsHungProcess(t *testing.T) {
	fakeSSH(t, `printf 'wist-proxy/1 "/home/user"\n%s\n' "$$"; exec /bin/sleep 15`)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, _, err := DialSSH(ctx, "host")
	if err != nil {
		t.Fatal(err)
	}
	// The pid is the first payload, in the same write as the greeting.
	var pid int
	if _, err := fmt.Fscanln(stream, &pid); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("Close waited for context timeout")
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("ssh pid %d not reaped: %v", pid, err)
	}
}

func TestDialSSHCancelGreeting(t *testing.T) {
	fakeSSH(t, `exec /bin/sleep 15`)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, _, err := DialSSH(ctx, "host")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context deadline, got %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("cancellation did not interrupt the greeting read")
	}
}
