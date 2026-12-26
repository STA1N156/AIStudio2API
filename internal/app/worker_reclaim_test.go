package app

import (
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

func TestIdleReclaimSkipsIneligibleCandidates(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * time.Minute)
	var accounts []*aistudio.Account
	manager := &accountWorkerManager{
		accounts: make(map[string]*accountWorker),
		openings: make(map[string]chan struct{}),
		victims:  make(map[string]struct{}),
	}
	for _, id := range []string{"old", "recent-cooled", "fresh-worker", "opening", "busy", "reserved"} {
		account := &aistudio.Account{
			ID: id, Config: aistudio.DefaultAccountConfig(id + "@example.invalid"),
			State: aistudio.AccountReady, LastUsed: old,
		}
		if id == "recent-cooled" {
			account.LastUsed = now
		}
		accounts = append(accounts, account)
		worker := &accountWorker{id: id}
		worker.warm.Store(true)
		worker.readyAt.Store(old.UnixNano())
		manager.accounts[id] = worker
	}
	manager.pool = aistudio.NewAccountPool(accounts, 1)
	if err := manager.pool.MarkCooldownIfGeneration("recent-cooled", "*", manager.pool.ModelAccessGeneration("recent-cooled"), now, now.Add(time.Minute), "quota"); err != nil {
		t.Fatal(err)
	}
	manager.accounts["fresh-worker"].readyAt.Store(now.UnixNano())
	manager.openings["opening"] = make(chan struct{})
	manager.reserveVictim("reserved")
	lease, err := manager.pool.AcquireAccount(t.Context(), "busy")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()

	manager.rebalanceMu.Lock()
	got := manager.idleWarmVictimBefore("", "", false, now.Add(-workerIdleTimeout))
	manager.rebalanceMu.Unlock()
	if got != "old" {
		t.Fatalf("reclaim candidate = %q, want old", got)
	}
	if got := manager.idleWarmVictimFor("", "", false); got != "recent-cooled" {
		t.Fatalf("on-demand replacement candidate = %q, want recent-cooled", got)
	}
}

func TestIdleReclaimKeepsWarmTarget(t *testing.T) {
	manager := &accountWorkerManager{accounts: make(map[string]*accountWorker)}
	worker := &accountWorker{id: "warm"}
	worker.warm.Store(true)
	manager.accounts[worker.id] = worker
	manager.warmTarget.Store(1)
	manager.maxActive.Store(10)
	if manager.reapIdleWorker(time.Now()) {
		t.Fatal("reclaimed the reserved warm worker")
	}
	if workerIdleTimeout != 3*time.Minute {
		t.Fatalf("idle timeout = %s, want 3m", workerIdleTimeout)
	}
}
