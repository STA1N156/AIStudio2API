package aistudio

import (
	"context"
	"errors"
	"testing"
)

type rejectedPagePreparer struct {
	ProtectedPreparer
	prompts []string
}

func (p *rejectedPagePreparer) Prepare(_ context.Context, request ProtectedRequest) (PreparedProtectedRequest, error) {
	p.prompts = append(p.prompts, request.PagePrompt)
	return PreparedProtectedRequest{}, errors.New("page preparation failed")
}

func (p *rejectedPagePreparer) Worker(context.Context, string, string) (ProtectedPreparer, error) {
	return p, nil
}

func TestFailedPreparationDoesNotBecomePageRerun(t *testing.T) {
	account := &Account{ID: "page@example.test", Models: []Model{{ID: "test-model", Methods: []string{"generateContent"}}}}
	pool := &AccountPool{byID: map[string]*Account{account.ID: account}}
	ctx := ContextWithAccountLease(context.Background(), &AccountLease{pool: pool, account: account})
	page := &rejectedPagePreparer{}
	transport := NewWorkerProtectedTransport(WorkerProtectedTransportOptions{Workers: page})
	request := GenerateRequest{Model: "test-model", AccountID: account.ID,
		Contents: []Content{{Role: RoleUser, Parts: []Part{{Text: "hello"}}}}}
	for range 2 {
		_, err := transport.DoProtected(ctx, request, newRPCRequest("GenerateContent", account.ID, "", []byte("[]"), true))
		if err == nil {
			t.Fatal("expected failed preparation")
		}
	}
	if len(page.prompts) != 2 {
		t.Fatalf("preparer called %d times, want 2", len(page.prompts))
	}
	for _, prompt := range page.prompts {
		if prompt != "hello" {
			t.Fatalf("failed preparation was treated as an existing page turn: prompts=%q", page.prompts)
		}
	}
}

func TestPageRunStateRequiresCompletedMatchingPage(t *testing.T) {
	var first, second pageRunState
	body := []byte(`["model-a",["turn"],null,[1],null,["system"],["tool"]]`)
	id, rerun := first.start(body, "turn")
	if rerun || first.ran("turn") {
		t.Fatal("unfinished request reused")
	}
	first.finish(id, false)
	if _, rerun = first.start(body, "turn"); rerun {
		t.Fatal("failed request reused")
	}
	first.finish(first.current(), true)
	if _, rerun = second.start(body, "turn"); rerun {
		t.Fatal("another page reused the first page's request")
	}
	if _, rerun = first.start(body, "turn"); !rerun {
		t.Fatal("same completed request was not reusable")
	}
}

func TestPageRunStateClearsOnRequestChanges(t *testing.T) {
	for _, change := range []string{"model", "system", "tools", "thinking"} {
		t.Run(change, func(t *testing.T) {
			var state pageRunState
			id, _ := state.start([]byte("original"), "same-turn")
			state.finish(id, true)
			changed, rerun := state.start([]byte(change), "same-turn")
			if rerun {
				t.Fatal("changed request reused stale settings")
			}
			state.finish(changed, true)
			if _, rerun = state.start([]byte("original"), "same-turn"); rerun {
				t.Fatal("a historical request was treated as the current page")
			}
		})
	}
}

func TestPageRunStateIgnoresLateCompletion(t *testing.T) {
	var state pageRunState
	old, _ := state.start([]byte("old"), "old")
	state.start([]byte("new"), "new")
	state.finish(old, true)
	if state.ran("new") || state.ran("old") {
		t.Fatal("late completion made a different request reusable")
	}
	state.finish(state.current(), true)
	var reloaded pageRunState
	if reloaded.ran("new") {
		t.Fatal("new page inherited the previous page's state")
	}
}
