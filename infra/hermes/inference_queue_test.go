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
