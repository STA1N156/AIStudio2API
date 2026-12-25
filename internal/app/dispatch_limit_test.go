package app

import (
	"sync"
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

func TestPerModelQueueLimit(t *testing.T) {
	queue := newDispatchQueue()
	accepted := make(chan *dispatchWaiter, 1200)
	var workers sync.WaitGroup
	for i := 0; i < cap(accepted); i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			key := dispatchKey(aistudio.AccountSelection{ModelID: "gemini-4-carbon", AccountID: string(rune('a' + i%4))})
			if waiter := queue.join(key); waiter != nil {
				accepted <- waiter
			}
		}()
	}
	workers.Wait()
	if len(accepted) != maxModelQueuedRequests {
		t.Fatalf("accepted %d, want %d", len(accepted), maxModelQueuedRequests)
	}
	other := queue.join(dispatchKey(aistudio.AccountSelection{ModelID: "gemini-4-hydrogen"}))
	if other == nil {
		t.Fatal("another model was blocked")
	}
	queue.leave(other)
	queue.leave(<-accepted)
	next := queue.join(dispatchKey(aistudio.AccountSelection{ModelID: "gemini-4-carbon"}))
	if next == nil {
		t.Fatal("leaving the queue did not release capacity")
	}
	if !queue.turn(next) || (modelQueueFullError{}).HTTPStatus() != 429 {
		t.Fatal("new independent queue or HTTP status is incorrect")
	}
}
