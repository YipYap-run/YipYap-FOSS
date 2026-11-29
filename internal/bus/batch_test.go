package bus

import (
	"context"
	"testing"
	"time"
)

func TestFallbackAsyncOnChannelBus(t *testing.T) {
	b := NewChannel()
	defer func() { _ = b.Close() }()

	received := make(chan string, 1)
	if err := b.Subscribe("s", func(_ context.Context, _ string, data []byte) error {
		received <- string(data)
		return nil
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	done := make(chan error, 1)
	if err := PublishDurableAsync(b, "s", []byte("hi"), "id", nil, func(err error) { done <- err }); err != nil {
		t.Fatalf("PublishDurableAsync: %v", err)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("done: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("done not called")
	}
	select {
	case got := <-received:
		if got != "hi" {
			t.Fatalf("got %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("message not delivered")
	}
}

func TestFallbackBatchOnChannelBusDeliversOneElementBatches(t *testing.T) {
	b := NewChannel()
	defer func() { _ = b.Close() }()

	sizes := make(chan int, 1)
	err := PullSubscribeBatch(b, "s", "c", func(_ context.Context, msgs []*Msg) error {
		sizes <- len(msgs)
		return nil
	})
	if err != nil {
		t.Fatalf("PullSubscribeBatch: %v", err)
	}
	if err := b.Publish(context.Background(), "s", []byte("x")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	select {
	case n := <-sizes:
		if n != 1 {
			t.Fatalf("batch size = %d, want 1", n)
		}
	case <-time.After(time.Second):
		t.Fatal("handler not called")
	}
}
