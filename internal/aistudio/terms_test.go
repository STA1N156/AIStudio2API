package aistudio

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
)

type termsProtectedTransport struct {
	request AppletProtectedRequest
	rpc     RPCRequest
	calls   int
	status  int
}

type termsPages struct{ reloads int }

func (p *termsPages) PageCatalog(_ context.Context, _ string, reload bool) (camoufoxnative.PageCatalog, error) {
	if reload {
		p.reloads++
	}
	return camoufoxnative.PageCatalog{Logging: []byte(`[null,null,null,null,null,1,4]`), Tier: []byte(`[0]`), Models: []byte(`[[]]`)}, nil
}

func TestAcceptTermsReloadsPageOnce(t *testing.T) {
	transport := &termsProtectedTransport{status: 200}
	pages := &termsPages{}
	client := NewClient(ClientOptions{Protected: transport, Pages: pages})
	_, _, err := client.ApplyPageCatalog(context.Background(), "account", camoufoxnative.PageCatalog{
		Logging: []byte(`[null,null,null,null,null,0,4,null,null,0]`), Tier: []byte(`[0]`), Models: []byte(`[[]]`),
	})
	if err != nil || pages.reloads != 1 || transport.calls != 1 {
		t.Fatalf("reloads=%d calls=%d err=%v", pages.reloads, transport.calls, err)
	}
}

func (t *termsProtectedTransport) DoProtected(context.Context, GenerateRequest, RPCRequest) (*RPCResponse, error) {
	panic("unexpected generation")
}

func (t *termsProtectedTransport) DoProtectedApplet(_ context.Context, request AppletProtectedRequest, rpc RPCRequest) (*RPCResponse, error) {
	t.request, t.rpc, t.calls = request, rpc, t.calls+1
	return &RPCResponse{StatusCode: t.status, Header: http.Header{"Content-Type": {JSONProtobufContentType}}, Body: io.NopCloser(strings.NewReader("[]"))}, nil
}

func TestAcceptTermsUsesBoundProof(t *testing.T) {
	transport := &termsProtectedTransport{status: 200}
	client := NewClient(ClientOptions{Protected: transport})
	logging := []byte(`[null,null,null,null,null,0,4,null,null,0,null,null,null,null,1]`)
	for range 2 {
		if _, err := client.acceptTerms(context.Background(), "account", logging); err != nil {
			t.Fatal(err)
		}
	}
	if transport.calls != 1 || transport.request.ProofField != 12 || transport.request.Binding != "accept_terms 4 1 0 5" || transport.rpc.Method != "AcceptTerms" {
		t.Fatalf("wrong protected request: %+v", transport)
	}
	var body []any
	if err := json.Unmarshal(transport.rpc.Body, &body); err != nil {
		t.Fatal(err)
	}
	if len(body) != 12 || body[3] != false || body[4] != false || body[11] != "" {
		t.Fatalf("wrong terms body: %s", transport.rpc.Body)
	}
}

func TestAcceptTermsFailureNotCached(t *testing.T) {
	transport := &termsProtectedTransport{status: 403}
	client := NewClient(ClientOptions{Protected: transport})
	logging := []byte(`[null,null,null,null,null,0,4,null,null,1]`)
	for range 2 {
		if _, err := client.acceptTerms(context.Background(), "account", logging); err == nil {
			t.Fatal("403 accepted")
		}
	}
	if transport.calls != 2 || transport.request.Binding != "accept_terms 4 0 0 1" {
		t.Fatalf("failure cached or wrong binding: %+v", transport)
	}
}

func TestAcceptedTermsSkipRequest(t *testing.T) {
	client := NewClient(ClientOptions{})
	if _, err := client.acceptTerms(context.Background(), "account", []byte(`[null,null,null,null,null,1,4]`)); err != nil {
		t.Fatal(err)
	}
}
