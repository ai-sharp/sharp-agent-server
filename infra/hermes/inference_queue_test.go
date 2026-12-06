package hermes

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestInferenceQueuePrioritizesVoice(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var queue inferenceQueue
	release, err := queue.acquire(ctx, metadataPriority)
	if err != nil {
		t.Fatal(err)
	}
	type leased struct {
		priority inferencePriority
		release  func()
	}
	started := make(chan leased, 3)
	waiting := func(priority inferencePriority) {
		t.Helper()
		go func() {
			release, err := queue.acquire(ctx, priority)
			if err == nil {
				started <- leased{priority, release}
			}
		}()
		for {
			queue.mu.Lock()
			n := len(queue.pending[priority])
			queue.mu.Unlock()
			if n == 1 {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal("job never reached the queue")
			case <-time.After(time.Millisecond):
			}
		}
	}
	waiting(metadataPriority)
	waiting(interactivePriority)
	waiting(voicePriority)
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if _, err := queue.acquire(cancelled, voicePriority); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled job was admitted")
	}
	select {
	case <-started:
		t.Fatal("more than one job acquired the model")
	default:
	}
	release()
	for _, priority := range []inferencePriority{voicePriority, interactivePriority, metadataPriority} {
		select {
		case job := <-started:
			if job.priority != priority {
				t.Errorf("started priority %d, want %d", job.priority, priority)
			}
			job.release()
		case <-ctx.Done():
			t.Fatal("queued job did not run")
		}
	}
}

func TestInferenceQueueAgingPreventsStarvation(t *testing.T) {
	var q inferenceQueue
	q.active = true
	job := func() *inferenceWaiter {
		q.sequence++
		return &inferenceWaiter{ctx: context.Background(), ready: make(chan struct{}), order: q.sequence}
	}
	background := job()
	q.pending[metadataPriority] = append(q.pending[metadataPriority], background)
	for i := 0; i < maxInferenceBypasses; i++ {
		voice := job()
		q.pending[voicePriority] = append(q.pending[voicePriority], voice)
		q.advance()
		if !voice.granted || background.granted {
			t.Fatalf("voice should retain priority at grant %d", i)
		}
	}
	voice := job()
	q.pending[voicePriority] = append(q.pending[voicePriority], voice)
	q.advance()
	if !background.granted || voice.granted {
		t.Fatal("aged background job did not receive its turn")
	}
	q.advance()
	if !voice.granted {
		t.Fatal("voice did not resume after background")
	}
}

func TestInferenceLeaseReleaseIsIdempotent(t *testing.T) {
	var q inferenceQueue
	release, err := q.acquire(context.Background(), voicePriority)
	if err != nil {
		t.Fatal(err)
	}
	waiter := &inferenceWaiter{ctx: context.Background(), ready: make(chan struct{})}
	q.mu.Lock()
	q.pending[voicePriority] = append(q.pending[voicePriority], waiter)
	q.mu.Unlock()
	release()
	release()
	q.mu.Lock()
	defer q.mu.Unlock()
	if !waiter.granted || !q.active {
		t.Fatal("duplicate release dropped the active lease")
	}
}

func TestQueuedInferenceLeaseReleaseIsIdempotent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var q inferenceQueue
	release, err := q.acquire(ctx, voicePriority)
	if err != nil {
		t.Fatal(err)
	}
	leases := make(chan func(), 1)
	go func() {
		next, err := q.acquire(ctx, voicePriority)
		if err == nil {
			leases <- next
		}
	}()
	for {
		q.mu.Lock()
		n := len(q.pending[voicePriority])
		q.mu.Unlock()
		if n == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("job never reached the queue")
		case <-time.After(time.Millisecond):
		}
	}
	release()
	select {
	case next := <-leases:
		waiter := &inferenceWaiter{ctx: ctx, ready: make(chan struct{})}
		q.mu.Lock()
		q.pending[interactivePriority] = append(q.pending[interactivePriority], waiter)
		q.mu.Unlock()
		next()
		next()
		q.mu.Lock()
		defer q.mu.Unlock()
		if !waiter.granted || !q.active {
			t.Fatal("duplicate queued release dropped the active lease")
		}
	case <-ctx.Done():
		t.Fatal("job never acquired its lease")
	}
}
