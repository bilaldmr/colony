package main

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	for _, p := range [][]byte{nil, []byte("hello"), bytes.Repeat([]byte{'x'}, maxFrame)} {
		var b bytes.Buffer
		if err := writeFrame(&b, frameStdout, p); err != nil {
			t.Fatal(err)
		}
		typ, got, err := readFrame(&b)
		if err != nil || typ != frameStdout || !bytes.Equal(got, p) {
			t.Errorf("round trip of %d bytes: type %q err %v equal %v", len(p), typ, err, bytes.Equal(got, p))
		}
	}
}

func TestWriteFrameTooLarge(t *testing.T) {
	var b bytes.Buffer
	if err := writeFrame(&b, frameStdin, make([]byte, maxFrame+1)); err == nil {
		t.Fatal("want error")
	}
	if b.Len() != 0 {
		t.Errorf("wrote %d bytes of a refused frame", b.Len())
	}
}

func TestReadFrameTooLarge(t *testing.T) {
	// a header announcing maxFrame+1 bytes is refused before allocating
	h := []byte{frameStdin, 0, 0x10, 0, 1}
	if _, _, err := readFrame(bytes.NewReader(h)); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("err = %v", err)
	}
}

func TestReadFrameTruncated(t *testing.T) {
	if _, _, err := readFrame(bytes.NewReader(nil)); err == nil {
		t.Error("empty: want error")
	}
	if _, _, err := readFrame(bytes.NewReader([]byte{frameStdin, 0, 0})); err == nil {
		t.Error("short header: want error")
	}
	if _, _, err := readFrame(bytes.NewReader([]byte{frameStdin, 0, 0, 0, 5, 'a'})); err == nil {
		t.Error("short payload: want error")
	}
}

type failWriter struct{ after int }

func (f *failWriter) Write(p []byte) (int, error) {
	if f.after == 0 {
		return 0, errors.New("boom")
	}
	f.after--
	return len(p), nil
}

func TestWriteFrameWriteErrors(t *testing.T) {
	if err := writeFrame(&failWriter{0}, frameStdin, []byte("a")); err == nil {
		t.Error("header failure not reported")
	}
	if err := writeFrame(&failWriter{1}, frameStdin, []byte("a")); err == nil {
		t.Error("payload failure not reported")
	}
}

func TestFrameWriterChunks(t *testing.T) {
	var b bytes.Buffer
	var mu sync.Mutex
	w := frameWriter{&mu, &b, frameStdout}
	data := bytes.Repeat([]byte("ab"), maxFrame) // 2 * maxFrame: two full frames
	data = append(data, 'z')                     // and a third of one byte
	n, err := w.Write(data)
	if err != nil || n != len(data) {
		t.Fatalf("Write = %d, %v", n, err)
	}
	var got []byte
	var sizes []int
	for b.Len() > 0 {
		typ, p, err := readFrame(&b)
		if err != nil || typ != frameStdout {
			t.Fatal(typ, err)
		}
		sizes = append(sizes, len(p))
		got = append(got, p...)
	}
	if !bytes.Equal(got, data) {
		t.Error("payload altered")
	}
	if len(sizes) != 3 || sizes[0] != maxFrame || sizes[1] != maxFrame || sizes[2] != 1 {
		t.Errorf("frame sizes = %v", sizes)
	}
}

func TestFrameWriterError(t *testing.T) {
	var mu sync.Mutex
	w := frameWriter{&mu, &failWriter{0}, frameStderr}
	if n, err := w.Write([]byte("x")); err == nil || n != 0 {
		t.Errorf("Write = %d, %v", n, err)
	}
}

func TestFrameWriterConcurrent(t *testing.T) {
	var b bytes.Buffer
	var mu sync.Mutex
	out, errw := frameWriter{&mu, &b, frameStdout}, frameWriter{&mu, &b, frameStderr}
	var wg sync.WaitGroup
	const writers, each = 8, 50
	for i := range writers {
		w := out
		if i%2 == 1 {
			w = errw
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			msg := []byte(strings.Repeat(strconv.Itoa(i), 100))
			for range each {
				_, _ = w.Write(msg)
			}
		}()
	}
	wg.Wait()
	count := 0
	for b.Len() > 0 {
		typ, p, err := readFrame(&b)
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != 100 || strings.Trim(string(p), string(p[:1])) != "" {
			t.Fatalf("interleaved frame %q", p)
		}
		if (typ == frameStdout) != ((p[0]-'0')%2 == 0) {
			t.Fatalf("frame type %q for writer %q", typ, p[:1])
		}
		count++
	}
	if count != writers*each {
		t.Errorf("frames = %d", count)
	}
}
