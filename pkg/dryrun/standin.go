// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

// standIn takes the place of the service a node calls during a dry run. It
// is a server on a loopback port: the node is pointed at it, and sends its
// requests as it would to the service. The stand-in accepts whatever it is
// sent, records what that was, and answers with the content of the file
// named for the node. Without a file it has no answer, and says so to the
// node, which fails.
type standIn interface {
	// redirect points the node at the stand-in.
	redirect(node *model.Node) error
	close()
}

// newStandIn starts the stand-in of a node that calls a service, and reads
// the answer named for it.
func newStandIn(call Call, rec *recorder) (standIn, error) {
	answering := answering{node: call.Node, rec: rec}
	if call.Answer != "" {
		body, err := os.ReadFile(call.Answer)
		if err != nil {
			return nil, fmt.Errorf("the answer of node %q: %w", call.Node, err)
		}
		answering.file, answering.body = call.Answer, body
	}
	switch call.Kind {
	case "http", "openai":
		// An OpenAI server is an HTTP server: the answer of an operation is
		// the document, or the audio, it returns.
		setting := "url"
		if call.Kind == "openai" {
			setting = "base_url"
		}
		return newHTTPStandIn(answering, setting)
	case "websocket":
		return newSocketStandIn(answering)
	case "openinference":
		return newInferenceStandIn(answering)
	}
	return nil, fmt.Errorf("node %q: no stand-in for a node of kind %q", call.Node, call.Kind)
}

// answering is what every stand-in has: the node it answers, and the answer.
type answering struct {
	node string
	rec  *recorder
	// file is the answer file, empty when none was named; body its content.
	file string
	body []byte
}

// received records a request and what was done with it, and returns whether
// there is an answer to give.
func (a *answering) received(request string) bool {
	if a.file == "" {
		a.rec.standIn(a.node, fmt.Sprintf("received %s; no answer to give", request))
		a.rec.noAnswer(a.node, a.noAnswer())
		return false
	}
	a.rec.standIn(a.node, fmt.Sprintf("received %s; answered with %s", request, filepath.Base(a.file)))
	return true
}

// noAnswer says why the stand-in cannot answer.
func (a *answering) noAnswer() string {
	return fmt.Sprintf("dry run: node %q calls a service, and no answer is named for it: record or write one, and name it with --answer %s=<file>", a.node, a.node)
}

// sniff gives the content type of content that comes without one.
func sniff(body []byte) string {
	if media := payload.SniffMedia(body); media != "" {
		return media
	}
	if json.Valid(body) {
		return "application/json"
	}
	if utf8.Valid(body) {
		return "text/plain; charset=utf-8"
	}
	return "application/octet-stream"
}

// server is an HTTP server on a loopback port.
type server struct {
	listener net.Listener
	http     *http.Server
}

func serve(handler http.Handler) (*server, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("cannot start a stand-in: %w", err)
	}
	s := &server{listener: listener, http: &http.Server{Handler: handler}}
	go func() { _ = s.http.Serve(listener) }()
	return s, nil
}

func (s *server) host() string { return s.listener.Addr().String() }

func (s *server) close() { _ = s.http.Close() }

// relocate returns an address with the given scheme and the host of the
// stand-in, and the path and query the node wrote: the service is elsewhere,
// and is still asked the same thing.
func relocate(address, scheme, host string) (string, error) {
	parsed, err := url.Parse(address)
	if err != nil {
		return "", fmt.Errorf("the address %q cannot be read: %w", address, err)
	}
	parsed.Scheme = scheme
	parsed.Host = host
	return parsed.String(), nil
}

// refuse answers a request the stand-in has no answer for, as a service
// that fails would: the node turns it into an error event, which is what the
// trace shows.
func refuse(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// The message is for a reader: its < and > stay as they are.
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(map[string]string{"error": message})
}

// ─── A service called over HTTP, the OpenAI API included ─────────────────────

type httpStandIn struct {
	answering
	// setting is the setting of the node that holds the address.
	setting string
	server  *server
}

