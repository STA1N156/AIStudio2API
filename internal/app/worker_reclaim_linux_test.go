package app

import (
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

// BenchmarkIdleReclaim measures selection and bookkeeping, not browser shutdown.
func BenchmarkIdleReclaim(b *testing.B) {
	for _, scenario := range []string{"opening", "recent-cooled", "idle-age"} {
		for _, updated := range []bool{false, true} {
			name := "before/" + scenario
			if updated {
				name = "after/" + scenario
			}
			b.Run(name, func(b *testing.B) {
				b.ReportAllocs()
				var totalCPU float64
				var reclaimed int
				for range b.N {
					b.StopTimer()
					manager, release := reclaimFixture(b, scenario)
					now := time.Now()
					cpuBefore := reclaimCPUSeconds()
					b.StartTimer()
					reclaimed = 0
					for len(manager.WarmAccountIDs()) > manager.warmLimit() {
						manager.rebalanceMu.Lock()
						var victim string
						if updated {
							victim = manager.idleWarmVictimBefore("", "", false, now.Add(-workerIdleTimeout))
						} else if len(manager.openings) == 0 {
							victim = manager.idleWarmVictim("")
							if victim != "" {
								_, last := manager.pool.Activity(victim)
								if last.After(now.Add(-5*time.Minute)) || time.Unix(0, manager.accounts[victim].readyAt.Load()).After(now.Add(-5*time.Minute)) {
									victim = ""
								}
							}
						}
						manager.rebalanceMu.Unlock()
						if victim == "" {
							break
						}
						manager.accounts[victim].warm.Store(false)
						reclaimed++
					}
					b.StopTimer()
					totalCPU += reclaimCPUSeconds() - cpuBefore
					for i := range 460 {
						if !manager.accounts[strconv.Itoa(i)].warm.Load() {
							b.Fatal("busy worker reclaimed")
						}
					}
					release()
				}
				want := 0
				if updated {
					want = 1083
				} else if scenario == "idle-age" {
					want = 600
				}
				if reclaimed != want {
					b.Fatalf("reclaimed %d, want %d", reclaimed, want)
				}
				b.ReportMetric(float64(reclaimed), "reclaimed/op")
				b.ReportMetric(float64(1783-reclaimed), "remaining/op")
				b.ReportMetric(totalCPU*1000/float64(b.N), "cpu-ms/op")
			})
		}
	}
}

func reclaimFixture(b *testing.B, scenario string) (*accountWorkerManager, func()) {
	b.Helper()
	now := time.Now()
	manager := &accountWorkerManager{accounts: make(map[string]*accountWorker), openings: make(map[string]chan struct{})}
	manager.warmTarget.Store(700)
	manager.maxActive.Store(2100)
	accounts := make([]*aistudio.Account, 1783)
	for i := range accounts {
		last := now.Add(-10 * time.Minute)
		if i >= 1060 {
			last = now.Add(-4 * time.Minute)
		}
		if i >= 1543 {
			last = now.Add(-time.Minute)
		}
		id := strconv.Itoa(i)
		accounts[i] = &aistudio.Account{ID: id, Config: aistudio.DefaultAccountConfig(id + "@example.invalid"), State: aistudio.AccountReady, LastUsed: last}
		worker := &accountWorker{id: id}
		worker.warm.Store(true)
		worker.readyAt.Store(last.UnixNano())
		manager.accounts[id] = worker
	}
	manager.pool = aistudio.NewAccountPool(accounts, 1)
	leases := make([]*aistudio.AccountLease, 0, 460)
	for i := range 460 {
		lease, err := manager.pool.AcquireAccount(b.Context(), strconv.Itoa(i))
		if err != nil {
			b.Fatal(err)
		}
		leases = append(leases, lease)
	}
	if scenario == "opening" {
		for i := range 60 {
			manager.openings["starting-"+strconv.Itoa(i)] = make(chan struct{})
		}
	}
	if scenario == "recent-cooled" {
		if err := manager.pool.MarkCooldownIfGeneration("1782", "*", manager.pool.ModelAccessGeneration("1782"), now, now.Add(time.Minute), "quota"); err != nil {
			b.Fatal(err)
		}
	}
	return manager, func() {
		for _, lease := range leases {
			_ = lease.Release()
		}
	}
}

func reclaimCPUSeconds() float64 {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return float64(usage.Utime.Sec+usage.Stime.Sec) + float64(usage.Utime.Usec+usage.Stime.Usec)/1e6
}
