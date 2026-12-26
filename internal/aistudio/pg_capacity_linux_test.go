package aistudio

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/waa/mozjs"
)

func TestPGSubsetOrder(t *testing.T) {
	p := &AccountPool{routingStrategy: "ordered", accountOrder: map[string]int{"z": 0, "a": 1}}
	for _, id := range []string{"c", "a", "b", "z", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "q", "r", "s", "t"} {
		p.accounts = append(p.accounts, &Account{ID: id})
	}
	sel := AccountSelection{AllowedAccountIDs: []string{" a ", "z", "a", "missing"}}
	check := func(want ...int) {
		t.Helper()
		got, err := p.selectionIndicesLocked(sel)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("got %v, %v; want %v", got, err, want)
		}
	}
	check(3, 1)
	p.SetRoutingStrategy("round-robin")
	check(1, 3)
	sel.AllowedAccountIDs = []string{}
	check()
}

func TestPGWarmDispatchRespectsScopeAndCooldown(t *testing.T) {
	models := []Model{{ID: "test-flash", Methods: []string{"generateContent"}}}
	accounts := []*Account{}
	for _, id := range []string{"warm", "cold"} {
		accounts = append(accounts, &Account{ID: id, State: AccountReady, Config: DefaultAccountConfig(id + "@example.test"), Models: models, BenefitTier: BenefitTierPro})
	}
	p := NewAccountPool(accounts, 5)
	sel := AccountSelection{ModelID: "models/test-flash", Method: "generateContent"}
	var tried map[string]struct{}
	check := func(key string, fast bool, wantWarm, wantCold int) {
		t.Helper()
		g, shortcut, err := p.DispatchCandidates(context.WithValue(context.Background(), apiKeyContextKey{}, key), sel, []string{"warm"}, true, tried)
		if err != nil || shortcut != fast || len(g.WarmReady) != wantWarm || len(g.StandbyReady) != wantCold {
			t.Fatalf("fast=%v warm=%d cold=%d err=%v", shortcut, len(g.WarmReady), len(g.StandbyReady), err)
		}
	}
	check("", true, 1, 0)
	p.apiKeyAccounts = map[string][]string{"restricted": {"cold"}}
	check("restricted", false, 0, 1)
	tried = map[string]struct{}{"cold": {}}
	check("", true, 1, 0)
	check("restricted", false, 0, 0)
	tried = map[string]struct{}{"warm": {}}
	check("", false, 0, 1)
	tried["cold"] = struct{}{}
	check("", false, 0, 0)
	tried = nil
	sel.PreferredAccountID = "cold"
	check("", false, 1, 1)
	sel.PreferredAccountID = ""
	accounts[0].runtime.Cooldowns["test-flash"] = CooldownState{Until: time.Now().Add(time.Hour)}
	check("", false, 0, 1)
}

type countClosedPage struct {
	workerRuntime
	closed int
}

func (p *countClosedPage) openTab(context.Context) (workerRuntime, error) {
	return nil, fmt.Errorf("unexpected page creation")
}

func (p *countClosedPage) Close() error { p.closed++; return nil }

