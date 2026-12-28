package main

import (
	"encoding/binary"
	"errors"
	"io"
	"sync"
)

// The agent protocol: frames of one type byte, a big-endian uint32 length
// and the payload, both ways over the unix socket.
const (
	frameRequest  = 'r' // client -> agent: JSON request, first frame
	frameStdin    = 'i' // client -> agent: stdin bytes
	frameStdinEOF = 'z' // client -> agent: stdin closed
	frameStdout   = 'o' // agent -> client
	frameStderr   = 'e' // agent -> client
	frameExit     = 'x' // agent -> client: uint32 exit code, last frame
	maxFrame      = 1 << 20
)

type request struct {
	Args []string `json:"args"`
	Cwd  string   `json:"cwd"` // the client's working directory, for relative paths
}

func writeFrame(w io.Writer, t byte, p []byte) error {
	var h [5]byte
	h[0] = t
	if len(p) > maxFrame {
		return errors.New("agent protocol: frame too large")
	}
	binary.BigEndian.PutUint32(h[1:], uint32(len(p))) //nolint:gosec // len(p) <= maxFrame
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(p)
	return err
}

func readFrame(r io.Reader) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > maxFrame {
		return 0, nil, errors.New("agent protocol: frame too large")
	}
	p := make([]byte, n)
	_, err := io.ReadFull(r, p)
	return h[0], p, err
}

// frameWriter sends everything written to it as frames of one type. Writers
// of one connection share mu, as commands write from several goroutines.
type frameWriter struct {
	mu *sync.Mutex
	w  io.Writer
	t  byte
}

func (f frameWriter) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for rest := p; len(rest) > 0; {
		n := min(len(rest), maxFrame)
		if err := writeFrame(f.w, f.t, rest[:n]); err != nil {
			return len(p) - len(rest), err
		}
		rest = rest[n:]
	}
	return len(p), nil
}
