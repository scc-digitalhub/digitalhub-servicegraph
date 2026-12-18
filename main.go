// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/app"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/dryrun"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/rtsp/h264"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"

	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/httpclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/media"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/openaiclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/openinferenceclient"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/transform"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/nodes/wsclient"

	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/base"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/errorlog"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/mjpeg"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/webhook"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sinks/websocket"

	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/http"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/mjpeg"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/rtsp"
	_ "github.com/scc-digitalhub/digitalhub-servicegraph/pkg/sources/websocket"
)

// validateFlag selects the validate mode: the graph is read and checked as it
// would be at start-up, and the process exits without running it.
const validateFlag = "--validate"

// dryRunFlag selects the dry run: one input is run through the graph, with
// every service it calls replaced by a stand-in (see package dryrun), and the
// process exits. The other flags are its options.
const (
	dryRunFlag = "--dry-run"
	// inputFlag names the input file; answerFlag the file a node that calls
	// a service is answered with (<node>=<file>, once per node); expectFlag
	// an expression the result must satisfy.
	inputFlag  = "--input"
	answerFlag = "--answer"
	expectFlag = "--expect"
	// framesFlag is the number of frames a camera source delivers.
	framesFlag = "--frames"
	// contentTypeFlag, headerFlag and fieldFlag describe an HTTP request:
	// its content type, a header and a query field (<name>=<value>).
	contentTypeFlag = "--content-type"
	headerFlag      = "--header"
	fieldFlag       = "--field"
	// jsonFlag asks for the report as a JSON document.
	jsonFlag = "--json"
)

const usage = `Usage:
  servicegraph <config.yaml> [key=value ...]             run the graph
  servicegraph --validate <config.yaml> [--json] [key=value ...]
                                                         check the graph without running it: every error,
                                                         and warnings for what is valid and likely not meant
  servicegraph --dry-run <config.yaml> --input <file> [--answer <node>=<file> ...] [--expect <expression>]
               [--frames <n>] [--content-type <type>] [--header <name>=<value> ...] [--field <name>=<value> ...]
               [--json] [key=value ...]
                                                         run one input through the graph without starting its
                                                         source or sinks and without calling a service: every
                                                         node that calls one is answered with the file named
                                                         for it
  servicegraph --version                                 print the version and what the binary was built with
  servicegraph --help                                    print this text
  servicegraph --healthcheck                             probe the health endpoint of a running instance`

// version is the release the binary was built from. It is set at build time
// (-ldflags "-X main.version=..."; see the Makefile); a plain "go build"
// leaves it as it is here.
var version = "dev"

// versionLine says which release this binary is and what it was built with:
// the media variant (build tags openh264 and libjpegturbo) differs from the
// default one in the last two.
func versionLine() string {
	return fmt.Sprintf("servicegraph %s (jpeg_codec=%s h264=%t)", version, payload.JPEGCodec, h264.Available)
}

