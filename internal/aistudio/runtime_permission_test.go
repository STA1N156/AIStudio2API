package aistudio

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/waa"
)

var permissionResponse = []byte(`[7,"The caller does not have permission"]`)

func TestPermissionRecoveryThreeFailuresAndSingleRefresh(t *testing.T) {
	const script = `var BotGuard={a:function(program,ready){ready(function(done){done("!local-test");},function(){});}};`
	profile := waa.Profile{PageURL: "https://example.invalid/", Locale: "en-US", TimeZone: "UTC"}
	hash := waa.InterpreterHash([]byte(script))
	vm, err := waa.NewRuntime(t.Context(), waa.Options{
		Challenge:   waa.Challenge{GlobalName: "BotGuard", Program: "local-test", InterpreterHash: hash},
		Interpreter: script, Profile: profile,
	})
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}, 8), make(chan struct{})
	var calls atomic.Int32
	runtime := &goWAARuntime{
		vm: vm, vmExpires: time.Now().Add(waaLifetime), profile: profile, pointer: waa.NewPointer(),
		session:        &sessionCookies{state: offlineSessionState("local-test")},
		serviceStreamz: &streamzReporter{zone: time.UTC, send: func([]byte) {}, stop: make(chan struct{})},
	}
	runtime.client = &http.Client{Transport: offlineSessionTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != waaCreateURL {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("[]"))}, nil
		}
		calls.Add(1)
		entered <- struct{}{}
		select {
		case <-release:
		case <-req.Context().Done():
			return nil, req.Context().Err()
		}
		body, _ := json.Marshal([]any{[]any{nil, []string{script}, nil, hash, "local-test", "BotGuard", nil, nil}})
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})}
	t.Cleanup(func() {
		runtime.vmMu.Lock()
		runtime.closed = true
		refresh := runtime.refreshing
		if refresh != nil {
			refresh.cancel()
		}
		runtime.vmMu.Unlock()
		if refresh != nil {
			<-refresh.done
		}
		if runtime.refreshTimer != nil {
			runtime.refreshTimer.Stop()
		}
		for current := range runtime.vmStreamz {
			runtime.closeVM(current)
		}
		vm.Close()
	})
	for range 2 {
		runtime.finishVMRequest(vm, 403, permissionResponse)
	}
	if runtime.refreshing != nil || runtime.permissionFailures != 2 {
		t.Fatal("renewed before the third consecutive permission error")
	}
	runtime.finishVMRequest(vm, 200, nil)
	if runtime.permissionFailures != 0 {
		t.Fatal("success did not reset the streak")
	}
	for _, response := range [][]byte{[]byte(`[7,"Verify your account to continue."]`), []byte(`[7,"This service has been disabled"]`)} {
		runtime.finishVMRequest(vm, 403, response)
	}
	if runtime.permissionFailures != 0 || runtime.refreshing != nil {
		t.Fatal("unrelated 403 triggered recovery")
	}
	started := time.Now()
	for i := range 3 {
		if i == 2 {
			runtime.vmRequests = map[*waa.Runtime]int{vm: 2}
		}
		runtime.finishVMRequest(vm, 403, permissionResponse)
	}
	triggerElapsed := time.Since(started)
	runtime.vmMu.Lock()
	refresh := runtime.refreshing
	expired := runtime.vmExpires.IsZero()
	runtime.vmMu.Unlock()
	if refresh == nil || !expired {
		t.Fatal("third permission error did not immediately invalidate the instance")
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("renewal did not start")
	}
	var group sync.WaitGroup
	runtime.vmMu.Lock()
	runtime.vmRequests[vm] += 20
	runtime.vmMu.Unlock()
	for range 20 {
		group.Go(func() { runtime.finishVMRequest(vm, 403, permissionResponse) })
	}
	group.Wait()
	if calls.Load() != 1 {
		t.Fatal("concurrent failures started duplicate renewals")
	}
	close(release)
	select {
	case <-refresh.done:
	case <-time.After(5 * time.Second):
		t.Fatal("renewal did not finish")
	}
	if refresh.err != nil || runtime.vm == vm || !time.Now().Before(runtime.vmExpires) {
		t.Fatalf("renewal failed: %v", refresh.err)
	}
	if proof, err := vm.Proof(t.Context(), "test", "still running"); err != nil || proof != "!local-test" {
		t.Fatalf("renewal interrupted an active old instance: %q, %v", proof, err)
	}
	current := runtime.vm
	runtime.finishVMRequest(vm, 403, permissionResponse)
	if runtime.permissionFailures != 0 {
		t.Fatal("a late failure from the old instance affected the replacement")
	}
	if _, err := vm.Proof(t.Context(), "test", "finished"); err == nil {
		t.Fatal("the retired instance was not released after its last response")
	}
	t.Logf("three-error bookkeeping: %s; local stub renewal: %s", triggerElapsed, time.Since(started))
	for range 3 {
		runtime.finishVMRequest(current, 403, permissionResponse)
	}
	if calls.Load() != 1 || runtime.refreshing != nil {
		t.Fatal("repeated failures caused a renewal storm")
	}
	runtime.permissionRecoveries = 2
	runtime.permissionRefreshAt = time.Now().Add(-time.Minute)
	runtime.finishVMRequest(current, 403, permissionResponse)
	if !runtime.permissionRetryAfter.After(time.Now().Add(9*time.Minute)) || runtime.refreshing != nil {
		t.Fatal("two ineffective recoveries did not suspend automatic renewal")
	}
	for range 10 {
		runtime.finishVMRequest(current, 403, permissionResponse)
	}
	if calls.Load() != 1 {
		t.Fatal("a paused page started another renewal")
	}
	runtime.finishVMRequest(current, 200, nil)
	if !runtime.permissionRetryAfter.IsZero() || runtime.permissionRecoveries != 0 {
		t.Fatal("success did not reset the recovery circuit")
	}
}

func TestPermissionRecoveryPreservesResponse(t *testing.T) {
	for _, status := range []int{200, 403, 429} {
		raw := strings.Repeat("x", 20000)
		body := &runningBody{ReadCloser: io.NopCloser(strings.NewReader(raw)), status: status}
		got, err := io.ReadAll(body)
		if err != nil || string(got) != raw {
			t.Fatalf("HTTP %d response changed: %v", status, err)
		}
		if status == 403 && len(body.errorBody) != runningTailSize {
			t.Fatal("error capture was not bounded")
		}
		if status != 403 && len(body.errorBody) != 0 {
			t.Fatal("normal response allocated error capture")
		}
	}
}

func BenchmarkPermissionRecoveryHealthy(b *testing.B) {
	vm := &waa.Runtime{}
	runtime := &goWAARuntime{vm: vm, vmRequests: make(map[*waa.Runtime]int)}
	b.ReportAllocs()
	for b.Loop() {
		runtime.vmRequests[vm]++
		runtime.finishVMRequest(vm, http.StatusOK, nil)
	}
}
