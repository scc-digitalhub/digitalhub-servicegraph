// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package http

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	ext "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/extension"
)

// passThrough is a minimal flow for the test factories: it copies the source
// to the sink (optionally slowly), closes the sink when the source ends and
// signals completion, as a real flow does.
func passThrough(source streams.Source, sink streams.Sink, delay time.Duration) (<-chan struct{}, error) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for v := range source.Out() {
			if delay > 0 {
				time.Sleep(delay)
			}
			if sink != nil {
				sink.In() <- v
			}
		}
		if sink != nil {
			close(sink.In())
			sink.AwaitCompletion()
		}
	}()
	return done, nil
}

type fakeFactory struct{}

func (f *fakeFactory) GenerateFlow(_ context.Context, source streams.Source, sink streams.Sink) (<-chan struct{}, error) {
	return passThrough(source, sink, 0)
}

type echoFactory struct{}

func (e *echoFactory) GenerateFlow(_ context.Context, source streams.Source, sink streams.Sink) (<-chan struct{}, error) {
	return passThrough(source, sink, 0)
}

type slowFactory struct{}

func (s *slowFactory) GenerateFlow(_ context.Context, source streams.Source, sink streams.Sink) (<-chan struct{}, error) {
	return passThrough(source, sink, 200*time.Millisecond)
}

// failingFactory cannot build a flow.
type failingFactory struct{}

func (failingFactory) GenerateFlow(context.Context, streams.Source, streams.Sink) (<-chan struct{}, error) {
	return nil, errors.New("node \"asr\" could not connect")
}

func TestNewConfigurationDefaults(t *testing.T) {
	c := NewConfiguration(-1, 0, 0, 0, 0)
	if c.Port == 0 {
		t.Fatalf("expected default port to be set")
	}
	if c.MaxInputSize == 0 {
		t.Fatalf("expected default max input size to be set")
	}
}

func TestNewHTTPEvent_ReadBody(t *testing.T) {
	body := "hello"
	req, err := http.NewRequest("POST", "http://example.com", strings.NewReader(body))
	if err != nil {
		t.Fatalf("failed to create request: %v", err)
	}
	ev, err := NewHTTPEvent(req, 1024)
	if err != nil {
		t.Fatalf("NewHTTPEvent error: %v", err)
	}
	if string(ev.GetBody()) != body {
		t.Fatalf("unexpected body: %s", string(ev.GetBody()))
	}
}

// A body over max_input_size is rejected; it used to be cut short silently
// and processed as if it were complete.
func TestHandleHttp_BodyTooLarge(t *testing.T) {
	req, _ := http.NewRequest("POST", "http://example.com", strings.NewReader("this body is too long"))
	if _, err := NewHTTPEvent(req, 5); !errors.Is(err, ErrBodyTooLarge) {
		t.Fatalf("expected ErrBodyTooLarge, got %v", err)
	}
	// Exactly at the limit is fine.
	req, _ = http.NewRequest("POST", "http://example.com", strings.NewReader("12345"))
	if ev, err := NewHTTPEvent(req, 5); err != nil || string(ev.GetBody()) != "12345" {
		t.Fatalf("a body at the limit must be accepted: %v", err)
	}

	for name, handler := range map[string]func(*HTTPSource) http.HandlerFunc{
		"sync":  func(s *HTTPSource) http.HandlerFunc { return s.handleHttp },
		"async": func(s *HTTPSource) http.HandlerFunc { return s.handleHttpAsync },
	} {
		conf := NewConfiguration(0, 0, 0, 1, 5)
		src := NewHTTPSource(conf)
		src.factory = &echoFactory{}
		w := httptest.NewRecorder()
		handler(src)(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("this body is too long")))
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: expected 413, got %d %s", name, w.Code, w.Body.String())
		}
	}
}

func TestWriteMessage_ContentTypePropagation(t *testing.T) {
	conf := NewConfiguration(0, 0, 0, 1, 1024)
	conf.Host = "127.0.0.1" // loopback only, so no other process can take over the port
	src := NewHTTPSource(conf)

	ctx := context.Background()

	// create event with content-type header
	headers := map[string]string{"content-type": "application/custom"}
	evt, _ := streams.NewGenericEvent(ctx, []byte("data"), "", "", headers, nil, 200)

	w := httptest.NewRecorder()
	src.writeMessage(ctx, w, evt)
	res := w.Result()
	if res.Header.Get("Content-Type") != "application/custom" {
		t.Fatalf("expected Content-Type propagated, got %s", res.Header.Get("Content-Type"))
	}
}

// errReadCloser simulates a body that errors on Read
type errReadCloser struct{}