func main() {
	initLogger()
	if len(os.Args) >= 2 && os.Args[1] == "--healthcheck" {
		healthCheck()
		return
	}
	if len(os.Args) >= 2 && (os.Args[1] == "--help" || os.Args[1] == "-h") {
		fmt.Println(usage)
		return
	}
	if len(os.Args) >= 2 && os.Args[1] == "--version" {
		fmt.Println(versionLine())
		return
	}
	validate, dry, options, args, err := parseFlags(os.Args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	if len(args) < 1 {
		fmt.Println(usage)
		os.Exit(1)
	}
	configPath := args[0]
	params, err := parseParams(args[1:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid parameter: %v\n", err)
		os.Exit(1)
	}
	if validate {
		if options.json {
			// The document says what is wrong: nothing else is written.
			if err := validateJSON(configPath, params, os.Stdout); err != nil {
				os.Exit(1)
			}
			return
		}
		if err := validateConfig(configPath, params, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "%s: invalid: %v\n", configPath, err)
			os.Exit(1)
		}
		return
	}
	if dry {
		// The nodes log every failed event; in a dry run a failure is in
		// the report. LOG_LEVEL still decides when it is set.
		if os.Getenv("LOG_LEVEL") == "" {
			slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
		}
		if err := dryRun(configPath, params, options, os.Stdout); err != nil {
			// With --json, the document of a graph that is not valid says
			// what is wrong: nothing else is written.
			if !errors.Is(err, errInvalid) {
				fmt.Fprintf(os.Stderr, "%v\n", err)
			}
			os.Exit(1)
		}
		return
	}
	simpleYaml(configPath, params)
}

// parseFlags reads the command line, without the name of the program: the
// mode (--validate or --dry-run), the options of a dry run, and the other
// arguments (the configuration file and the parameter overrides). The flags
// may come before or after the configuration file. What cannot be meant is
// refused: both modes at once, an option of a mode that is not selected, and
// a flag that takes one value given twice.
func parseFlags(osArgs []string) (validate, dry bool, options dryRunOptions, args []string, err error) {
	dryRunOptionGiven := ""
	args = make([]string, 0, len(osArgs))
	for i := 0; i < len(osArgs); i++ {
		arg := osArgs[i]
		// A flag with a value is written --flag value or --flag=value.
		flag, value, joined := strings.Cut(arg, "=")
		valued := map[string]bool{inputFlag: true, answerFlag: true, expectFlag: true, framesFlag: true,
			contentTypeFlag: true, headerFlag: true, fieldFlag: true}[flag]
		switch {
		case arg == validateFlag:
			validate = true
		case arg == dryRunFlag:
			dry = true
		case arg == jsonFlag:
			options.json = true
		case valued:
			if !joined {
				if i+1 >= len(osArgs) {
					return false, false, options, nil, fmt.Errorf("%s needs a value", flag)
				}
				i++
				value = osArgs[i]
			}
			if err := options.set(flag, value); err != nil {
				return false, false, options, nil, err
			}
			dryRunOptionGiven = flag
		default:
			args = append(args, arg)
		}
	}
	switch {
	case validate && dry:
		return false, false, options, nil, fmt.Errorf("%s and %s cannot be given together", validateFlag, dryRunFlag)
	case !dry && dryRunOptionGiven != "":
		return false, false, options, nil, fmt.Errorf("%s is an option of %s", dryRunOptionGiven, dryRunFlag)
	case options.json && !dry && !validate:
		return false, false, options, nil, fmt.Errorf("%s is an option of %s and of %s", jsonFlag, validateFlag, dryRunFlag)
	}
	return validate, dry, options, args, nil
}

// loadGraph reads the graph of a configuration file and applies the
// parameter overrides.
func loadGraph(path string, params map[string]string) (*model.Graph, error) {
	modelReader, err := model.NewReader()
	if err != nil {
		return nil, fmt.Errorf("failed to create model reader: %w", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("failed to open config %s: %w", path, err)
	}
	defer file.Close()
	graph, err := modelReader.ReadYAMLWithParams(file, params)
	if err != nil {
		return nil, fmt.Errorf("failed to parse config: %w", err)
	}
	return graph, nil
}

// validation is what checking a configuration file found.
type validation struct {
	File  string `json:"file"`
	Valid bool   `json:"valid"`
	// Source and Flow describe a valid graph in a line each.
	Source string `json:"source,omitempty"`
	Flow   string `json:"flow,omitempty"`
	// Diagnostics are the errors of a graph that is not valid, all of them,
	// or the warnings of one that is.
	Diagnostics []app.Diagnostic `json:"diagnostics"`
}

// check checks a configuration file the way starting the application does:
// the file is read, environment variables and parameter overrides are
// applied, and the graph is validated (the kinds and settings of the source,
// nodes and sinks, the structure of the flow, and every expression and
// template, which are compiled). Nothing is started: no port is opened, no
// service or stream is contacted and no file is written, so a graph that is
// valid can still fail to start where it runs (a port in use, a service
// that cannot be reached).
//
// A graph that is not valid is reported with every error that does not
// depend on another, in the order start-up would meet them: starting stops
// at the first. A file that cannot be read as a graph (not YAML, a key that
// does not exist) has that one error. A valid graph is reported with the
// warnings of app.Warnings.
func check(path string, params map[string]string) validation {
	result := validation{File: path, Diagnostics: []app.Diagnostic{}}
	graph, err := loadGraph(path, params)
	if err != nil {
		result.Diagnostics = append(result.Diagnostics, app.Diagnostic{Severity: app.SeverityError, Message: err.Error()})
		return result
	}
	if found := app.Diagnose(*graph); len(found) > 0 {
		result.Diagnostics = found
		return result
	}
	result.Valid = true
	result.Source = describeSource(graph)
	result.Flow = describeFlow(graph.Flow)
	// The credentials written in the file are looked for in its text, before
	// the placeholders of environment variables are replaced.
	source, _ := os.ReadFile(path)
	result.Diagnostics = append(result.Diagnostics, app.Warnings(*graph, source)...)
	return result
}

// validateConfig checks a configuration file (see check). On success it
// writes a short description of the graph to out, and its warnings. The
// error of a graph that is not valid says everything that is wrong with it,
// one thing per line.
func validateConfig(path string, params map[string]string, out io.Writer) error {
	result := check(path, params)
	if !result.Valid {
		return invalid(result)
	}
	writeValid(out, result)
	return nil
}

// invalid is the error of a graph that is not valid: every error, one per
// line, each line after the first prefixed as the caller prefixes the first.
func invalid(result validation) error {
	messages := make([]string, len(result.Diagnostics))
	for i, diagnostic := range result.Diagnostics {
		messages[i] = diagnostic.Message
	}
	return errors.New(strings.Join(messages, "\n"+result.File+": invalid: "))
}

// writeValid describes a valid graph in a few lines, with its warnings.
func writeValid(out io.Writer, result validation) {
	fmt.Fprintf(out, "%s: valid\n", result.File)
	fmt.Fprintf(out, "  source: %s\n", result.Source)
	fmt.Fprintf(out, "  flow:   %s\n", result.Flow)
	for _, diagnostic := range result.Diagnostics {
		fmt.Fprintf(out, "  warning: %s\n", diagnostic.Message)
	}
}

// errInvalid is what validateJSON ends with for a graph that is not valid:
// the document it wrote says why.
var errInvalid = errors.New("the graph is not valid")

// validateJSON checks a configuration file (see check) and writes what it
// found to out as one JSON document: whether the graph is valid, its
// description when it is, and the diagnostics, each with its severity, the
// node it is about, where in the graph it is, and the message.
func validateJSON(path string, params map[string]string, out io.Writer) error {
	result := check(path, params)
	if err := writeJSON(out, result); err != nil {
		return err
	}
	if !result.Valid {
		return errInvalid
	}
	return nil
}

// writeJSON writes a value as an indented JSON document, for a reader: the
// characters < > & stay as they are (an expression or its error has them).
func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

// dryRunOptions are the options of a dry run.
type dryRunOptions struct {
	dryrun.Options
	// json: the report is written as one JSON document.
	json bool
}

// set sets the option a flag with a value stands for.
func (o *dryRunOptions) set(flag, value string) error {
	// pair reads <name>=<value> into a map.
	pair := func(into *map[string]string, what string) error {
		name, content, ok := strings.Cut(value, "=")
		if !ok || name == "" {
			return fmt.Errorf("%s %q must be written <%s>=<value>", flag, value, what)
		}
		if *into == nil {
			*into = map[string]string{}
		}
		if _, twice := (*into)[name]; twice {
			return fmt.Errorf("%s is given twice for %q", flag, name)
		}
		(*into)[name] = content
		return nil
	}
	switch flag {
	case inputFlag:
		if o.Input.File != "" {
			return fmt.Errorf("a dry run has one input: %s is given twice", flag)
		}
		o.Input.File = value
	case answerFlag:
		return pair(&o.Answers, "node")
	case expectFlag:
		if o.Expect != "" {
			return fmt.Errorf("a dry run has one expectation: %s is given twice", flag)
		}
		o.Expect = value
	case framesFlag:
		if o.Input.Frames != 0 {
			return fmt.Errorf("%s is given twice", flag)
		}
		frames, err := strconv.Atoi(value)
		if err != nil || frames < 1 {
			return fmt.Errorf("%s %q must be a number of frames, 1 or more", flag, value)
		}
		o.Input.Frames = frames
	case contentTypeFlag:
		if o.Input.ContentType != "" {
			return fmt.Errorf("the input has one content type: %s is given twice", flag)
		}
		o.Input.ContentType = value
	case headerFlag:
		return pair(&o.Input.Headers, "name")
	case fieldFlag:
		return pair(&o.Input.Fields, "name")
	}
	return nil
}

// errDryRunFailed is what a dry run ends with when the graph failed on the
// input, or its result is not the one expected: the report says where and
// why.
var errDryRunFailed = errors.New("the dry run did not pass")

// dryRun runs one input through a graph, and writes what happened.
//
// The graph is validated first, as --validate does, with the parameter
// overrides applied: a graph that is not valid is reported with every error,
// and with --json as the document of --validate --json (the error is then
// errInvalid, and the document is the only thing written). A valid graph is
// described with its warnings, as --validate does. Then the input is
// delivered as the source of the graph would deliver it, and goes through
// the nodes. No source and no sink is started, and no service is called:
// every node that calls one is pointed at a stand-in on a loopback port,
// which answers with the file named for the node (see package dryrun). The report is the trace of the input through
// the nodes, with what every stand-in received, and the result.
//
// An error says that the graph is invalid, that the run could not be made,
// or that it did not pass.
func dryRun(graphPath string, params map[string]string, options dryRunOptions, out io.Writer) error {
	// With --json the document is the only thing on the output.
	text := out
	if options.json {
		text = io.Discard
	}
	result := check(graphPath, params)
	if !result.Valid {
		if options.json {
			if err := writeJSON(out, result); err != nil {
				return err
			}
			return errInvalid
		}
		return fmt.Errorf("%s: invalid: %w", graphPath, invalid(result))
	}
	writeValid(text, result)
	// Validating changes the graph it is given (labels, settings applied to
	// the process): the graph is read again for the run.
	graph, err := loadGraph(graphPath, params)
	if err != nil {
		return fmt.Errorf("%s: invalid: %w", graphPath, err)
	}
	calls, err := dryrun.Calls(graph, options.Answers)
	if err != nil {
		return fmt.Errorf("%s: %w", graphPath, err)
	}
	for _, call := range calls {
		answer := "no answer named (needed only if the input reaches it: " + answerFlag + " " + call.Node + "=<file>)"
		if call.Answer != "" {
			answer = "answered with " + call.Answer
		}
		fmt.Fprintf(text, "  node %q calls %s (%s): %s\n", call.Node, call.Address, call.Kind, answer)
	}

	report, err := dryrun.Run(context.Background(), graph, options.Options)
	if err != nil {
		return err
	}
	if options.json {
		if err := writeJSON(out, struct {
			Graph string        `json:"graph"`
			Calls []dryrun.Call `json:"calls"`
			*dryrun.Report
		}{graphPath, calls, report}); err != nil {
			return err
		}
	} else {
		dryrun.WriteReport(text, report)
	}
	if !report.Passed {
		return errDryRunFailed
	}
	return nil
}

// describeSource says what feeds the graph and where its results go.
func describeSource(graph *model.Graph) string {
	var outputs []string
	if graph.Output != nil {
		outputs = append(outputs, graph.Output.Kind)
	}
	for _, entry := range graph.Outputs {
		if entry.Enabled {
			outputs = append(outputs, entry.Kind)
		}
	}
	if len(outputs) == 0 {
		return graph.Input.Kind + ", replies to its caller"
	}
	return graph.Input.Kind + ", results to " + strings.Join(outputs, ", ")
}

// describeFlow lists the nodes of the flow: service nodes by kind, composite
// nodes by type with their children in parentheses.
func describeFlow(node *model.Node) string {
	if node.Type == model.Service {
		return node.Config.Kind
	}
	children := make([]string, len(node.Nodes))
	for i := range node.Nodes {
		children[i] = describeFlow(&node.Nodes[i])
	}
	return string(node.Type) + "(" + strings.Join(children, ", ") + ")"
}

// parseParams converts a slice of "key=value" strings into a map.
// The key must be a non-empty dot-separated path; values are passed as-is and
// interpreted during YAML parameter application.
func parseParams(args []string) (map[string]string, error) {
	params := make(map[string]string, len(args))
	for _, arg := range args {
		idx := strings.IndexByte(arg, '=')
		if idx < 1 {
			return nil, fmt.Errorf("parameter %q must use key=value format", arg)
		}
		params[arg[:idx]] = arg[idx+1:]
	}
	return params, nil
}

// healthCheck probes the app's health endpoint and exits non-zero on failure.
// Used by the Docker HEALTHCHECK instruction:
//
//	docker HEALTHCHECK CMD ["/app/servicegraph", "--healthcheck"]
func healthCheck() {
	port := os.Getenv("HEALTH_PORT")
	if port == "" {
		port = "8090"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://localhost:" + port + "/health")
	if err != nil {
		fmt.Fprintf(os.Stderr, "health check failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "health check returned status %d\n", resp.StatusCode)
		os.Exit(1)
	}
}

// initLogger configures the default slog logger based on the LOG_LEVEL
// environment variable. Supported values (case-insensitive): debug, info,
// warn, error. Defaults to info.
func initLogger() {
	var level slog.Level
	switch strings.ToLower(os.Getenv("LOG_LEVEL")) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	h := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})
	slog.SetDefault(slog.New(h))
}

func simpleYaml(path string, params map[string]string) {
	// What this binary was built with: the media variant (build tags
	// openh264 and libjpegturbo) differs from the default one in these two.
	slog.Info("Service Graph starting",
		slog.String("version", version),
		slog.String("jpeg_codec", payload.JPEGCodec),
		slog.Bool("h264", h264.Available))

	graph, err := loadGraph(path, params)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
	a, err := app.NewApp(*graph)
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to build app: %v\n", err)
		os.Exit(1)
	}
	// Tie the App's lifetime to OS signals (SIGINT/SIGTERM) so that the
	// configured source can shut down gracefully (see sources.Stoppable).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// The first signal starts a graceful stop (in-flight events are drained,
	// see SHUTDOWN_TIMEOUT). Signal handling is then restored to the default,
	// so a second signal terminates the process at once.
	go func() {
		<-ctx.Done()
		stop()
	}()
	if err := a.RunWithContext(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "app exited with error: %v\n", err)
		os.Exit(1)
	}
}
