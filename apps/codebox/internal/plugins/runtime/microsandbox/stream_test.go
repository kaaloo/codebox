package microsandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	msb "github.com/superradcompany/microsandbox/sdk/go"
)

type fakeEventSource struct {
	mu      sync.Mutex
	events  []*msb.ExecEvent
	idx     int
	killed  bool
	closed  bool
	stdin   *bytes.Buffer
	blockAt int // optional index where Recv waits for ctx.Done()
}

type nopWriteCloser struct{ *bytes.Buffer }

func (nopWriteCloser) Close() error { return nil }

func (f *fakeEventSource) TakeStdin() io.WriteCloser {
	if f.stdin == nil {
		f.stdin = &bytes.Buffer{}
	}
	return nopWriteCloser{f.stdin}
}

func (f *fakeEventSource) Recv(ctx context.Context) (*msb.ExecEvent, error) {
	f.mu.Lock()
	idx := f.idx
	if f.blockAt > 0 && idx == f.blockAt {
		f.mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if idx >= len(f.events) {
		f.mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ev := f.events[idx]
	f.idx++
	f.mu.Unlock()
	return ev, nil
}

func (f *fakeEventSource) Kill(_ context.Context) error {
	f.mu.Lock()
	f.killed = true
	f.mu.Unlock()
	return nil
}

func (f *fakeEventSource) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func TestEventBidirectionalStreamRelaysStdioAndExitCode(t *testing.T) {
	t.Parallel()

	src := &fakeEventSource{
		events: []*msb.ExecEvent{
			{Kind: msb.ExecEventStarted},
			{Kind: msb.ExecEventStdout, Data: []byte("hello ")},
			{Kind: msb.ExecEventStderr, Data: []byte("warn\n")},
			{Kind: msb.ExecEventStdout, Data: []byte("world\n")},
			{Kind: msb.ExecEventExited, ExitCode: 0},
			{Kind: msb.ExecEventDone},
		},
	}

	stream := newEventBidirectionalStream(src)
	if _, err := stream.Stdin().Write([]byte(`{"jsonrpc":"2.0"}` + "\n")); err != nil {
		t.Fatalf("stdin write: %v", err)
	}
	if err := stream.Stdin().Close(); err != nil {
		t.Fatalf("stdin close: %v", err)
	}

	var stdout, stderr bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(&stdout, stream.Stdout()) }()
	go func() { defer wg.Done(); _, _ = io.Copy(&stderr, stream.Stderr()) }()

	code, err := stream.Wait(context.Background())
	wg.Wait()
	if err != nil || code != 0 {
		t.Fatalf("Wait() = (%d, %v), want (0, nil)", code, err)
	}
	if stdout.String() != "hello world\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if stderr.String() != "warn\n" {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if src.stdin.String() != "{\"jsonrpc\":\"2.0\"}\n" {
		t.Fatalf("stdin captured = %q", src.stdin.String())
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
	if !src.closed {
		t.Fatal("expected underlying source closed")
	}
}

func TestEventBidirectionalStreamCloseUnblocksBlockedPump(t *testing.T) {
	t.Parallel()

	src := &fakeEventSource{
		events: []*msb.ExecEvent{
			{Kind: msb.ExecEventStarted},
		},
		blockAt: 1,
	}
	stream := newEventBidirectionalStream(src)
	if err := stream.Kill(context.Background()); err != nil {
		t.Fatalf("Kill(): %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- stream.Close() }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close(): %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close() deadlocked on blocked Recv")
	}
	if !src.killed || !src.closed {
		t.Fatalf("expected killed and closed, got killed=%v closed=%v", src.killed, src.closed)
	}

	// Done without Exited must fail closed.
	badSrc := &fakeEventSource{
		events: []*msb.ExecEvent{{Kind: msb.ExecEventDone}},
	}
	badStream := newEventBidirectionalStream(badSrc)
	defer func() { _ = badStream.Close() }()
	if _, err := badStream.Wait(context.Background()); err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("expected error on Done without Exited, got %v", err)
	}
}
