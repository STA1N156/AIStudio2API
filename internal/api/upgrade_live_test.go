package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
)

type upgradeLiveUpstream struct {
	liveUpstream
	events chan aistudio.BidiEvent
	once   sync.Once
}

func (u *upgradeLiveUpstream) SendText(context.Context, string) error { return nil }
func (u *upgradeLiveUpstream) Events() <-chan aistudio.BidiEvent      { return u.events }
func (u *upgradeLiveUpstream) Close() error {
	u.once.Do(func() { close(u.events) })
	return nil
}

func TestUpgradeLiveReconnectPreservesHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	first := &upgradeLiveUpstream{events: make(chan aistudio.BidiEvent, 2)}
	second := &upgradeLiveUpstream{events: make(chan aistudio.BidiEvent, 2)}
	opened := make(chan aistudio.BidiRequest, 2)
	count := 0
	relay, err := newLiveRelay(ctx, func(_ context.Context, request aistudio.BidiRequest) (liveUpstream, error) {
		opened <- request
		count++
		if count == 1 {
			return first, nil
		}
		return second, nil
	}, aistudio.BidiRequest{Model: "live-test", SystemInstruction: "Keep the user context."}, nil, false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	<-opened
	if err := relay.SendText(ctx, "remember this message"); err != nil {
		t.Fatal(err)
	}
	first.events <- aistudio.BidiEvent{Kind: aistudio.BidiEventGoAway, TimeLeft: "0s"}
	select {
	case request := <-opened:
		if request.Model != "live-test" || !strings.Contains(request.SystemInstruction, "remember this message") || !strings.Contains(request.SystemInstruction, "Keep the user context.") {
			t.Fatal("reconnect dropped context")
		}
	case <-ctx.Done():
		t.Fatal("Live did not reconnect")
	}
	second.events <- aistudio.BidiEvent{Kind: aistudio.BidiEventTurnComplete}
	select {
	case event := <-relay.Events():
		if event.Kind != aistudio.BidiEventTurnComplete {
			t.Fatalf("event = %s", event.Kind)
		}
	case <-ctx.Done():
		t.Fatal("new session did not forward events")
	}
}

func TestUpgradeLargeInlineAttachment(t *testing.T) {
	data := bytes.Repeat([]byte("attachment"), 10000)
	blob, err := decodeInlineBlob("application/octet-stream", "attachment.bin", []byte(base64.StdEncoding.EncodeToString(data)))
	if err != nil || blob.Size() != len(data) || !bytes.Equal(blob.Bytes(), data) {
		t.Fatalf("large attachment changed: %v", err)
	}
}
