package app

import (
	"context"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/api"
)

func summarizeAccount(account api.AdminAccount, modelCount int) api.AdminAccountSummary {
	row := api.AdminAccountSummary{
		ID: account.ID, Label: account.Label, Enabled: account.Enabled, State: account.State,
		Priority: account.Priority,
		Proxy:    account.Proxy, Egress: account.Egress, Locale: account.Locale, Timezone: account.Timezone,
		ModelCount: modelCount, BenefitTier: account.BenefitTier, Message: account.Message,
		Transition: account.Transition,
	}
	if account.PairingRenewedAt != nil {
		row.PairingRenewedAt = account.PairingRenewedAt.Format(time.RFC3339Nano)
	}
	return row
}

type accountSummaryUpdate struct {
	rows            []api.AdminAccountSummary
	preservePairing bool
}

func accountEvent(ctx context.Context, source adminEventSource, compact, includePairing bool) (api.AdminEvent, error) {
	if compact {
		rows, err := source.AccountSummaries(ctx, includePairing)
		return api.AdminEvent{Type: "accounts", Data: accountSummaryUpdate{rows, !includePairing}}, err
	}
	rows, err := source.Accounts(ctx)
	return api.AdminEvent{Type: "accounts", Data: map[string]any{"accounts": rows}}, err
}

type accountSummaryStream struct {
	previous []api.AdminAccountSummary
}

func (stream *accountSummaryStream) frame(data any) (api.AdminEvent, bool) {
	var update accountSummaryUpdate
	switch data := data.(type) {
	case accountSummaryUpdate:
		update = data
	case map[string]any:
		accounts := data["accounts"].([]api.AdminAccount)
		update.rows = make([]api.AdminAccountSummary, len(accounts))
		for i, account := range accounts {
			update.rows[i] = summarizeAccount(account, len(account.Models))
		}
	}

	previous, rows := stream.previous, update.rows
	stream.previous = rows
	full := previous == nil || len(previous) != len(rows)
	for i := 0; !full && i < len(rows); i++ {
		full = rows[i].ID != previous[i].ID
	}
	if full {
		if update.preservePairing {
			renewals := make(map[string]string)
			for _, account := range previous {
				if account.PairingRenewedAt != "" {
					renewals[account.ID] = account.PairingRenewedAt
				}
			}
			for i := range rows {
				rows[i].PairingRenewedAt = renewals[rows[i].ID]
			}
		}
		return api.AdminEvent{Type: "accounts", Data: map[string]any{"accounts": rows}}, true
	}
	var changed []api.AdminAccountSummary
	for i := range rows {
		if update.preservePairing {
			rows[i].PairingRenewedAt = previous[i].PairingRenewedAt
		}
		if rows[i] != previous[i] {
			changed = append(changed, rows[i])
		}
	}
	return api.AdminEvent{Type: "account_updates", Data: changed}, len(changed) != 0
}
