package waa

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestSharedEngineAccountIsolationAndRelease(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	runtimes := make([]*Runtime, 0, maxShards+2)
	defer func() {
		for _, vm := range runtimes {
			vm.Close()
		}
	}()
	shards := make(map[*waaShard]int)
	for i := 0; i < cap(runtimes); i++ {
		marker := fmt.Sprintf("account-%d", i)
		vm, err := NewRuntime(ctx, Options{
			Challenge: Challenge{GlobalName: "BotGuard", Program: marker, InterpreterHash: "shared-test"},
			Interpreter: `var BotGuard={a:function(program,ready){
  globalThis.accountMarker=program;
  ready(function(done){done(accountMarker+":"+localStorage.getItem("account")+":"+document.querySelector("textarea").value);},function(){});
}};`,
			Profile: Profile{PageURL: "https://example.invalid/", Locale: "en-US", TimeZone: "UTC", LocalStorage: map[string]string{"account": marker}},
		})
		if err != nil {
			t.Fatal(err)
		}
		runtimes = append(runtimes, vm)
		shards[vm.loop.shard]++
	}
	if len(shards) > maxShards || len(shards) == len(runtimes) {
		t.Fatalf("%d accounts used %d shards, limit %d", len(runtimes), len(shards), maxShards)
	}
	results := make(chan error, len(runtimes))
	for i, vm := range runtimes {
		go func() {
			want := fmt.Sprintf("account-%d:account-%d:input-%d", i, i, i)
			got, err := vm.Proof(ctx, "digest", fmt.Sprintf("input-%d", i))
			if err == nil && got != want {
				err = fmt.Errorf("account %d got %q, want %q", i, got, want)
			}
			results <- err
		}()
	}
	for range runtimes {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	runtimes[0].Close()
	for i, vm := range runtimes[1:] {
		want := fmt.Sprintf("account-%d:account-%d:still-ready", i+1, i+1)
		if got, err := vm.Proof(ctx, "digest", "still-ready"); err != nil || got != want {
			t.Fatalf("closing another account affected %d: %q, %v", i+1, got, err)
		}
	}
	for _, vm := range runtimes {
		vm.Close()
	}
	for shard := range shards {
		select {
		case <-shard.exited:
		case <-ctx.Done():
			t.Fatal("empty shared engine did not exit")
		}
	}
}
