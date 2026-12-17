// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package httpclient

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"strings"
	"time"
)

func makeClientWithServer(ts *httptest.Server) *HttpClient {
	conf := Configuration{URL: ts.URL, Method: "GET", NumInstances: 1}
	hc := NewHttpClient(conf)
	// replace default http client with one that hits the test server
	hc.httpClient = ts.Client()
	return hc
}

func TestCall_Success(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok-body")
	}))
	defer ts.Close()

	hc := makeClientWithServer(ts)
	// prepare an event with body
	ev := streams.NewEventFrom(context.Background(), []byte("in"))
	out, _ := hc.call(ev)
	if string(out.GetBody()) != "ok-body" {
		t.Fatalf("expected ok-body, got: %s", string(out.GetBody()))
	}
}

func TestCall_NetworkError(t *testing.T) {
	// create a client that points to a non-routable address to force error
	conf := Configuration{URL: "http://127.0.0.1:0", Method: "GET", NumInstances: 1}
	hc := NewHttpClient(conf)
	// call with an event
	out, _ := hc.call(streams.NewEventFrom(context.Background(), []byte("in")))
	// expect an error event (contains {"error": ...})
	if out.GetStatus() == 200 {
		t.Fatalf("expected non-200 status on network error")
	}
}

// An unexpected panic while processing an event fails that event and leaves
// the worker running; the worker used to exit, after which the node consumed
// nothing more and the flow stalled.
func TestProcess_PanicFailsTheEventNotTheWorker(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer ts.Close()

	conf := NewConfiguration(ts.URL, "POST", nil, nil, 1)
	hc := NewHttpClient(*conf)
	working := hc.httpClient
	hc.httpClient = nil // the next call dereferences a nil client

	send := func(body string) streams.Event {
		ev, _ := streams.NewGenericEvent(context.Background(), []byte(body), "", "", nil, nil, 200)
		hc.In() <- ev
		select {
		case out := <-hc.Out():
			return out.(streams.Event)
		case <-time.After(3 * time.Second):
			t.Fatal("the node produced nothing: its worker is gone")
			return nil
		}
	}
	failed := send("first")
	if failed.GetStatus() != http.StatusInternalServerError || !strings.Contains(string(failed.GetBody()), "failed unexpectedly") {
		t.Fatalf("expected a 500 error event, got %d %s", failed.GetStatus(), failed.GetBody())
	}

	hc.httpClient = working
	if ok := send("second"); ok.GetStatus() != http.StatusOK || string(ok.GetBody()) != "ok" {
		t.Fatalf("the worker must keep processing after a panic, got %d %s", ok.GetStatus(), ok.GetBody())
	}
	close(hc.In())
}
