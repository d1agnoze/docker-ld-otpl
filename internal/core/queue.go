package core

import (
	"context"
	"sync"
	"time"
)

// Queue buffers records between the reader and the sender. Push never blocks.
// A disk-backed (WAL) queue can implement it later.
type Queue interface {
	// Push adds a record. It returns false, without blocking, when the queue is full or closed.
	Push(Record) bool
	// PopBatch waits for at least one record, then up to linger for the batch to fill, and
	// returns at most maxRecords records and about maxBytes bytes (always at least one record).
	// After Close it returns what is left without waiting; ok is false once the queue is
	// closed and empty, or ctx is done.
	PopBatch(ctx context.Context, maxRecords, maxBytes int, linger time.Duration) (batch []Record, ok bool)
	// Close stops accepting records. Records already queued can still be popped.
	Close()
	Len() int
	Bytes() int
}

// MemQueue is a Queue in memory, bounded in bytes. It allocates as it grows, so an idle
// container costs next to nothing.
type MemQueue struct {
	maxBytes int
	notify   chan struct{}
	onChange func(records, bytes int)

	mu     sync.Mutex
	items  []Record
	head   int
	bytes  int
	closed bool
}

// NewMemQueue returns a queue holding at most maxBytes of records. onChange, if set, is called
// with the new size after every change, for metrics.
func NewMemQueue(maxBytes int, onChange func(records, bytes int)) *MemQueue {
	return &MemQueue{maxBytes: maxBytes, notify: make(chan struct{}, 1), onChange: onChange}
}

func (q *MemQueue) Push(r Record) bool {
	q.mu.Lock()
	if q.closed || q.bytes+r.Size > q.maxBytes {
		q.mu.Unlock()
		return false
	}
	q.items = append(q.items, r)
	q.bytes += r.Size
	n, b := len(q.items)-q.head, q.bytes
	q.mu.Unlock()
	q.changed(n, b)
	select {
	case q.notify <- struct{}{}:
	default:
	}
	return true
}

func (q *MemQueue) PopBatch(ctx context.Context, maxRecords, maxBytes int, linger time.Duration) ([]Record, bool) {
	// Wait for the first record.
	for {
		q.mu.Lock()
		n, closed := len(q.items)-q.head, q.closed
		q.mu.Unlock()
		if n > 0 {
			break
		}
		if closed {
			return nil, false
		}
		select {
		case <-q.notify:
		case <-ctx.Done():
			return nil, false
		}
	}
	// Wait for the batch to fill, or linger to pass.
	timer := time.NewTimer(linger)
	defer timer.Stop()
	for {
		q.mu.Lock()
		full := len(q.items)-q.head >= maxRecords || q.bytes >= maxBytes || q.closed
		q.mu.Unlock()
		if full {
			break
		}
		select {
		case <-q.notify:
			continue
		case <-timer.C:
		case <-ctx.Done():
		}
		break
	}
	return q.take(maxRecords, maxBytes), true
}

func (q *MemQueue) take(maxRecords, maxBytes int) []Record {
	q.mu.Lock()
	end, size := q.head, 0
	for end < len(q.items) && end-q.head < maxRecords {
		s := q.items[end].Size
		if end > q.head && size+s > maxBytes {
			break
		}
		size += s
		end++
	}
	batch := make([]Record, end-q.head)
	copy(batch, q.items[q.head:end])
	clear(q.items[q.head:end]) // drop references so the GC can free them
	q.head = end
	q.bytes -= size
	if q.head == len(q.items) {
		q.items, q.head = q.items[:0], 0
		if cap(q.items) > 4096 { // shrink after a burst
			q.items = nil
		}
	} else if q.head > len(q.items)/2 {
		n := copy(q.items, q.items[q.head:])
		clear(q.items[n:])
		q.items, q.head = q.items[:n], 0
	}
	n, b := len(q.items)-q.head, q.bytes
	q.mu.Unlock()
	q.changed(n, b)
	return batch
}

func (q *MemQueue) Close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *MemQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items) - q.head
}

func (q *MemQueue) Bytes() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.bytes
}

func (q *MemQueue) changed(n, b int) {
	if q.onChange != nil {
		q.onChange(n, b)
	}
}
