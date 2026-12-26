package aistudio

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// Hold all 2,000 leases until the last one is assigned. No model calls or credentials.
func BenchmarkPGBurstLease(b *testing.B) {
	benchmarkPGBurstLease(b, false)
}

func BenchmarkPGHotShortageLease(b *testing.B) {
	benchmarkPGBurstLease(b, true)
}

func benchmarkPGBurstLease(b *testing.B, scarce bool) {
	models := []Model{{ID: "test-flash", Methods: []string{"generateContent"}}}
	accounts := make([]*Account, 11375)
	warm := make([]string, 900)
	for i := range accounts {
		id := fmt.Sprintf("load-%05d@example.test", i)
		accounts[i] = &Account{ID: id, Config: DefaultAccountConfig(id), State: AccountReady, Models: models, BenefitTier: BenefitTierPro}
		if i < len(warm) {
			warm[i] = id
		}
	}
	p := NewAccountPool(accounts, 5)
	for i := range warm {
		if (scarce && i < 750) || (!scarce && i%8 == 0) {
			accounts[i].runtime.Cooldowns["test-flash"] = CooldownState{Until: time.Now().Add(time.Hour)}
		}
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		var wg sync.WaitGroup
		start := make(chan struct{})
		leases := make([]*AccountLease, 2000)
		latency := make([]time.Duration, len(leases))
		for i := range leases {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				t := time.Now()
				var g AccountCandidateGroups
				var err error
				var l *AccountLease
				for tryWarm := true; ; tryWarm = false {
					sel := AccountSelection{ModelID: "test-flash", Method: "generateContent"}
					var warmOnly bool
					if fast, ok := any(p).(interface {
						DispatchCandidates(context.Context, AccountSelection, []string, bool, map[string]struct{}) (AccountCandidateGroups, bool, error)
					}); ok {
						g, warmOnly, err = fast.DispatchCandidates(ctx, sel, warm, tryWarm, nil)
					} else {
						g, err = p.ClassifyCandidates(ctx, sel, warm)
					}
					if err != nil {
						break
					}
					sel.AllowedAccountIDs = append(g.WarmReady, g.WarmAvailable...)
					if len(sel.AllowedAccountIDs) == 0 {
						break
					}
					l, _, err = p.TryAcquireFor(ctx, sel)
					if l != nil || err != nil || !warmOnly {
						break
					}
				}
				if err != nil || (!scarce && l == nil) {
					b.Errorf("acquire: %v", err)
					return
				}
				leases[i], latency[i] = l, time.Since(t)
			}()
		}
		t := time.Now()
		close(start)
		wg.Wait()
		b.ReportMetric(float64(time.Since(t).Microseconds())/1000, "burst-ms")
		slices.Sort(latency)
		b.ReportMetric(float64(latency[1899].Microseconds())/1000, "p95-ms")
		assigned := 0
		for _, l := range leases {
			if l != nil {
				assigned++
				if err := l.Release(); err != nil {
					b.Error(err)
				}
			}
		}
		if scarce && assigned != 750 {
			b.Fatalf("assigned %d of 750 available slots", assigned)
		}
		b.ReportMetric(float64(assigned), "assigned")
	}
}
