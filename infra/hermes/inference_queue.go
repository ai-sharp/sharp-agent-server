package hermes

import (
	"context"
	"errors"
	"sync"
)

type inferencePriority int

const (
	voicePriority inferencePriority = iota
	interactivePriority
	metadataPriority
)

var errInferenceBusy = errors.New("local model queue is full")

type inferenceWaiter struct {
	ctx     context.Context
	ready   chan struct{}
	granted bool
}

type inferenceQueue struct {
	mu      sync.Mutex
	active  bool
	pending [3][]*inferenceWaiter
}

func (q *inferenceQueue) acquire(ctx context.Context, priority inferencePriority) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.mu.Lock()
	if !q.active {
		q.active = true
		q.mu.Unlock()
		return q.release, nil
	}
	waiting := q.pending[priority]
	live := waiting[:0]
	for _, pending := range waiting {
		if pending.ctx.Err() == nil {
			live = append(live, pending)
		}
	}
	clear(waiting[len(live):])
	q.pending[priority] = live
	if len(live) >= [...]int{4, 8, 2}[priority] {
		q.mu.Unlock()
		return nil, errInferenceBusy
	}
	waiter := &inferenceWaiter{ctx: ctx, ready: make(chan struct{})}
	q.pending[priority] = append(live, waiter)
	q.mu.Unlock()
	select {
	case <-waiter.ready:
		if err := ctx.Err(); err != nil {
			q.release()
			return nil, err
		}
		return q.release, nil
	case <-ctx.Done():
		q.mu.Lock()
		if waiter.granted {
			q.advance()
		}
		q.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (q *inferenceQueue) release() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.advance()
}

func (q *inferenceQueue) advance() {
	for i := range q.pending {
		for len(q.pending[i]) != 0 {
			waiting := q.pending[i]
			next := waiting[0]
			waiting[0] = nil
			q.pending[i] = waiting[1:]
			if next.ctx.Err() == nil {
				next.granted = true
				close(next.ready)
				return
			}
		}
	}
	q.active = false
}
