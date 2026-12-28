package main

import (
	"encoding/binary"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// agentConn runs serve for one connection over a real unix socket and returns
// the client end; done is closed when serve returns.
func agentConn(t *testing.T) (c *net.UnixConn, done chan struct{}) {
	t.Helper()
	redirectAudit(t)
	old := cfgPath
	cfgPath = filepath.Join(sockDir(t), "missing.yaml")
	t.Cleanup(func() { cfgPath = old })
	sock := filepath.Join(sockDir(t), "agent.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	done = make(chan struct{})
	go func() {
		defer close(done)
		s, err := ln.AcceptUnix()
		if err != nil {
			return
		}
		defer s.Close()
		serve(t.Context(), s)
	}()
	c, err = net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	return c, done
}

func sendRequest(t *testing.T, c net.Conn, args ...string) {
	t.Helper()
	b, _ := json.Marshal(request{Args: args, Cwd: "/"})
	if err := writeFrame(c, frameRequest, b); err != nil {
		t.Fatal(err)
	}
}

// collect reads frames up to the exit frame.
func collect(t *testing.T, c net.Conn) (stdout, stderr string, exit int) {
	t.Helper()
	var o, e strings.Builder
	for {
		typ, p, err := readFrame(c)
		if err != nil {
			t.Fatalf("reading reply: %v (stdout %q stderr %q)", err, o.String(), e.String())
		}
		switch typ {
		case frameStdout:
			o.Write(p)
		case frameStderr:
			e.Write(p)
		case frameExit:
			if len(p) != 4 {
				t.Fatalf("exit frame of %d bytes", len(p))
			}
			return o.String(), e.String(), int(binary.BigEndian.Uint32(p))
		}
	}
}

func lastAudit(t *testing.T) auditEntry {
	t.Helper()
	b, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var e auditEntry
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func waitDone(t *testing.T, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return")
	}
}

func TestPeerUID(t *testing.T) {
	a, b := net.UnixConn{}, net.UnixConn{}
	_, _ = a, b
	sock := filepath.Join(sockDir(t), "s")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		c, _ := ln.AcceptUnix()
		if c != nil {
			defer c.Close()
			time.Sleep(200 * time.Millisecond)
		}
	}()
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	uid, err := peerUID(c)
	if err != nil || uid != os.Getuid() {
		t.Errorf("peerUID = %d, %v; want %d", uid, err, os.Getuid())
	}
	c.Close()
	if _, err := peerUID(c); err == nil {
		t.Error("closed conn: want error")
	}
}

func TestServeDenied(t *testing.T) {
	asRole(t, "none")
	c, done := agentConn(t)
	sendRequest(t, c, "drush", "site", "--", "status")
	_, stderr, exit := collect(t, c)
	waitDone(t, done)
	if exit != 77 {
		t.Errorf("exit = %d, want 77", exit)
	}
	if !strings.Contains(stderr, "permission denied: colony drush needs role admin (group colony-admin)") {
		t.Errorf("stderr = %q", stderr)
	}
	e := lastAudit(t)
	if !e.Denied || e.Exit != 77 || e.Via != "agent" || e.UID != os.Getuid() || e.Args[0] != "drush" {
		t.Errorf("audit = %+v", e)
	}
}

func TestServeDeniedUnknownCommand(t *testing.T) {
	asRole(t, "none")
	c, done := agentConn(t)
	sendRequest(t, c, "frobnicate")
	_, stderr, exit := collect(t, c)
	waitDone(t, done)
	if exit != 77 || !strings.Contains(stderr, "colony needs role viewer") || !strings.Contains(stderr, "has none") {
		t.Errorf("exit %d stderr %q", exit, stderr)
	}
}

func TestServeAllowed(t *testing.T) {
	asRole(t, "viewer")
	c, done := agentConn(t)
	sendRequest(t, c, "version")
	stdout, _, exit := collect(t, c)
	waitDone(t, done)
	if exit != 0 || stdout != version+"\n" {
		t.Errorf("exit %d stdout %q", exit, stdout)
	}
	e := lastAudit(t)
	if e.Denied || e.Exit != 0 || e.Role == "" || e.Via != "agent" || e.Duration == "" {
		t.Errorf("audit = %+v", e)
	}
}

func TestServeUnknownCommandFails(t *testing.T) {
	asRole(t, "viewer")
	c, done := agentConn(t)
	sendRequest(t, c, "frobnicate")
	_, stderr, exit := collect(t, c)
	waitDone(t, done)
	if exit != 1 || !strings.Contains(stderr, "unknown command") {
		t.Errorf("exit %d stderr %q", exit, stderr)
	}
}

func TestServeLocalOnlyCommandsAreNotServed(t *testing.T) {
	asRole(t, "viewer")
	for _, cmd := range []string{"init", "agent"} {
		c, done := agentConn(t)
		sendRequest(t, c, cmd)
		_, stderr, exit := collect(t, c)
		waitDone(t, done)
		if exit != 1 || !strings.Contains(stderr, "unknown command") {
			t.Errorf("%s: exit %d stderr %q", cmd, exit, stderr)
		}
	}
}

func TestServeStdinStreaming(t *testing.T) {
	asRole(t, "admin")
	cases := []struct {
		name  string
		send  func(c net.Conn)
		want  string
		other string
	}{
		{"match", func(c net.Conn) {
			_ = writeFrame(c, frameStdin, []byte("fo"))
			_ = writeFrame(c, frameStdin, []byte("o\n"))
		}, "colony init first", "aborted"},
		{"mismatch", func(c net.Conn) { _ = writeFrame(c, frameStdin, []byte("bar\n")) }, "aborted: name did not match", "colony init"},
		{"eof", func(c net.Conn) { _ = writeFrame(c, frameStdinEOF, nil) }, "aborted: name did not match", "colony init"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, done := agentConn(t)
			sendRequest(t, c, "site", "delete", "foo")
			tc.send(c)
			_, stderr, exit := collect(t, c)
			waitDone(t, done)
			if exit != 1 || !strings.Contains(stderr, tc.want) || strings.Contains(stderr, tc.other) {
				t.Errorf("exit %d stderr %q", exit, stderr)
			}
			if !strings.Contains(stderr, "Type the name to confirm") {
				t.Errorf("no prompt in %q", stderr)
			}
		})
	}
}

func TestServeClientDisconnectCancels(t *testing.T) {
	asRole(t, "admin")
	c, done := agentConn(t)
	sendRequest(t, c, "site", "delete", "foo") // waits on stdin
	time.Sleep(100 * time.Millisecond)
	c.Close()
	waitDone(t, done)
	if e := lastAudit(t); e.Exit != 1 {
		t.Errorf("audit = %+v", e)
	}
}

func TestServeIgnoresBadRequests(t *testing.T) {
	for name, send := range map[string]func(c net.Conn){
		"wrong first frame": func(c net.Conn) { _ = writeFrame(c, frameStdin, []byte("x")) },
		"bad json":          func(c net.Conn) { _ = writeFrame(c, frameRequest, []byte("{")) },
		"hangs up":          func(c net.Conn) { c.Close() },
		"oversized frame":   func(c net.Conn) { _, _ = c.Write([]byte{frameRequest, 0xff, 0xff, 0xff, 0xff}) },
	} {
		t.Run(name, func(t *testing.T) {
			c, done := agentConn(t)
			send(c)
			waitDone(t, done)
			if _, err := os.Stat(auditPath); err == nil {
				t.Error("a request that never parsed was audited as a command")
			}
		})
	}
}
