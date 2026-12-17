package core

import (
	"context"
	"testing"
	"time"
)

func rec(size int) Record { return Record{Size: size} }

func TestMemQueueBoundedAndDrop(t *testing.T) {
	q := NewMemQueue(100, nil)
	for i := 0; i < 10; i++ {
		if !q.Push(rec(10)) {
			t.Fatalf("push %d refused", i)
		}
	}
	if q.Push(rec(1)) {
		t.Fatal("push over the limit accepted")
	}
	if q.Len() != 10 || q.Bytes() != 100 {
		t.Fatalf("len=%d bytes=%d", q.Len(), q.Bytes())
	}
}

func TestMemQueuePopBatchLimits(t *testing.T) {
	q := NewMemQueue(1<<20, nil)
	for i := 0; i < 25; i++ {
		q.Push(rec(10))
	}
	b, ok := q.PopBatch(context.Background(), 10, 1<<20, time.Hour)
	if !ok || len(b) != 10 {
		t.Fatalf("count limit: %d %v", len(b), ok)
	}
	b, _ = q.PopBatch(context.Background(), 100, 35, time.Hour)
	if len(b) != 3 {
		t.Fatalf("byte limit: %d", len(b))
	}
	if q.Len() != 12 || q.Bytes() != 120 {
		t.Fatalf("len=%d bytes=%d", q.Len(), q.Bytes())
	}
}

func TestMemQueueLinger(t *testing.T) {
	q := NewMemQueue(1<<20, nil)
	q.Push(rec(1))
	start := time.Now()
	b, ok := q.PopBatch(context.Background(), 10, 1<<20, 50*time.Millisecond)
	if !ok || len(b) != 1 {
		t.Fatalf("got %d %v", len(b), ok)
	}
	if d := time.Since(start); d < 40*time.Millisecond {
		t.Fatalf("returned before linger: %v", d)
	}
}

func TestMemQueueWaitsForFirstRecord(t *testing.T) {
	q := NewMemQueue(1<<20, nil)
	go func() { time.Sleep(20 * time.Millisecond); q.Push(rec(1)) }()
	b, ok := q.PopBatch(context.Background(), 1, 1<<20, time.Hour)
	if !ok || len(b) != 1 {
		t.Fatalf("got %d %v", len(b), ok)
	}
}

func TestMemQueueCloseDrains(t *testing.T) {
	q := NewMemQueue(1<<20, nil)
	for i := 0; i < 5; i++ {
		q.Push(rec(1))
	}
	q.Close()
	if q.Push(rec(1)) {
		t.Fatal("push after close accepted")
	}
	b, ok := q.PopBatch(context.Background(), 3, 1<<20, time.Hour) // no linger after close
	if !ok || len(b) != 3 {
		t.Fatalf("got %d %v", len(b), ok)
	}
	b, ok = q.PopBatch(context.Background(), 3, 1<<20, time.Hour)
	if !ok || len(b) != 2 {
		t.Fatalf("got %d %v", len(b), ok)
	}
	if _, ok = q.PopBatch(context.Background(), 3, 1<<20, time.Hour); ok {
		t.Fatal("closed and empty must report !ok")
	}
}

func TestMemQueueContextCancel(t *testing.T) {
	q := NewMemQueue(1<<20, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, ok := q.PopBatch(ctx, 1, 1, time.Hour); ok {
		t.Fatal("expected !ok on cancel")
	}
}
