package hermes

import (
	"context"
	"errors"
	"slices"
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
	ctx      context.Context
	ready    chan struct{}
	granted  bool
	order    uint64
	bypasses int
}

type inferenceQueue struct {
	mu       sync.Mutex
	active   bool
	sequence uint64
	pending  [3][]*inferenceWaiter
}

func (q *inferenceQueue) acquire(ctx context.Context, priority inferencePriority) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q.mu.Lock()
	if !q.active {
		q.active = true
		q.mu.Unlock()
		return sync.OnceFunc(q.release), nil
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
	q.sequence++
	waiter := &inferenceWaiter{ctx: ctx, ready: make(chan struct{}), order: q.sequence}
	q.pending[priority] = append(live, waiter)
	q.mu.Unlock()
	select {
	case <-waiter.ready:
		if err := ctx.Err(); err != nil {
			q.release()
			return nil, err
		}
		return sync.OnceFunc(q.release), nil
	case <-ctx.Done():
		q.mu.Lock()
		if waiter.granted {
			q.advance()
		} else {
			q.pending[priority] = slices.DeleteFunc(q.pending[priority], func(p *inferenceWaiter) bool { return p == waiter })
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

// After three other grants, the oldest waiting job is eligible ahead of priority.
const maxInferenceBypasses = 3

func (q *inferenceQueue) advance() {
	chosen := -1
	var aged *inferenceWaiter
	for i := range q.pending {
		q.pending[i] = slices.DeleteFunc(q.pending[i], func(w *inferenceWaiter) bool {
			return w.ctx.Err() != nil
		})
		if len(q.pending[i]) == 0 {
			continue
		}
		if chosen < 0 {
			chosen = i
		}
		head := q.pending[i][0]
		if head.bypasses >= maxInferenceBypasses && (aged == nil || head.order < aged.order) {
			aged = head
		}
	}
	if aged != nil {
		for i := range q.pending {
			if len(q.pending[i]) > 0 && q.pending[i][0] == aged {
				chosen = i
				break
			}
		}
	}
	if chosen < 0 {
		q.active = false
		return
	}
	next := q.pending[chosen][0]
	q.pending[chosen][0] = nil
	q.pending[chosen] = q.pending[chosen][1:]
	for _, pending := range q.pending {
		for _, waiter := range pending {
			if waiter.bypasses < maxInferenceBypasses {
				waiter.bypasses++
			}
		}
	}
	next.granted = true
	close(next.ready)
}