func (e *errReadCloser) Read(p []byte) (n int, err error) { return 0, errors.New("read error") }
func (e *errReadCloser) Close() error                     { return nil }

func TestNewHTTPEvent_ReadError(t *testing.T) {
	req := &http.Request{Body: &errReadCloser{}}
	_, err := NewHTTPEvent(req, 1024)
	if err == nil {
		t.Fatalf("expected error from NewHTTPEvent when body read fails")
	}
}

func TestHTTPEvent_Getters(t *testing.T) {
	body := "ok"
	req := httptest.NewRequest(http.MethodPost, "http://example.com/path?q=1&x=a", strings.NewReader(body))
	req.Header.Set("X-Test", "v")
	ev, err := NewHTTPEvent(req, 1024)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ev.GetURL() == "" {
		t.Fatalf("expected URL")
	}
	if ev.GetMethod() != http.MethodPost {
		t.Fatalf("expected POST method")
	}
	if ev.GetPath() != "/path" {
		t.Fatalf("expected path /path")
	}
	if ev.GetField("q") != "1" {
		t.Fatalf("expected q=1")
	}
	fields := ev.GetFields()
	if fields["x"] != "a" {
		t.Fatalf("expected x=a")
	}
	headers := ev.GetHeaders()
	if headers["X-Test"] != "v" {
		t.Fatalf("expected header X-Test=v")
	}
	if len(ev.GetBody()) != len(body) {
		t.Fatalf("body length mismatch")
	}
}

func TestWriteMessage_ByteAndStringAndDefault(t *testing.T) {
	conf := NewConfiguration(0, 0, 0, 1, 1024)
	conf.Host = "127.0.0.1" // loopback only, so no other process can take over the port
	src := NewHTTPSource(conf)

	ctx := context.Background()
	// []byte
	w := httptest.NewRecorder()
	src.writeMessage(ctx, w, []byte("bin"))
	res := w.Result()
	if res.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("expected octet-stream, got %s", res.Header.Get("Content-Type"))
	}

	// string
	w = httptest.NewRecorder()
	src.writeMessage(ctx, w, "text")
	res = w.Result()
	if res.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("expected text/plain, got %s", res.Header.Get("Content-Type"))
	}

	// default (unsupported type) - use an int
	w = httptest.NewRecorder()
	src.writeMessage(ctx, w, 12345)
	res = w.Result()
	if res.Header.Get("Content-Type") == "" {
		t.Fatalf("expected content-type to be set even for unsupported type")
	}
}

func TestHTTPSourceProcessor_ConvertAndValidate(t *testing.T) {
	proc := &HTTPSourceProcessor{}
	// valid spec
	spec := model.InputSpec{Kind: "http", Spec: map[string]interface{}{"port": 9090, "read_timeout": 1, "write_timeout": 1, "process_timeout": 1, "max_input_size": 1024}}
	src, err := proc.Convert(spec)
	if err != nil || src == nil {
		t.Fatalf("expected convert to succeed: %v", err)
	}
	// validate should pass
	if err := proc.Validate(spec); err != nil {
		t.Fatalf("expected validate to pass, got %v", err)
	}

	// invalid spec: bad port
	spec2 := model.InputSpec{Kind: "http", Spec: map[string]interface{}{"port": -1}}
	if err := proc.Validate(spec2); err == nil {
		t.Fatalf("expected validate to fail for invalid port")
	}
}

// TestHandleHttp_Post and others from http_handlers_test.go
func TestHandleHttp_Post(t *testing.T) {
	conf := NewConfiguration(0, 0, 0, 1, 1024)
	conf.Host = "127.0.0.1" // loopback only, so no other process can take over the port
	src := NewHTTPSource(conf)

	// set a fake factory so chainProcessor has a non-nil factory
	src.factory = &echoFactory{}

	body := `{"value":"x"}`
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader([]byte(body)))
	w := httptest.NewRecorder()

	src.handleHttp(w, req)

	res := w.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", res.StatusCode)
	}
}

func TestHandleHttp_NonPost(t *testing.T) {
	conf := NewConfiguration(0, 0, 0, 1, 1024)
	conf.Host = "127.0.0.1" // loopback only, so no other process can take over the port
	src := NewHTTPSource(conf)
	// prevent nil factory usage later
	src.factory = &echoFactory{}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	w := httptest.NewRecorder()
	src.handleHttp(w, req)
	res := w.Result()
	if res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", res.StatusCode)
	}
}