func newHTTPStandIn(answering answering, setting string) (standIn, error) {
	s := &httpStandIn{answering: answering, setting: setting}
	server, err := serve(http.HandlerFunc(s.handle))
	if err != nil {
		return nil, err
	}
	s.server = server
	return s, nil
}

func (s *httpStandIn) close() { s.server.close() }

func (s *httpStandIn) redirect(node *model.Node) error {
	target, err := relocate(text(node.Config.Spec[s.setting]), "http", s.server.host())
	if err != nil {
		return err
	}
	node.Config.Spec[s.setting] = target
	return nil
}

func (s *httpStandIn) handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		refuse(w, http.StatusBadRequest, err.Error())
		return
	}
	request := fmt.Sprintf("%s %s, %s", r.Method, r.URL.RequestURI(), describeRequest(body, r.Header.Get("Content-Type")))
	if names := headerNames(r.Header); len(names) > 0 {
		request += ", headers: " + strings.Join(names, ", ")
	}
	s.rec.request(s.node, body, r.Header.Get("Content-Type"))
	if !s.received(request) {
		refuse(w, http.StatusNotImplemented, s.noAnswer())
		return
	}
	w.Header().Set("Content-Type", sniff(s.body))
	_, _ = w.Write(s.body)
}

// usualHeaders are the headers every request has, or that say nothing of
// the graph: they are left out of the trace.
var usualHeaders = map[string]bool{
	"Accept": true, "Accept-Encoding": true, "Connection": true, "Content-Length": true, "Content-Type": true,
	"Host": true, "User-Agent": true, "Traceparent": true, "Tracestate": true, "X-Event-Id": true,
}

// headerNames returns the names of the headers of a request besides the
// usual ones, sorted: what the node was configured to send, and what it
// forwards of the caller's. The values are left out: they may be
// credentials.
func headerNames(header http.Header) []string {
	var names []string
	for name := range header {
		if !usualHeaders[http.CanonicalHeaderKey(name)] {
			names = append(names, http.CanonicalHeaderKey(name))
		}
	}
	sort.Strings(names)
	return names
}

// describeRequest describes the body of a request as an event is described;
// a form by its fields.
func describeRequest(body []byte, contentType string) string {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" {
		return describeBody(body, contentType)
	}
	reader := multipart.NewReader(strings.NewReader(string(body)), params["boundary"])
	var fields []string
	for {
		part, err := reader.NextPart()
		if err != nil {
			break
		}
		field := part.FormName()
		if part.FileName() != "" {
			field += " (a file)"
		}
		fields = append(fields, field)
	}
	sort.Strings(fields)
	return fmt.Sprintf("a form {%s}", strings.Join(fields, ", "))
}

// ─── A service called over a WebSocket ───────────────────────────────────────

// socketStandIn answers every message it receives with the answer of the
// node. A real service of this kind may answer when it likes, or not at
// all: that is not something a file can say.
type socketStandIn struct {
	answering
	server *server
}

func newSocketStandIn(answering answering) (standIn, error) {
	s := &socketStandIn{answering: answering}
	server, err := serve(http.HandlerFunc(s.handle))
	if err != nil {
		return nil, err
	}
	s.server = server
	return s, nil
}

func (s *socketStandIn) close() { s.server.close() }

func (s *socketStandIn) redirect(node *model.Node) error {
	target, err := relocate(text(node.Config.Spec["url"]), "ws", s.server.host())
	if err != nil {
		return err
	}
	node.Config.Spec["url"] = target
	return nil
}

var upgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

func (s *socketStandIn) handle(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(maxInput)
	for {
		messageType, message, err := conn.ReadMessage()
		if err != nil {
			return
		}
		kind := "binary"
		if messageType == websocket.TextMessage {
			kind = "text"
		}
		if !s.received(fmt.Sprintf("a %s message, %s", kind, describeBody(message, ""))) {
			// A socket has no status to refuse with: the message is left
			// without an answer, and the run says why there is no result.
			continue
		}
		answerType := websocket.BinaryMessage
		if textual(sniff(s.body)) {
			answerType = websocket.TextMessage
		}
		if err := conn.WriteMessage(answerType, s.body); err != nil {
			return
		}
	}
}
