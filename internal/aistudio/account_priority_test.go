package aistudio

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestOrderLiveWarmCandidatesSkipsDeletedAccount(t *testing.T) {
	pool := priorityTestPool(4, 1)
	pool.SetRoutingStrategy("round-robin")
	first, removed, second, priority := pool.accounts[0].ID, pool.accounts[1].ID, pool.accounts[2].ID, pool.accounts[3].ID
	candidates := []string{first, removed, second, priority}
	if _, err := pool.Remove(removed, func(*Account) error { return nil }); err != nil {
		t.Fatal(err)
	}
	want := []string{priority, first, second}
	if got := pool.orderLiveWarmCandidates(candidates); !slices.Equal(got, want) {
		t.Fatalf("warm candidate order = %v, want %v", got, want)
	}
}

func priorityTestPool(count, priorityCount int) *AccountPool {
	accounts := make([]*Account, count)
	for i := range accounts {
		id := fmt.Sprintf("account-%02d@example.test", i)
		config := DefaultAccountConfig(id)
		config.Priority = i >= count-priorityCount
		config.Locale, config.Timezone = "en-US", "UTC"
		accounts[i] = &Account{ID: id, Config: config, State: AccountReady,
			Models: []Model{{ID: "test-model", Methods: []string{"generateContent"}}}}
	}
	return NewAccountPool(accounts, 5)
}

func TestAccountPriorityBurst(t *testing.T) {
	for _, priorityCount := range []int{0, 5} {
		t.Run(fmt.Sprintf("priority-%d", priorityCount), func(t *testing.T) {
			pool := priorityTestPool(10, priorityCount)
			selection := AccountSelection{ModelID: "test-model", Method: "generateContent"}
			admitted := 0
			counts := map[string]int{}
			for i := range 100 {
				lease, _, waitable, err := pool.tryAcquireLocked(selection, time.Now())
				if err != nil || !waitable {
					t.Fatalf("request %d: waitable=%v err=%v", i, waitable, err)
				}
				if lease == nil {
					continue
				}
				admitted++
				counts[lease.account.ID]++
				if priorityCount > 0 && i < 25 && !lease.account.Config.Priority {
					t.Fatalf("request %d did not use an available priority account", i)
				}
			}
			if admitted != 50 || len(counts) != 10 {
				t.Fatalf("admitted=%d accounts=%d", admitted, len(counts))
			}
			for id, count := range counts {
				if count != 5 {
					t.Fatalf("%s has %d requests, want 5", id, count)
				}
			}
		})
	}
}

func TestAccountPriorityEligibilityAndBinding(t *testing.T) {
	pool := priorityTestPool(6, 5)
	pool.accounts[1].Config.Enabled = false
	pool.accounts[2].runtime.Cooldowns["test-model"] = CooldownState{Until: time.Now().Add(time.Hour)}
	pool.accounts[3].active = 5
	pool.accounts[4].Models = nil
	selection := AccountSelection{ModelID: "test-model", Method: "generateContent"}
	lease, _, _, err := pool.tryAcquireLocked(selection, time.Now())
	if err != nil || lease == nil || lease.account.ID != pool.accounts[5].ID {
		t.Fatalf("priority eligibility: lease=%v err=%v", lease, err)
	}
	selection.PreferredAccountID = pool.accounts[0].ID
	lease, _, _, err = pool.tryAcquireLocked(selection, time.Now())
	if err != nil || lease == nil || lease.account.ID != pool.accounts[0].ID {
		t.Fatal("priority changed an existing preferred-account binding")
	}
	selection.PreferredAccountID = ""
	selection.AllowedAccountIDs = []string{pool.accounts[0].ID}
	lease, _, _, err = pool.tryAcquireLocked(selection, time.Now())
	if err != nil || lease == nil || lease.account.ID != pool.accounts[0].ID {
		t.Fatal("priority escaped the request's account scope")
	}
}

func TestAccountPriorityPersistence(t *testing.T) {
	pool := priorityTestPool(2, 0)
	account := pool.accounts[1]
	account.ConfigPath = filepath.Join(t.TempDir(), "account.json")
	account.active = 3
	pool.OrderCandidates([]string{pool.accounts[0].ID, account.ID}, "test-model")
	before := account.Config
	if err := pool.SetPriority(account.ID, true); err != nil {
		t.Fatal(err)
	}
	after, err := readAccountConfig(account.ConfigPath)
	before.Priority = true
	if err != nil || after != before || account.active != 3 {
		t.Fatalf("priority persistence changed other state: %+v, %v", after, err)
	}
	ordered := pool.OrderCandidates([]string{pool.accounts[0].ID, account.ID}, "test-model")
	if ordered[0] != account.ID {
		t.Fatal("priority did not invalidate the previous routing order")
	}
	if _, err := pool.SetEnabled(account.ID, false); err != nil {
		t.Fatal(err)
	}
	after, err = readAccountConfig(account.ConfigPath)
	if err != nil || !after.Priority || after.Enabled {
		t.Fatal("enabling/disabling changed priority")
	}
}