func TestHandleHttpAsync_Ack(t *testing.T) {
	conf := NewConfiguration(0, 0, 0, 1, 1024)
	conf.Host = "127.0.0.1" // loopback only, so no other process can take over the port
	src := NewHTTPSource(conf)

	out := make(chan any, 1)
	sink := ext.NewChanSink(out)

	// Avoid StartAsync (it starts a real HTTP server). Instead set up input and run flow.
	src.factory = &echoFactory{}
	src.input = make(chan any)
	if _, err := src.factory.GenerateFlow(context.Background(), ext.NewChanSource(src.input), sink); err != nil {
		t.Fatal(err)
	}

	body := `{"v":"a"}`
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader([]byte(body)))
	w := httptest.NewRecorder()
	src.handleHttpAsync(w, req)

	// close input to let flow finish
	close(src.input)

	select {
	case <-out:
	default:
	}

	res := w.Result()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 ack, got %d", res.StatusCode)
	}
}

// startSource runs start in the background and waits for the listener.
func startSource(t *testing.T, src *HTTPSource, start func(ctx context.Context) error) (cancel context.CancelFunc, done chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan error, 1)
	go func() { done <- start(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for src.Port() == 0 {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("source did not start listening")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return cancel, done
}

func waitStopped(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("source returned an error: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("source did not return after its context was cancelled")
	}
}

// The source stops when its context is cancelled; it installs no signal
// handlers of its own.
func TestStart_StopsWhenContextIsCancelled(t *testing.T) {
	conf := NewConfiguration(0, 0, 0, 1, 1024)
	conf.Host = "127.0.0.1" // loopback only, so no other process can take over the port
	src := NewHTTPSource(conf)

	cancel, done := startSource(t, src, func(ctx context.Context) error { return src.Start(ctx, &fakeFactory{}) })
	if !src.Ready() {
		t.Error("a listening source must report ready")
	}
	cancel()
	waitStopped(t, done)
	if src.Ready() {
		t.Error("a stopped source must not report ready")
	}
}

// Stopping an asynchronous source drains it: every acknowledged event reaches
// the sink, and the sink is closed, before StartAsync returns.
func TestStartAsync_DrainsAcknowledgedEventsOnStop(t *testing.T) {
	conf := NewConfiguration(0, 0, 0, 5, 1024)
	conf.Host = "127.0.0.1" // loopback only, so no other process can take over the port
	src := NewHTTPSource(conf)

	out := make(chan any, 16)
	cancel, done := startSource(t, src, func(ctx context.Context) error {
		return src.StartAsync(ctx, &slowFactory{}, ext.NewChanSink(out))
	})

	// No keep-alive: a connection the client opened but has not used yet
	// would make the server wait (net/http treats such a connection as busy
	// for up to 5 s when shutting down), which is not what this test measures.
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	const n = 3
	for i := 0; i < n; i++ {
		resp, err := client.Post("http://"+src.ListenAddr()+"/", "text/plain", strings.NewReader("event"))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected an acknowledgement, got %d", resp.StatusCode)
		}
	}
	cancel() // events are still inside the slow flow
	waitStopped(t, done)

	delivered := 0
	for range out { // closed by the flow: the loop ends
		delivered++
	}
	if delivered != n {
		t.Fatalf("%d of %d acknowledged events reached the sink", delivered, n)
	}
}

// A flow that cannot be built is an error returned by StartAsync, and a 502
// for the request in request/reply mode; in neither case a panic.
func TestFlowBuildFailureIsReported(t *testing.T) {
	conf := NewConfiguration(0, 0, 0, 1, 1024)
	conf.Host = "127.0.0.1" // loopback only, so no other process can take over the port

	err := NewHTTPSource(conf).StartAsync(context.Background(), failingFactory{}, ext.NewChanSink(make(chan any, 1)))
	if err == nil || !strings.Contains(err.Error(), "could not connect") {
		t.Fatalf("expected the build error from StartAsync, got %v", err)
	}

	src := NewHTTPSource(conf)
	src.factory = failingFactory{}
	w := httptest.NewRecorder()
	src.handleHttp(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("x")))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "could not connect") {
		t.Fatalf("expected a 502 naming the cause, got %d %s", w.Code, w.Body.String())
	}
}

func TestGetTimestamp(t *testing.T) {
	body := "ok"
	req := httptest.NewRequest(http.MethodPost, "http://example.com/path", strings.NewReader(body))
	ev, err := NewHTTPEvent(req, 1024)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ev.GetTimestamp().IsZero() {
		t.Fatalf("expected non-zero timestamp")
	}
}