func TestPGTrimKeepsActiveAndRecentlyReusedPages(t *testing.T) {
	main, active, reused, idle := &countClosedPage{}, &countClosedPage{}, &countClosedPage{}, &countClosedPage{}
	free := &AccountLease{released: true}
	w := &NativeWorker{runtime: main, tabs: []*pageTab{
		{}, {holder: &AccountLease{}, extra: &extraPage{runtime: active}}, {holder: free, extra: &extraPage{runtime: reused}}, {holder: free, extra: &extraPage{runtime: idle}},
	}}
	now := time.Now()
	if err := w.TrimIdlePages(now); err != nil {
		t.Fatal(err)
	}
	if err := w.TrimIdlePages(now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(w.tabs) != 4 {
		t.Fatal("closed a page within its reuse window")
	}
	w.tabs[2].holder = &AccountLease{}
	w.tabs[2].idleSince = time.Time{}
	if err := w.TrimIdlePages(now.Add(3 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(w.tabs) != 3 || main.closed+active.closed+reused.closed != 0 || idle.closed != 1 {
		t.Fatal("incorrect idle page cleanup")
	}
}

func TestPGTrimWhileLeaseUsesPage(t *testing.T) {
	active, idle := &countClosedPage{}, &countClosedPage{}
	live := &AccountLease{account: &Account{ID: "active@example.test"}}
	ctx := ContextWithAccountLease(context.Background(), live)
	w := &NativeWorker{runtime: &countClosedPage{}, tabs: []*pageTab{
		{}, {holder: live, extra: &extraPage{runtime: active}}, {holder: &AccountLease{released: true}, extra: &extraPage{runtime: idle}},
	}}
	now := time.Now()
	if err := w.TrimIdlePages(now); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 64 {
				if r, _, err := w.usePage(ctx); err != nil || r != active {
					t.Errorf("lease lost its page: %v", err)
					return
				}
				if err := w.TrimIdlePages(now.Add(3 * time.Minute)); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	if err := w.TrimIdlePages(now.Add(3 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	if active.closed != 0 || idle.closed != 1 || len(w.tabs) != 2 {
		t.Fatal("incorrect cleanup during use")
	}
}

func BenchmarkPGCandidateBurst(b *testing.B) {
	p := &AccountPool{routingStrategy: "round-robin"}
	for i := range 11375 {
		p.accounts = append(p.accounts, &Account{ID: fmt.Sprintf("account-%05d", i)})
	}
	var sel AccountSelection
	for i := range 900 {
		sel.AllowedAccountIDs = append(sel.AllowedAccountIDs, p.accounts[(i*37)%len(p.accounts)].ID)
	}
	p.selectionIndicesLocked(sel)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		start := make(chan struct{})
		durations := make([]time.Duration, 2000)
		var wg sync.WaitGroup
		for i := range durations {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				t0 := time.Now()
				p.mu.Lock()
				found, err := p.selectionIndicesLocked(sel)
				p.mu.Unlock()
				durations[i] = time.Since(t0)
				if err != nil || len(found) != 900 {
					b.Errorf("selection: len=%d err=%v", len(found), err)
				}
			}()
		}
		t0 := time.Now()
		close(start)
		wg.Wait()
		b.ReportMetric(float64(time.Since(t0).Microseconds())/1000, "burst-ms")
		slices.Sort(durations)
		b.ReportMetric(float64(durations[1899].Microseconds())/1000, "p95-ms")
	}
}

type capacityPage struct {
	workerRuntime
	stop, done chan struct{}
}

func newCapacityPage(b *testing.B) *capacityPage {
	page := &capacityPage{stop: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(page.done)
		cx, err := mozjs.NewContext(mozjs.Options{HeapBytes: 64 << 20, Locale: "en-US"})
		if err == nil {
			defer cx.Close()
			var global mozjs.Handle
			global, err = cx.NewGlobal(0, "UTC", "")
			if err == nil {
				defer cx.Release(global)
				_, err = cx.Evaluate(global, "globalThis.payload = new Uint8Array(4*1024*1024); payload.fill(1); 0", "load.js", 1)
			}
		}
		ready <- err
		if err == nil {
			<-page.stop
		}
	}()
	if err := <-ready; err != nil {
		b.Fatal(err)
	}
	return page
}

func (p *capacityPage) Close() error { close(p.stop); <-p.done; return nil }

func processRSS(b *testing.B) float64 {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		b.Fatal(err)
	}
	pages, err := strconv.Atoi(strings.Fields(string(data))[1])
	if err != nil {
		b.Fatal(err)
	}
	return float64(pages*os.Getpagesize()) / (1 << 20)
}

func BenchmarkPGIdlePageBurst(b *testing.B) {
	for range b.N {
		workers := make([]*NativeWorker, 8)
		for i := range workers {
			w := &NativeWorker{runtime: newCapacityPage(b), tabs: []*pageTab{{}}}
			workers[i] = w
			for range 4 {
				w.tabs = append(w.tabs, &pageTab{holder: &AccountLease{}, extra: &extraPage{runtime: newCapacityPage(b)}})
			}
		}
		b.ReportMetric(processRSS(b), "peak-MiB")
		now := time.Now()
		retained := 0
		for _, w := range workers {
			// One extra page per worker stays in flight throughout the idle interval.
			for _, tab := range w.tabs[2:] {
				tab.holder.released = true
			}
			if sweep, ok := any(w).(interface{ TrimIdlePages(time.Time) error }); ok {
				for _, when := range []time.Time{now, now.Add(3 * time.Minute)} {
					if err := sweep.TrimIdlePages(when); err != nil {
						b.Fatal(err)
					}
				}
			}
			retained += len(w.tabs)
		}
		runtime.GC()
		b.ReportMetric(processRSS(b), "idle-MiB")
		b.ReportMetric(float64(retained), "retained-pages")
		for _, w := range workers {
			w.closeExtraPages()
			w.runtime.Close()
		}
	}
}
