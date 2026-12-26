package aistudio

import (
	"context"
	"crypto/sha256"
	"sync"
)

type pageRunContextKey struct{}

type pageRunContext struct {
	tip    string
	rounds int
}

// pageRunState belongs to one page, not to the account or shared engine.
type pageRunState struct {
	mu         sync.Mutex
	generation uint64
	key        [sha256.Size]byte
	tip        string
	ready      bool
}

func (state *pageRunState) start(body []byte, tip string) (uint64, bool) {
	key := sha256.Sum256(body)
	state.mu.Lock()
	defer state.mu.Unlock()
	rerun := tip != "" && state.ready && state.key == key
	state.generation++
	state.key, state.tip, state.ready = key, tip, false
	return state.generation, rerun
}

func (state *pageRunState) current() uint64 {
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.generation
}

func (state *pageRunState) finish(generation uint64, completed bool) {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.generation == generation {
		state.ready = completed && state.tip != ""
	}
}

func (state *pageRunState) ran(tip string) bool {
	state.mu.Lock()
	defer state.mu.Unlock()
	return tip != "" && state.ready && state.tip == tip
}

// PageRunsProtectedTransport reports only the leased page's last completed turn.
type PageRunsProtectedTransport interface {
	RanBefore(context.Context, string, []Content) bool
}

func (t *WorkerProtectedTransport) RanBefore(ctx context.Context, accountID string, contents []Content) bool {
	worker := pageWorker(accountID)
	if worker == nil {
		return false
	}
	page, _, err := worker.usePage(ctx)
	if err != nil {
		return false
	}
	runtime, ok := page.(*goWAARuntime)
	return ok && runtime.runs.ran(turnChain{}.tipOf(contents).digest)
}