func TestValidate_NegativeTimeouts(t *testing.T) {
	proc := &HTTPSourceProcessor{}
	// negative read timeout
	spec := model.InputSpec{Kind: "http", Spec: map[string]interface{}{"read_timeout": -1}}
	if err := proc.Validate(spec); err == nil {
		t.Fatalf("expected validate to fail for negative read_timeout")
	}
	// negative write timeout
	spec2 := model.InputSpec{Kind: "http", Spec: map[string]interface{}{"write_timeout": -1}}
	if err := proc.Validate(spec2); err == nil {
		t.Fatalf("expected validate to fail for negative write_timeout")
	}
	// negative process timeout
	spec3 := model.InputSpec{Kind: "http", Spec: map[string]interface{}{"process_timeout": -1}}
	if err := proc.Validate(spec3); err == nil {
		t.Fatalf("expected validate to fail for negative process_timeout")
	}
	// negative max input size
	spec4 := model.InputSpec{Kind: "http", Spec: map[string]interface{}{"max_input_size": -1}}
	if err := proc.Validate(spec4); err == nil {
		t.Fatalf("expected validate to fail for negative max_input_size")
	}
}

func TestHandleHttp_ProcessingTimeout(t *testing.T) {
	// use a configuration with zero ProcessTimeout (no defaults applied)
	conf := &Configuration{Host: "127.0.0.1", Port: 0, ReadTimeout: 0, WriteTimeout: 0, ProcessTimeout: 0, MaxInputSize: 1024}
	src := NewHTTPSource(conf)

	// slowFactory (package-level) delays forwarding so processing exceeds timeout
	src.factory = &slowFactory{}

	body := `{"v":"a"}`
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader([]byte(body)))
	w := httptest.NewRecorder()
	src.handleHttp(w, req)
	res := w.Result()
	if res.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 Processing timeout, got %d", res.StatusCode)
	}
}

func TestHandleHttpAsync_ProcessingTimeout(t *testing.T) {
	conf := &Configuration{Host: "127.0.0.1", Port: 0, ReadTimeout: 0, WriteTimeout: 0, ProcessTimeout: 0, MaxInputSize: 1024}
	src := NewHTTPSource(conf)
	src.input = make(chan any)

	body := `{"v":"a"}`
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader([]byte(body)))
	w := httptest.NewRecorder()
	src.handleHttpAsync(w, req)
	res := w.Result()
	if res.StatusCode != http.StatusGatewayTimeout {
		t.Fatalf("expected 504 Processing timeout, got %d", res.StatusCode)
	}
}

func TestConvert_Failure(t *testing.T) {
	proc := &HTTPSourceProcessor{}
	// pass a map with wrong types to cause util.Convert to fail
	spec := model.InputSpec{Kind: "http", Spec: map[string]interface{}{"port": "not-a-number"}}
	_, err := proc.Convert(spec)
	if err == nil {
		t.Fatalf("expected Convert to fail for invalid spec type")
	}
}

func TestValidate_PortTooLarge(t *testing.T) {
	proc := &HTTPSourceProcessor{}
	spec := model.InputSpec{Kind: "http", Spec: map[string]interface{}{"port": 70000}}
	if err := proc.Validate(spec); err == nil {
		t.Fatalf("expected validate to fail for port > 65535")
	}
}

// multiFactory's flow answers every input with several results.
type multiFactory struct {
	results int
	done    chan struct{}
}

func (f *multiFactory) GenerateFlow(_ context.Context, source streams.Source, sink streams.Sink) (<-chan struct{}, error) {
	go func() {
		defer close(f.done)
		for v := range source.Out() {
			for i := 0; i < f.results; i++ {
				sink.In() <- v
			}
		}
		close(sink.In())
	}()
	return f.done, nil
}

// In request/reply mode only the first result is returned; the others used to
// fill the reply channel and block the request's flow for ever.
func TestHandleHttp_ExtraResultsDoNotBlockTheFlow(t *testing.T) {
	src := NewHTTPSource(NewConfiguration(0, 0, 0, 5, 1024))
	factory := &multiFactory{results: 5, done: make(chan struct{})}
	src.factory = factory

	w := httptest.NewRecorder()
	src.handleHttp(w, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("x")))
	if w.Code != http.StatusOK || w.Body.String() != "x" {
		t.Fatalf("expected the first result, got %d %q", w.Code, w.Body.String())
	}
	select {
	case <-factory.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the request's flow is still blocked after the reply was written")
	}
}

// The largest max_input_size is accepted by validation; reading one byte
// more than it used to wrap to a negative limit, and every body was read as
// empty.
func TestNewHTTPEvent_LargestInputLimit(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1}`))
	ev, err := NewHTTPEventAsync(context.Background(), r, math.MaxInt64)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(ev.GetBody()); got != `{"a":1}` {
		t.Fatalf("body = %q, want the request body", got)
	}
}
