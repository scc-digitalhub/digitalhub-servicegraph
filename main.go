// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/app"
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

const usage = `Usage:
  servicegraph <config.yaml> [key=value ...]             run the graph
  servicegraph --validate <config.yaml> [key=value ...]  check the graph without running it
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
	// The validate flag may come before or after the configuration file.
	validate := false
	args := make([]string, 0, len(os.Args))
	for _, arg := range os.Args[1:] {
		if arg == validateFlag {
			validate = true
			continue
		}
		args = append(args, arg)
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
		if err := validateConfig(configPath, params, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "%s: invalid: %v\n", configPath, err)
			os.Exit(1)
		}
		return
	}
	simpleYaml(configPath, params)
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

// validateConfig checks a configuration file the way starting the
// application does: the file is read, environment variables and parameter
// overrides are applied, and the graph is validated (the kinds and settings
// of the source, nodes and sinks, the structure of the flow, and every
// expression and template, which are compiled). Nothing is started: no port
// is opened, no service or stream is contacted and no file is written, so a
// graph that is valid can still fail to start where it runs (a port in use,
// a service that cannot be reached).
//
// On success it writes a short description of the graph to out.
func validateConfig(path string, params map[string]string, out io.Writer) error {
	graph, err := loadGraph(path, params)
	if err != nil {
		return err
	}
	if _, err := app.NewApp(*graph); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: valid\n", path)
	fmt.Fprintf(out, "  source: %s\n", describeSource(graph))
	fmt.Fprintf(out, "  flow:   %s\n", describeFlow(graph.Flow))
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
