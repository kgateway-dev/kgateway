package threadsafe

import (
"fmt"
"io"
"sync"
"testing"
)

func TestBufferOperations(t *testing.T) {
var buf Buffer

if got := buf.Len(); got != 0 {
t.Fatalf("expected initial Len() = 0, got %d", got)
}
if got := buf.String(); got != "" {
t.Fatalf("expected initial String() = %q, got %q", "", got)
}

// Reading from an empty buffer should return io.EOF.
empty := make([]byte, 4)
n, err := buf.Read(empty)
if n != 0 || err != io.EOF {
t.Fatalf("expected Read on empty buffer to return (0, io.EOF), got (%d, %v)", n, err)
}

// Write data and verify Len, String, and Bytes.
input := "hello kgateway"
n, err = buf.Write([]byte(input))
if err != nil {
t.Fatalf("unexpected Write error: %v", err)
}
if n != len(input) {
t.Fatalf("expected Write length %d, got %d", len(input), n)
}
if got := buf.Len(); got != len(input) {
t.Fatalf("expected Len() = %d, got %d", len(input), got)
}
if got := buf.String(); got != input {
t.Fatalf("expected String() = %q, got %q", input, got)
}
if got := string(buf.Bytes()); got != input {
t.Fatalf("expected Bytes() = %q, got %q", input, got)
}

// Partial read.
part := make([]byte, 5)
n, err = buf.Read(part)
if err != nil {
t.Fatalf("unexpected Read error: %v", err)
}
if n != 5 || string(part) != "hello" {
t.Fatalf("expected Read to return (5, %q), got (%d, %q)", "hello", n, string(part))
}
if got := buf.String(); got != " kgateway" {
t.Fatalf("expected remaining buffer %q, got %q", " kgateway", got)
}

// Reset buffer.
buf.Reset()
if got := buf.Len(); got != 0 {
t.Fatalf("expected Len() = 0 after Reset(), got %d", got)
}
if got := buf.String(); got != "" {
t.Fatalf("expected empty String() after Reset(), got %q", got)
}
}

func TestBufferConcurrentAccess(t *testing.T) {
var buf Buffer
const goroutines = 20
const writesPerGoroutine = 50

var wg sync.WaitGroup
wg.Add(goroutines)

for i := 0; i < goroutines; i++ {
go func(id int) {
defer wg.Done()
for j := 0; j < writesPerGoroutine; j++ {
msg := fmt.Sprintf("g%d-m%d\n", id, j)
if _, err := buf.Write([]byte(msg)); err != nil {
t.Errorf("concurrent Write failed: %v", err)
}
_ = buf.Len()
}
}(i)
}

wg.Wait()

if buf.Len() == 0 {
t.Fatal("expected buffer to contain data after concurrent writes")
}
}