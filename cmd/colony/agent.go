package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
)

// agentSocket is where colony-agent listens; group colony may connect, and
// what each user may run is decided by their role.
const agentSocket = "/run/colony/agent.sock"

func agentSocketPath() string {
	if v := os.Getenv("COLONY_AGENT_SOCKET"); v != "" {
		return v
	}
	return agentSocket
}

func newAgentCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "agent",
		Short: "Run the colony agent (systemd unit colony-agent): runs commands for non-root users by role",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runAgent(cmd.Context())
		},
	}
}

func runAgent(ctx context.Context) error {
	if geteuid() != 0 {
		return errors.New("colony agent must run as root")
	}
	path := agentSocketPath()
	// systemd's RuntimeDirectory makes it; under another service manager the
	// agent does. Access is decided by the socket's own mode and group.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	_ = os.Remove(path) // a stale socket from a crash
	ln, err := listenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return err
	}
	defer ln.Close()
	g, err := lookupGroup("colony")
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		return err
	}
	if err := chown(path, 0, gid); err != nil {
		return err
	}
	if err := chmod(path, 0o660); err != nil {
		return err
	}
	go func() { <-ctx.Done(); ln.Close() }()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		c, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer c.Close()
			serve(ctx, c)
		}()
	}
}

// serve runs one request: the command in a fresh command tree, its output and
// stdin streamed as frames, the role checked first and the run audited.
func serve(ctx context.Context, c *net.UnixConn) {
	start := time.Now()
	uid, err := peerUID(c)
	if err != nil {
		return
	}
	t, p, err := readFrame(c)
	if err != nil || t != frameRequest {
		return
	}
	var req request
	if err := json.Unmarshal(p, &req); err != nil {
		return
	}
	name, role := userRole(uid)
	var mu sync.Mutex
	stdout := frameWriter{&mu, c, frameStdout}
	stderr := frameWriter{&mu, c, frameStderr}
	exit := func(code int) {
		mu.Lock()
		var b [4]byte
		binary.BigEndian.PutUint32(b[:], uint32(code&0xff)) // a process exit code is one byte
		_ = writeFrame(c, frameExit, b[:])
		mu.Unlock()
	}
	entry := auditEntry{Time: start.UTC(), User: name, UID: uid, Via: "agent", Role: roleNames[role], Args: req.Args}
	defer func() {
		entry.Duration = time.Since(start).Round(time.Millisecond).String()
		audit(entry)
	}()

	root := newRootCmd(false)
	target, _, err := root.Find(req.Args)
	if err != nil {
		target = root
	}
	if need := requiredRole(target.CommandPath()); role < need {
		io.WriteString(stderr, "permission denied: "+target.CommandPath()+" needs role "+roleNames[need]+
			" (group colony-"+roleNames[need]+"); "+name+" has "+roleNames[role]+"\n")
		entry.Denied, entry.Exit = true, 77
		exit(77)
		return
	}

	// stdin frames feed the command; a closed connection (client gone,
	// Ctrl-C) cancels it.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	inR, inW := io.Pipe()
	go func() {
		defer cancel()
		for {
			t, p, err := readFrame(c)
			if err != nil {
				inW.CloseWithError(io.ErrUnexpectedEOF)
				return
			}
			switch t {
			case frameStdin:
				_, _ = inW.Write(p) // fails once the command is done: nothing reads
			case frameStdinEOF:
				inW.Close()
			}
		}
	}()
	root.SetArgs(req.Args)
	root.SetIn(inR)
	root.SetOut(stdout)
	root.SetErr(stderr)
	entry.Exit = execute(context.WithValue(ctx, cwdKey{}, req.Cwd), root, stderr)
	inR.Close() // unblocks a stdin write the command never read
	exit(entry.Exit)
}

// peerUID is the uid of the process on the other end of c, from the kernel,
// so a client cannot claim to be someone else.
func peerUID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid int
	var serr error
	if err := raw.Control(func(fd uintptr) { uid, serr = sockUIDFn(int(fd)) }); err != nil {
		return 0, err
	}
	return uid, serr
}

// forward runs args through the agent and returns the exit code.
func forward(ctx context.Context, args []string) int {
	c, err := new(net.Dialer).DialContext(ctx, "unix", agentSocketPath())
	if err != nil {
		io.WriteString(os.Stderr, "Error: colony agent not reachable ("+err.Error()+").\n"+
			"Run colony as root, or ask an admin to add you to group colony and a role group (colony-viewer, colony-ops, colony-admin).\n")
		return 1
	}
	defer c.Close()
	go func() { <-ctx.Done(); c.Close() }()
	cwd, _ := os.Getwd()
	b, _ := json.Marshal(request{Args: args, Cwd: cwd})
	_ = writeFrame(c, frameRequest, b) // a failure shows as a lost agent below
	var mu sync.Mutex
	in := os.Stdin
	go func() {
		w := frameWriter{&mu, c, frameStdin}
		if _, err := io.Copy(w, in); err == nil {
			mu.Lock()
			_ = writeFrame(c, frameStdinEOF, nil)
			mu.Unlock()
		}
	}()
	for {
		t, p, err := readFrame(c)
		if err != nil {
			if ctx.Err() != nil {
				return 130
			}
			io.WriteString(os.Stderr, "Error: lost the colony agent: "+err.Error()+"\n")
			return 1
		}
		switch t {
		case frameStdout:
			os.Stdout.Write(p)
		case frameStderr:
			os.Stderr.Write(p)
		case frameExit:
			if len(p) == 4 {
				return int(binary.BigEndian.Uint32(p))
			}
			return 1
		}
	}
}

type cwdKey struct{}

// absPath resolves p against the working directory of whoever runs the
// command: the client's when it comes through the agent.
func absPath(cmd *cobra.Command, p string) string {
	if p == "" || filepath.IsAbs(p) || strings.Contains(p, "://") { // s3://bucket/key is not a path
		return p
	}
	if cwd, ok := cmd.Context().Value(cwdKey{}).(string); ok && cwd != "" {
		return filepath.Join(cwd, p)
	}
	wd, _ := os.Getwd() // "" if unknown: p stays relative
	return filepath.Join(wd, p)
}
