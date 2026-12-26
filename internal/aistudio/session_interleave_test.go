package aistudio

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
)

type offlineSessionWorker struct{ *NativeWorker }

func (w offlineSessionWorker) Worker(context.Context, string, string) (ProtectedPreparer, error) {
	return w, nil
}

func (offlineSessionWorker) Prepare(_ context.Context, req ProtectedRequest) (PreparedProtectedRequest, error) {
	return PreparedProtectedRequest{Body: req.Body, Headers: make(http.Header)}, nil
}

type offlineSessionTransport func(*http.Request) (*http.Response, error)

func (f offlineSessionTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func offlineSessionState(value string) StorageState {
	var state StorageState
	for _, item := range signatureCookies {
		state.Cookies = append(state.Cookies, StateCookie{Name: item.name, Value: value, Domain: ".google.com", Path: "/", Expires: -1})
	}
	return state
}

func offlineSessionLease(t *testing.T, state StorageState) *AccountLease {
	t.Helper()
	account := &Account{ID: "offline@example.test", StoragePath: filepath.Join(t.TempDir(), "storage-state.json")}
	if err := WriteStorageState(account.StoragePath, state); err != nil {
		t.Fatal(err)
	}
	return &AccountLease{pool: &AccountPool{byID: map[string]*Account{account.ID: account}}, account: account}
}

// The mock checks consistency of synthetic login data; it does not contact Google.
func TestOfflineSessionInterleave(t *testing.T) {
	for _, tc := range []struct {
		name, setCookie string
		lastValue       string
	}{
		{"unchanged", "", "first"},
		{"unrelated_cookie", "decoration=changed; Domain=google.com; Path=/", "first"},
		{"auth_cookie", "SAPISID=second; Domain=.google.com; Path=/", "second"},
		{"auth_cookie_without_leading_dot", "SAPISID=second; Domain=google.com; Path=/", "second"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const generate, refresh = "/offline-generate", "/offline-refresh"
			state := offlineSessionState("first")
			lease := offlineSessionLease(t, state)
			signer := NewSigner()
			var sent []string
			client := &http.Client{Transport: offlineSessionTransport(func(req *http.Request) (*http.Response, error) {
				resp := &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}
				switch req.URL.Path {
				case refresh:
					resp.Header.Set("Set-Cookie", tc.setCookie)
				case generate:
					got := req.Header.Get("Authorization")
					fields := strings.Fields(got)
					if len(fields) < 2 {
						return nil, fmt.Errorf("missing test authorization")
					}
					stamp, _, _ := strings.Cut(fields[1], "_")
					seconds, err := strconv.ParseInt(stamp, 10, 64)
					if err != nil {
						return nil, fmt.Errorf("invalid test timestamp: %w", err)
					}
					var received StorageState
					for _, item := range req.Cookies() {
						if item.Name == "SAPISID" {
							sent = append(sent, item.Value)
						}
						received.Cookies = append(received.Cookies, StateCookie{Name: item.Name, Value: item.Value, Domain: ".google.com", Path: "/", Expires: -1})
					}
					want, err := signer.AuthorizationAt(received, time.Unix(seconds, 0))
					if err != nil || want != got {
						resp.StatusCode = http.StatusForbidden
					}
				default:
					return nil, fmt.Errorf("unrecognized offline test path")
				}
				return resp, nil
			})}
			session := &sessionCookies{state: state}
			page := &goWAARuntime{session: session, client: client}
			background := &goWAARuntime{session: session, client: client}
			worker := offlineSessionWorker{&NativeWorker{runtime: page}}
			transport := NewWorkerProtectedTransport(WorkerProtectedTransportOptions{Transport: &MakerSuiteHTTPTransport{signer: signer}, Workers: worker})
			ctx := ContextWithAccountLease(context.Background(), lease)
			rotated := false
			if tc.setCookie != "" {
				ctx = ContextWithRequestPhaseObserver(ctx, func(phase RequestPhase) {
					if phase != RequestPhaseSendingUpstream || rotated {
						return
					}
					rotated = true
					resp, err := background.do(ctx, http.MethodPost, aiStudioOrigin+refresh, nil, make(http.Header))
					if err != nil {
						t.Fatal(err)
					}
					resp.Body.Close()
				})
			}
			for range 2 {
				rpc := RPCRequest{URL: aiStudioOrigin + generate, Header: make(http.Header), Body: []byte("[]")}
				resp, err := transport.doPrepared(ctx, "", "", 1, "", AccountSelection{}, rpc)
				if err != nil {
					t.Fatal(err)
				}
				if err := resp.Body.Close(); err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("local status %d, want 200", resp.StatusCode)
				}
				t.Logf("local status %d", resp.StatusCode)
			}
			if len(sent) != 2 || sent[0] != "first" || sent[1] != tc.lastValue {
				t.Fatal("outgoing requests did not use one consistent cookie snapshot each")
			}
		})
	}
}

