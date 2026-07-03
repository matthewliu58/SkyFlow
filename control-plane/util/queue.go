package util

import (
	"container/list"
	"log/slog"
	"sync"
)

// ----------------------- FixedQueue -----------------------
// Thread-safe fixed-size queue with automatic oldest element eviction
type FixedQueue struct {
	list   *list.List
	size   int
	mu     sync.Mutex
	logger *slog.Logger
}

// NewFixedQueue creates a fixed-size queue
func NewFixedQueue(size int, logger *slog.Logger) *FixedQueue {
	if size <= 0 {
		panic("size must be greater than 0")
	}
	return &FixedQueue{
		list:   list.New(),
		size:   size,
		logger: logger,
	}
}

// Push enqueues element, evicts oldest if full
func (q *FixedQueue) Push(value interface{}) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.list.Len() >= q.size {
		q.list.Remove(q.list.Front())
	}
	q.list.PushBack(value)
}

// Pop dequeues the oldest element
func (q *FixedQueue) Pop() interface{} {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.list.Len() == 0 {
		return nil
	}
	e := q.list.Front()
	q.list.Remove(e)
	return e.Value
}

func (q *FixedQueue) Latest() interface{} {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.list.Len() == 0 {
		return nil
	}
	return q.list.Back().Value
}

// Len returns current queue length
func (q *FixedQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.list.Len()
}

// Print prints queue contents
func (q *FixedQueue) Print(pre string) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for e := q.list.Front(); e != nil; e = e.Next() {
		q.logger.Info("Queue", slog.String("pre", pre), slog.Any("data", e.Value))
	}
}

// SnapshotLatestFirst returns slice of all elements (latest to oldest)
func (q *FixedQueue) SnapshotLatestFirst() []interface{} {
	q.mu.Lock()
	defer q.mu.Unlock()

	arr := make([]interface{}, 0, q.list.Len())
	for e := q.list.Back(); e != nil; e = e.Prev() {
		arr = append(arr, e.Value)
	}
	return arr
}
