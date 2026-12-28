package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

// fakeAgent listens on a socket (COLONY_AGENT_SOCKET) and hands each
// connection to handle.
func fakeAgent(t *testing.T, handle func(c net.Conn)) {
	t.Helper()
	sock := filepath.Join(sockDir(t), "a.sock")
	ln, err := new(net.ListenConfig).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	t.Setenv("COLONY_AGENT_SOCKET", sock)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); handle(c) }()
		}
	}()
}

// capture swaps os.Stdout, os.Stderr and os.Stdin around f.
func capture(t *testing.T, stdin string, f func()) (stdout, stderr string) {
	t.Helper()
	oldOut, oldErr, oldIn := os.Stdout, os.Stderr, os.Stdin
	t.Cleanup(func() { os.Stdout, os.Stderr, os.Stdin = oldOut, oldErr, oldIn })
	ow, er := newPipe(t)
	ew, ee := newPipe(t)
	iw, ir := newPipe(t)
	_, _ = io.WriteString(iw, stdin)
	iw.Close()
	os.Stdout, os.Stderr, os.Stdin = ow, ew, ir
	outc, errc := make(chan string), make(chan string)
	go func() { b, _ := io.ReadAll(er); outc <- string(b) }()
	go func() { b, _ := io.ReadAll(ee); errc <- string(b) }()
	f()
	os.Stdout, os.Stderr, os.Stdin = oldOut, oldErr, oldIn
	ow.Close()
	ew.Close()
	return <-outc, <-errc
}

func newPipe(t *testing.T) (w, r *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return w, r
}

func exitFrame(c net.Conn, code uint32) {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], code)
	_ = writeFrame(c, frameExit, b[:])
}

func TestAgentSocketPath(t *testing.T) {
	t.Setenv("COLONY_AGENT_SOCKET", "")
	if agentSocketPath() != agentSocket {
		t.Error("default socket")
	}
	t.Setenv("COLONY_AGENT_SOCKET", "/x/y.sock")
	if agentSocketPath() != "/x/y.sock" {
		t.Error("env override")
	}
}

func TestForwardRelaysOutputAndExit(t *testing.T) {
	gotc := make(chan request, 1)
	stdinc := make(chan string, 1)
	fakeAgent(t, func(c net.Conn) {
		typ, p, err := readFrame(c)
		if err != nil || typ != frameRequest {
			return
		}
		var got request
		_ = json.Unmarshal(p, &got)
		gotc <- got
		var stdin strings.Builder
		for { // stdin until its EOF frame
			typ, p, err := readFrame(c)
			if err != nil {
				return
			}
			if typ == frameStdinEOF {
				break
			}
			stdin.Write(p)
		}
		stdinc <- stdin.String()
		_ = writeFrame(c, frameStdout, []byte("out"))
		_ = writeFrame(c, frameStderr, []byte("err"))
		_ = writeFrame(c, 'q', []byte("unknown frame types are ignored"))
		exitFrame(c, 3)
	})
	var code int
	stdout, stderr := capture(t, "piped input", func() { code = forward(t.Context(), []string{"site", "list"}) })
	if code != 3 || stdout != "out" || stderr != "err" {
		t.Errorf("code %d stdout %q stderr %q", code, stdout, stderr)
	}
	wd, _ := os.Getwd()
	got := <-gotc
	if strings.Join(got.Args, " ") != "site list" || got.Cwd != wd {
		t.Errorf("request = %+v", got)
	}
	if s := <-stdinc; s != "piped input" {
		t.Errorf("agent received stdin %q", s)
	}
}

func TestForwardBadExitFrame(t *testing.T) {
	fakeAgent(t, func(c net.Conn) {
		_, _, _ = readFrame(c)
		_ = writeFrame(c, frameExit, []byte{1})
	})
	var code int
	capture(t, "", func() { code = forward(t.Context(), nil) })
	if code != 1 {
		t.Errorf("code = %d", code)
	}
}

func TestForwardLostAgent(t *testing.T) {
	fakeAgent(t, func(c net.Conn) { _, _, _ = readFrame(c) }) // hangs up without an exit frame
	var code int
	_, stderr := capture(t, "", func() { code = forward(t.Context(), nil) })
	if code != 1 || !strings.Contains(stderr, "lost the colony agent") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}

func TestForwardNotReachable(t *testing.T) {
	t.Setenv("COLONY_AGENT_SOCKET", filepath.Join(sockDir(t), "none.sock"))
	var code int
	_, stderr := capture(t, "", func() { code = forward(t.Context(), nil) })
	if code != 1 || !strings.Contains(stderr, "colony agent not reachable") || !strings.Contains(stderr, "colony-viewer") {
		t.Errorf("code %d stderr %q", code, stderr)
	}
}

func TestForwardCancelled(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	fakeAgent(t, func(c net.Conn) { _, _, _ = readFrame(c); <-release })
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	var code int
	capture(t, "", func() { code = forward(ctx, nil) })
	if code != 130 {
		t.Errorf("code = %d, want 130", code)
	}
}

func TestForwardRequestWriteFails(t *testing.T) {
	// an agent that closes at once: the write of the request or the read fails, never a hang
	fakeAgent(t, func(c net.Conn) {})
	var code int
	capture(t, "", func() { code = forward(t.Context(), nil) })
	if code != 1 {
		t.Errorf("code = %d", code)
	}
}

func TestAbsPath(t *testing.T) {
	ctx := context.WithValue(t.Context(), cwdKey{}, "/client/dir")
	withCwd := &cobra.Command{}
	withCwd.SetContext(ctx)
	plain := &cobra.Command{}
	plain.SetContext(t.Context())
	emptyCwd := &cobra.Command{}
	emptyCwd.SetContext(context.WithValue(t.Context(), cwdKey{}, ""))
	wd, _ := os.Getwd()

	for _, tc := range []struct {
		cmd  *cobra.Command
		in   string
		want string
	}{
		{withCwd, "", ""},
		{withCwd, "/abs/file", "/abs/file"},
		{withCwd, "rel/file", "/client/dir/rel/file"},
		{withCwd, "../up", "/client/up"},
		{plain, "rel", filepath.Join(wd, "rel")},
		{emptyCwd, "rel", filepath.Join(wd, "rel")},
		{plain, "/abs", "/abs"},
	} {
		if got := absPath(tc.cmd, tc.in); got != tc.want {
			t.Errorf("absPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAgentCmdArgs(t *testing.T) {
	cmd := newAgentCmd()
	if err := cmd.Args(cmd, []string{"x"}); err == nil {
		t.Error("agent takes no arguments")
	}
}

func TestRunAgentRefusesToStart(t *testing.T) {
	t.Setenv("COLONY_AGENT_SOCKET", filepath.Join(sockDir(t), "agent.sock"))
	err := runAgent(t.Context())
	if err == nil {
		t.Fatal("want error: not root, or no group colony in the test environment")
	}
	if os.Geteuid() != 0 && !strings.Contains(err.Error(), "must run as root") {
		t.Errorf("err = %v", err)
	}
}

// sockDir is a short temporary directory: macOS limits socket paths to 104 bytes.
func sockDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "cs") //nolint:usetesting // t.TempDir is too long for a socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}