func TestOfflineSessionEquivalentCookieDomainsReplaceOldValue(t *testing.T) {
	const header = "SAPISID=second; Domain=google.com; Path=/"
	endpoint, err := url.Parse(aiStudioOrigin)
	if err != nil {
		t.Fatal(err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(endpoint, []*http.Cookie{{Name: "SAPISID", Value: "first", Domain: ".google.com", Path: "/"}})
	resp := http.Response{Header: http.Header{"Set-Cookie": {header}}}
	jar.SetCookies(endpoint, resp.Cookies())
	if saved := jar.Cookies(endpoint); len(saved) != 1 || saved[0].Value != "second" {
		t.Fatal("standard cookie jar did not replace the old cookie")
	}
	state := offlineSessionState("first")
	duplicate := state.Cookies[0]
	duplicate.Domain = "google.com"
	duplicate.Value = "duplicate"
	state.Cookies = append(state.Cookies, duplicate)
	distinct := duplicate
	distinct.Path = "/different"
	state.Cookies = append(state.Cookies, distinct)
	if err := state.MergeSetCookieHeaders([]string{header}, endpoint.String(), time.Now()); err != nil {
		t.Fatal(err)
	}
	value, ok := state.CookieValue("SAPISID", endpoint.String(), time.Now())
	wire, err := state.CookieHeader(endpoint.String(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !ok || value != "second" || strings.Count(wire, "SAPISID=") != 1 || len(state.Cookies) != 4 || state.Cookies[3] != distinct {
		t.Fatal("the new value did not replace duplicates while preserving a different path")
	}
	if err := state.MergeSetCookieHeaders([]string{"SAPISID=; Domain=.google.com; Path=/; Max-Age=0"}, endpoint.String(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, ok := state.CookieValue("SAPISID", endpoint.String(), time.Now()); ok {
		t.Fatal("expiration using the other domain spelling did not remove the cookie")
	}
}

func TestOfflineSessionLateSaveDoesNotOverwriteNewerState(t *testing.T) {
	old, newer := offlineSessionState("first"), offlineSessionState("second")
	first := offlineSessionLease(t, old)
	second := &AccountLease{pool: first.pool, account: first.account}
	ctx := context.Background()
	readStarted, continueSave := make(chan bool, 1), make(chan struct{})
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() {
		firstDone <- first.persistBrowserCookies(ctx, 0, func(context.Context) (StorageState, error) {
			acquired := first.account.storageMu.TryLock()
			if acquired {
				first.account.storageMu.Unlock()
			}
			readStarted <- !acquired
			<-continueSave
			return old, nil
		})
	}()
	serialized := <-readStarted
	go func() {
		secondDone <- second.persistBrowserCookies(ctx, 0, func(context.Context) (StorageState, error) { return newer, nil })
	}()
	close(continueSave)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	if err := <-secondDone; err != nil {
		t.Fatal(err)
	}
	if !serialized {
		t.Fatal("browser state was read out of save order")
	}
	if err := second.SaveStorageState(newer); err != nil {
		t.Fatal(err)
	}
	if err := first.persistBrowserCookies(ctx, 0, func(context.Context) (StorageState, error) {
		return StorageState{}, fmt.Errorf("an obsolete login should not be read")
	}); err != nil {
		t.Fatal(err)
	}
	saved, err := LoadStorageState(first.account.StoragePath)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Cookies[0].Value != newer.Cookies[0].Value {
		t.Fatal("the old state replaced the newer state")
	}
}

func TestOfflineSessionBoundRenewalDoesNotLeaveStaleBrowserState(t *testing.T) {
	browser := offlineSessionState("first")
	lease := offlineSessionLease(t, browser)
	const header = "SAPISID=second; Domain=google.com; Path=/"
	if err := lease.MergeSetCookieHeadersWithBrowser([]string{header}, aiStudioOrigin, time.Now(), func() error {
		if lease.account.storageMu.TryLock() {
			lease.account.storageMu.Unlock()
			return fmt.Errorf("browser update ran outside the persistence lock")
		}
		return browser.MergeSetCookieHeaders([]string{header}, aiStudioOrigin, time.Now())
	}); err != nil {
		t.Fatal(err)
	}
	if err := lease.persistBrowserCookies(context.Background(), 0, func(context.Context) (StorageState, error) { return browser, nil }); err != nil {
		t.Fatal(err)
	}
	saved, err := LoadStorageState(lease.account.StoragePath)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Cookies[0].Value != "second" {
		t.Fatal("a save before the browser caught up overwrote the renewal")
	}
}

func TestOfflineSessionDirectUpdateReachesPageBeforeSave(t *testing.T) {
	state := offlineSessionState("first")
	lease := offlineSessionLease(t, state)
	runtime := &goWAARuntime{session: &sessionCookies{state: state}}
	worker := &NativeWorker{runtime: runtime}
	pageWorkers.Store(lease.account.ID, worker)
	t.Cleanup(func() { pageWorkers.CompareAndDelete(lease.account.ID, worker) })
	ctx := context.Background()
	if err := lease.MergeSetCookieHeaders(ctx, []string{"SAPISID=second; Domain=google.com; Path=/"}, aiStudioOrigin, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := lease.persistBrowserCookies(ctx, 0, worker.BrowserStorageState); err != nil {
		t.Fatal(err)
	}
	saved, err := LoadStorageState(lease.account.StoragePath)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Cookies[0].Value != "second" || runtime.cookies().Cookies[0].Value != "second" {
		t.Fatal("the direct update was not preserved in both places")
	}
}

type offlinePageWorker struct{ *NativeWorker }

func (w offlinePageWorker) Worker(context.Context, string, string) (ProtectedPreparer, error) {
	return w, nil
}

type offlinePage struct {
	workerRuntime
	id   string
	next *offlinePage
	sent *[]string
}

func (p *offlinePage) Proof(context.Context, string, string) (string, error) { return p.id, nil }
func (p *offlinePage) ProtocolHeaders(context.Context) (http.Header, error) {
	return http.Header{"X-Offline-Page": {p.id}}, nil
}
func (p *offlinePage) StorageCookies(context.Context) ([]byte, error) {
	return json.Marshal(offlineSessionState("first").Cookies)
}
func (p *offlinePage) Reload(context.Context) (workerRuntime, error) { return p.next, nil }
func (p *offlinePage) Close() error                                  { return nil }

func (p *offlinePage) SendProtected(_ context.Context, _ string, headers http.Header, body []byte) (*camoufoxnative.ProtectedResponse, error) {
	if string(body) != `["`+p.id+`"]` {
		return nil, errors.New("request body was prepared on a different page")
	}
	*p.sent = append(*p.sent, p.id+":"+headers.Get("X-Offline-Page"))
	return &camoufoxnative.ProtectedResponse{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
}

func TestOfflineSessionPageReloadBeforeSend(t *testing.T) {
	for _, reloads := range []int{0, 1, 2} {
		t.Run(strconv.Itoa(reloads), func(t *testing.T) {
			var sent []string
			var page *offlinePage
			for i := reloads; i >= 0; i-- {
				page = &offlinePage{id: strconv.Itoa(i), next: page, sent: &sent}
			}
			worker := offlinePageWorker{&NativeWorker{runtime: page}}
			transport := NewWorkerProtectedTransport(WorkerProtectedTransportOptions{Transport: &MakerSuiteHTTPTransport{signer: NewSigner()}, Workers: worker})
			ctx := ContextWithAccountLease(context.Background(), offlineSessionLease(t, offlineSessionState("first")))
			remaining := reloads
			ctx = ContextWithRequestPhaseObserver(ctx, func(phase RequestPhase) {
				if phase == RequestPhaseSendingUpstream && remaining > 0 {
					remaining--
					if err := worker.Reload(ctx); err != nil {
						t.Fatal(err)
					}
				}
			})
			rpc := RPCRequest{URL: "https://example.test/generate", Header: make(http.Header), Body: []byte(`[null]`)}
			response, err := transport.doPrepared(ctx, "", "", 1, "", AccountSelection{}, rpc)
			if reloads == 2 {
				if !errors.Is(err, errPreparedPageChanged) || len(sent) != 0 {
					t.Fatalf("unstable page should fail locally without sending: err=%v sends=%v", err, sent)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := response.Body.Close(); err != nil {
				t.Fatal(err)
			}
			id := strconv.Itoa(reloads)
			if len(sent) != 1 || sent[0] != id+":"+id {
				t.Fatalf("want one send with the current page's own preparation, got %v", sent)
			}
		})
	}
}
