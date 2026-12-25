package aistudio

import (
	"context"
	stdtls "crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestBrowserCancelResetsUpstreamStreams(t *testing.T) {
	const streams = 32
	canceled := make(chan struct{}, streams)
	healthyRelease := make(chan struct{})
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthy" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			select {
			case <-healthyRelease:
				_, _ = io.WriteString(w, "ok")
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		canceled <- struct{}{}
	}))
	server.EnableHTTP2 = true
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.StartTLS()
	defer server.Close()
	rt, err := newBrowserRoundTripper("")
	if err != nil {
		t.Fatal(err)
	}
	transport := rt.(*browserRoundTripper)
	transport.http3 = nil
	transport.pool.dial = func(address string, _ bool, _ *connectionTiming) (net.Conn, error) {
		return stdtls.Dial("tcp", address, &stdtls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}})
	}
	// Keep the real Firefox transport settings, replacing only the local TLS dial.
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	healthy, err := client.Get(server.URL + "/healthy")
	if err != nil {
		t.Fatal(err)
	}
	defer healthy.Body.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	responses := make(chan *http.Response, streams)
	errors := make(chan error, streams)
	for range streams {
		go func() {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/waiting", nil)
			response, err := client.Do(req)
			if err != nil {
				errors <- err
				return
			}
			responses <- response
		}()
	}
	for range streams {
		select {
		case response := <-responses:
			defer response.Body.Close()
		case err := <-errors:
			t.Fatal(err)
		case <-time.After(5 * time.Second):
			t.Fatal("waiting for upstream response headers")
		}
	}
	started := time.Now()
	cancel()
	deadline := time.NewTimer(time.Second)
	defer deadline.Stop()
	for i := range streams {
		select {
		case <-canceled:
		case <-deadline.C:
			t.Fatalf("only %d/%d upstream streams stopped after cancellation without Body.Close", i, streams)
		}
	}
	t.Logf("all %d upstream streams canceled in %s", streams, time.Since(started))
	before := connections.Load()
	close(healthyRelease)
	body, err := io.ReadAll(healthy.Body)
	if err != nil || string(body) != "ok" {
		t.Fatalf("healthy request after cancellation: %q, %v", body, err)
	}
	if connections.Load() != before {
		t.Fatal("canceling streams closed the reusable HTTP/2 connection")
	}
}
