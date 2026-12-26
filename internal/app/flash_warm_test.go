package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

func TestFlash38WarmFloor(t *testing.T) {
	var accounts []*aistudio.Account
	for i := range 400 {
		id := fmt.Sprintf("account%03d@example.invalid", i)
		accounts = append(accounts, &aistudio.Account{ID: id, Config: aistudio.DefaultAccountConfig(id), State: aistudio.AccountReady,
			Models: []aistudio.Model{{ID: flash38Model, Methods: []string{"generateContent"}, Capabilities: map[string]bool{"chat_model": true}}}})
	}
	p := aistudio.NewAccountPool(accounts, 5)
	m := &accountWorkerManager{pool: p, accounts: make(map[string]*accountWorker)}
	m.setLimits(1200, 2400, 60)
	m.flash38Min.Store(300)
	var warm []string
	for _, a := range accounts[:300] {
		warm = append(warm, a.ID)
		w := &accountWorker{id: a.ID}
		w.warm.Store(true)
		m.accounts[a.ID] = w
	}
	lease, _, err := p.TryAcquireFor(t.Context(), aistudio.AccountSelection{AccountID: warm[0]})
	if err != nil || lease == nil {
		t.Fatal("could not simulate a busy worker", err)
	}
	defer lease.Release()
	if ready, add := p.WarmModelPlan(flash38Model, warm, 300, 60); len(ready) != 300 || len(add) != 0 {
		t.Fatal("busy worker should count, full pool should not expand")
	}
	now := time.Now()
	for _, id := range warm[1:81] {
		if err := p.MarkCooldownIfGeneration(id, flash38Model, p.ModelAccessGeneration(id), now, now.Add(time.Hour), "quota"); err != nil {
			t.Fatal(err)
		}
	}
	for range 15 {
		if err := m.startup.acquire(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		defer m.startup.release()
	}
	ready, add := p.WarmModelPlan(flash38Model, warm, m.flash38Target(), m.startup.available())
	if len(ready) != 220 || len(add) != 45 {
		t.Fatalf("ready %d new %d", len(ready), len(add))
	}
	if _, more := p.WarmModelPlan(flash38Model, append(warm, add...), 300, 60); len(more) != 35 {
		t.Fatalf("remaining deficit: %d", len(more))
	}
	if victim := m.idleWarmVictimBefore("", "", false, now); victim == "" || ready[victim] {
		t.Fatalf("reclaimed protected worker: %s", victim)
	}
	p.SetModelTiers(map[string][]string{flash38Model: {"Pro"}})
	if m.canStartFlash38(t.Context(), add[0]) {
		t.Fatal("stale eligibility")
	}
	m.flash38Min.Store(0)
	if m.flash38Target() != 0 {
		t.Fatal("disable failed")
	}
}
