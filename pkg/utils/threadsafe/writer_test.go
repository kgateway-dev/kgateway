package threadsafe

import (
	"bytes"
	"io"
	"slices"
	"sync"
	"testing"
)

func TestWriterWrapperWrite(t *testing.T) {
	var buf bytes.Buffer
	w := &WriterWrapper{W: &buf}
	data := []byte("hello")
	n, err := w.Write(data)
	if err != nil || n != len(data) {
		t.Fatalf("Write() = (%d, %v), want (%d, nil)", n, err, len(data))
	}
	if !bytes.Equal(buf.Bytes(), data) {
		t.Errorf("wrote %q, want %q", buf.Bytes(), data)
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) {
	return len(p) / 2, io.ErrShortWrite
}

func TestWriterWrapperShortWrite(t *testing.T) {
	w := &WriterWrapper{W: shortWriter{}}
	n, err := w.Write([]byte("abcd"))
	if n != 2 || err != io.ErrShortWrite {
		t.Errorf("Write() = (%d, %v), want (2, %v)", n, err, io.ErrShortWrite)
	}
}

func TestWriterWrapperConcurrentWrites(t *testing.T) {
	var buf bytes.Buffer
	w := &WriterWrapper{W: &buf}
	const input = "abcdefghijklmnopqrstuvwxyz"
	var wg sync.WaitGroup
	for i := range len(input) {
		wg.Go(func() {
			n, err := w.Write([]byte{input[i]})
			if err != nil || n != 1 {
				t.Errorf("Write() = (%d, %v), want (1, nil)", n, err)
			}
		})
	}
	wg.Wait()

	// Writes may arrive in any order, but each byte must appear exactly once.
	got := buf.Bytes()
	slices.Sort(got)
	if string(got) != input {
		t.Errorf("sorted output = %q, want %q", got, input)
	}
}
