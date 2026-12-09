package app

import (
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/api"
)

func TestAccountSummaryStream(t *testing.T) {
	var stream accountSummaryStream
	first := api.AdminAccountSummary{ID: "a", State: "ready", ModelCount: 76, PairingRenewedAt: "2026-12-10T00:00:00Z"}
	second := api.AdminAccountSummary{ID: "b", State: "ready"}
	if frame, ok := stream.frame(accountSummaryUpdate{rows: []api.AdminAccountSummary{first, second}}); !ok || frame.Type != "accounts" {
		t.Fatalf("initial frame = %v, %v", frame, ok)
	}

	busy := first
	busy.PairingRenewedAt = ""
	busy.State = "busy"
	frame, ok := stream.frame(accountSummaryUpdate{rows: []api.AdminAccountSummary{busy, second}, preservePairing: true})
	if !ok || frame.Type != "account_updates" {
		t.Fatalf("change frame = %v, %v", frame, ok)
	}
	changed := frame.Data.([]api.AdminAccountSummary)
	if len(changed) != 1 || changed[0].State != "busy" || changed[0].PairingRenewedAt != first.PairingRenewedAt || changed[0].ModelCount != 76 {
		t.Fatalf("wrong delta: %v", changed)
	}
	if _, ok := stream.frame(accountSummaryUpdate{rows: []api.AdminAccountSummary{busy, second}, preservePairing: true}); ok {
		t.Fatal("unchanged table sent another event")
	}
	frame, ok = stream.frame(accountSummaryUpdate{rows: []api.AdminAccountSummary{second}, preservePairing: true})
	if !ok || frame.Type != "accounts" {
		t.Fatalf("removal needs a fresh snapshot: %v, %v", frame, ok)
	}
}
