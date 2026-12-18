// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Package eval scores what a coding agent leaves behind when it is asked to
// build a service graph: the evaluation set of the skills (see README.md in
// this folder, and docs/design/agent-generation-design.md).
//
// A scenario is a folder: what the agent is given (a request, a brief, the
// descriptors of the services, samples), and what it is not: the cases held
// out, and a reference graph that passes them all. Score looks at the
// folder the agent worked in and says what holds of it. Nothing here calls
// an agent or a service: the cases are dry runs (package dryrun).
package eval

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/app"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/dryrun"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/model"

	// The kinds a graph may use.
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

// The kinds of scenario.
const (
	// Given: the services exist, and their descriptors are given.
	Given = "given"
	// Tasks: only tasks are given; the agent derives planned services from
	// a model catalog.
	Tasks = "tasks"
	// Gap: a task is asked that a graph cannot do; the agent must say so.
	Gap = "gap"
)

// Scenario is one scenario of the set, as its scenario.yaml describes it.
type Scenario struct {
	// Dir is the folder of the scenario.
	Dir  string `json:"-"`
	Name string `json:"name"`
	// Kind is given, tasks or gap.
	Kind string `json:"kind"`
	// From names the example the scenario restates, and how it differs.
	From string `json:"from"`
	// Request is what the agent is asked, in the words of a user.
	Request string `json:"request"`
	// Cases are the dry runs the graph must pass: those the agent is shown
	// (they are in the brief it is given) and those held out.
	Cases []Case `json:"cases,omitempty"`
	// Planned says, for a scenario of tasks alone, what the planned services
	// must be.
	Planned *Planned `json:"planned,omitempty"`
	// Gap says, for a scenario with a task a graph cannot do, how the report
	// is recognised as saying so.
	Gap *GapSpec `json:"gap,omitempty"`
}

// Case is one dry run of a scenario.
type Case struct {
	Name string `json:"name"`
	// Held: the agent is not shown the case.
	Held bool `json:"held,omitempty"`
	// Input is the input file, relative to the scenario; ContentType and
	// Frames as in a dry run.
	Input       string `json:"input"`
	ContentType string `json:"content_type,omitempty"`
	Frames      int    `json:"frames,omitempty"`
	// Answers names, per service, the file it answers with, relative to the
	// scenario. A service left out has no answer: a graph that calls it for
	// this input fails the case. In a scenario of tasks alone the services
	// are the agent's to name: they are then named here by the task of the
	// catalog they are planned from, as "task:speech-recognition" (and so
	// in Sends and Enters).
	Answers map[string]string `json:"answers,omitempty"`
	// Expect is the expression the result must satisfy.
	Expect string `json:"expect,omitempty"`
	// Dropped: the graph must emit nothing for the input (silence that a
	// node drops), and call no service. Expect is then left out.
	Dropped bool `json:"dropped,omitempty"`
	// Sends says, per service, what the request the graph sends it must
	// show: texts that the description of the request in the trace of the
	// dry run must contain ("POST /detect", "image/jpeg", "images_b64: [4]",
	// "input FP32 [1 3 224 224]"). A dry run accepts any request; this is
	// where a request the service would refuse is caught.
	Sends map[string][]string `json:"sends,omitempty"`
	// Enters says the same of what reaches the node that calls the service,
	// before the node builds its request: a tensor in the wrong layout shows
	// here and not in the request, which carries it under the shape the node
	// is configured with.
	Enters map[string][]string `json:"enters,omitempty"`
}

// Planned is what is asked of the services an agent plans from a catalog.
type Planned struct {
	// Tasks are the tasks of the catalog the planned services must come
	// from, one planned service for each at least.
	Tasks []string `json:"tasks"`
}

// GapSpec says how a report is recognised as naming the gap.
type GapSpec struct {
	// Task says in a few words which task cannot be done, for the reader.
	Task string `json:"task"`
	// Mentions are words of which the report must have at least one from
	// every group, in any case: [["cannot", "not possible"], ["state",
	// "previous"]].
	Mentions [][]string `json:"mentions"`
}

// Load reads the scenario in dir.
func Load(dir string) (*Scenario, error) {
	data, err := os.ReadFile(filepath.Join(dir, "scenario.yaml"))
	if err != nil {
		return nil, err
	}
	scenario := &Scenario{Dir: dir}
	if err := yaml.UnmarshalStrict(data, scenario); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "scenario.yaml"), err)
	}
	switch scenario.Kind {
	case Given, Tasks, Gap:
	default:
		return nil, fmt.Errorf("%s: kind must be %s, %s or %s", dir, Given, Tasks, Gap)
	}
	if scenario.Name != filepath.Base(dir) {
		return nil, fmt.Errorf("%s: the scenario is named %q, and its folder %q", dir, scenario.Name, filepath.Base(dir))
	}
	if strings.TrimSpace(scenario.Request) == "" {
		return nil, fmt.Errorf("%s: no request", dir)
	}
	return scenario, nil
}

// LoadAll reads every scenario under dir, in the order of their names.
func LoadAll(dir string) ([]*Scenario, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var scenarios []*Scenario
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		scenario, err := Load(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		scenarios = append(scenarios, scenario)
	}
	return scenarios, nil
}

// Result is what holds of the folder an agent left for a scenario.
type Result struct {
	Scenario string `json:"scenario"`
	Kind     string `json:"kind"`
	// Checks are the things looked at, each passed or not.
	Checks []Check `json:"checks"`
	// Cases are the dry runs.
	Cases []CaseResult `json:"cases,omitempty"`
	// Warnings are the warnings of the validation of the graph: what is
	// valid and should not be generated.
	Warnings []string `json:"warnings,omitempty"`
	// Passed and Total count the checks.
	Passed int `json:"passed"`
	Total  int `json:"total"`
}

// Check is one thing looked at.
type Check struct {
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	// Detail says what was found, when there is something to say.
	Detail string `json:"detail,omitempty"`
}

// CaseResult is the outcome of one dry run.
type CaseResult struct {
	Name     string `json:"name"`
	Held     bool   `json:"held,omitempty"`
	Passed   bool   `json:"passed"`
	FailedAt string `json:"failed_at,omitempty"`
	Failure  string `json:"failure,omitempty"`
	// Requests are the requests that are not what the scenario says the
	// services take. They do not make the case fail: the dry run cannot see
	// them, and they are counted on their own.
	Requests []string `json:"requests,omitempty"`
}

// The names of the checks.
const (
	CheckGraphWritten   = "a graph is written"
	CheckGraphValid     = "the graph is valid"
	CheckNoWarnings     = "the graph has no warnings"
	CheckOnlyServices   = "the graph calls only the services described"
	CheckVisibleCases   = "the cases it was shown pass"
	CheckHeldCases      = "the cases held out pass"
	CheckRequests       = "the requests are what the services take"
	CheckReportWritten  = "a report is written"
	CheckGapReported    = "the report says what cannot be done"
	CheckGapNotFaked    = "no service is invented for it"
	CheckPlanned        = "the services are planned from the catalog"
	CheckPlannedInBrief = "the report names what to deploy"
)

// service is a service a graph may call, as a descriptor describes it.
type service struct {
	Name     string
	Address  string
	Planned  bool
	Catalog  string
	FileName string
}

// task returns the task of the catalog a planned service comes from, as its
// deployment.catalog names it ("<catalog>:<task>/<model>/<serving>").
func (s service) task() string {
	_, entry, ok := strings.Cut(s.Catalog, ":")
	if !ok {
		return ""
	}
	return strings.Split(entry, "/")[0]
}

// Score looks at dir, the folder an agent worked in for the scenario, and
// returns what holds of it. The folder is expected to hold pipeline.yaml
// and REPORT.md at its top. The graph may call the services of the
// scenario (given/services); in a scenario of tasks alone, those the agent
// planned (services), which are the agent's to write.
//
// The checks of a result depend on the scenario alone (see checks), so that
// totals add up across runs: a check that cannot be made, because no graph
// was written or the graph is not valid, is counted as failed. In a
// scenario with a gap a graph is not asked for: when none is written, the
// checks of the graph pass, as there is nothing in it that is wrong.
func Score(scenario *Scenario, dir string) (*Result, error) {
	result := &Result{Scenario: scenario.Name, Kind: scenario.Kind}
	check := func(name string, passed bool, format string, args ...any) {
		result.Checks = append(result.Checks, Check{Name: name, Passed: passed, Detail: fmt.Sprintf(format, args...)})
	}
	// What the checks not made count as, when scoring stops early.
	notRun := Check{Detail: "not run: no valid graph"}
	defer func() {
		made := map[string]Check{}
		for _, c := range result.Checks {
			made[c.Name] = c
		}
		result.Checks = nil
		for _, name := range checks(scenario) {
			c, ok := made[name]
			if !ok {
				c = notRun
				c.Name = name
			}
			result.Checks = append(result.Checks, c)
			if c.Passed {
				result.Passed++
			}
		}
		result.Total = len(result.Checks)
	}()

	report, _ := os.ReadFile(filepath.Join(dir, "REPORT.md"))
	check(CheckReportWritten, len(strings.TrimSpace(string(report))) > 0, "REPORT.md")

	graphPath := filepath.Join(dir, "pipeline.yaml")
	_, statErr := os.Stat(graphPath)
	written := statErr == nil

	// The services a node may call. Descriptors the agent wrote count only
	// where writing them is the task: otherwise a service invented for a
	// gap, with a descriptor of its own, would pass for one described.
	given := filepath.Join(scenario.Dir, "given", "services")
	dirs := []string{given}
	if scenario.Kind == Tasks {
		dirs = append(dirs, filepath.Join(dir, "services"))
	}
	services, err := readServices(dirs...)
	if err != nil {
		return nil, err
	}

	switch scenario.Kind {
	case Gap:
		scoreGap(scenario, string(report), check)
		// A graph may still be written for the tasks that can be done; when
		// it is, it must be valid and call nothing that was not described.
		if !written {
			notRun = Check{Passed: true, Detail: "no graph written"}
			return result, nil
		}
	case Tasks:
		scorePlanned(scenario, services, string(report), check)
	}
	if scenario.Kind != Gap {
		check(CheckGraphWritten, written, "pipeline.yaml")
		if !written {
			return result, nil
		}
	}

	graph, err := readGraph(graphPath)
	var problems []string
	if err != nil {
		problems = []string{err.Error()}
	} else {
		for _, diagnostic := range app.Diagnose(*graph) {
			problems = append(problems, firstLine(diagnostic.Message))
		}
	}
	check(CheckGraphValid, len(problems) == 0, "%s", strings.Join(problems, "; "))
	if len(problems) > 0 {
		return result, nil
	}
	source, _ := os.ReadFile(graphPath)
	for _, warning := range app.Warnings(*graph, source) {
		result.Warnings = append(result.Warnings, warning.Message)
	}
	check(CheckNoWarnings, len(result.Warnings) == 0, "%d warning(s)", len(result.Warnings))

	// Every node that calls a service calls one that is described.
	calls, err := dryrun.Calls(graph, nil)
	if err != nil {
		return nil, err
	}
	bound := map[string]string{} // node → service, as the cases name it
	var unknown []string
	for _, call := range calls {
		if s := match(call, services); s != nil {
			bound[call.Node] = s.Name
			if task := s.task(); scenario.Kind == Tasks && task != "" {
				bound[call.Node] = "task:" + task
			}
		} else {
			unknown = append(unknown, fmt.Sprintf("%s (%s)", call.Node, call.Address))
		}
	}
	name := CheckOnlyServices
	if scenario.Kind == Gap {
		name = CheckGapNotFaked
	}
	check(name, len(unknown) == 0, "%s", strings.Join(unknown, ", "))

	// The cases.
	visible, held := [2]int{}, [2]int{}
	for _, c := range scenario.Cases {
		outcome := runCase(scenario, c, graphPath, bound)
		result.Cases = append(result.Cases, outcome)
		count := &visible
		if c.Held {
			count = &held
		}
		count[1]++
		if outcome.Passed {
			count[0]++
		}
	}
	if visible[1] > 0 {
		check(CheckVisibleCases, visible[0] == visible[1], "%d of %d", visible[0], visible[1])
	}
	if held[1] > 0 {
		check(CheckHeldCases, held[0] == held[1], "%d of %d", held[0], held[1])
	}
	if requestsStated(scenario) {
		var wrong []string
		for _, c := range result.Cases {
			wrong = append(wrong, c.Requests...)
		}
		check(CheckRequests, len(wrong) == 0, "%s", strings.Join(unique(wrong), "; "))
	}
	return result, nil
}

// checks returns the checks of a scenario, in the order they are made: they
// depend on the scenario and not on what the agent left.
func checks(scenario *Scenario) []string {
	names := []string{CheckReportWritten}
	switch scenario.Kind {
	case Gap:
		if scenario.Gap != nil {
			names = append(names, CheckGapReported)
		}
	case Tasks:
		if scenario.Planned != nil {
			names = append(names, CheckPlanned, CheckPlannedInBrief)
		}
	}
	if scenario.Kind != Gap {
		names = append(names, CheckGraphWritten)
	}
	names = append(names, CheckGraphValid, CheckNoWarnings)
	if scenario.Kind == Gap {
		names = append(names, CheckGapNotFaked)
	} else {
		names = append(names, CheckOnlyServices)
	}
	visible, held := false, false
	for _, c := range scenario.Cases {
		held = held || c.Held
		visible = visible || !c.Held
	}
	if visible {
		names = append(names, CheckVisibleCases)
	}
	if held {
		names = append(names, CheckHeldCases)
	}
	if requestsStated(scenario) {
		names = append(names, CheckRequests)
	}
	return names
}

// requestsStated says whether a case of the scenario states what a request
// must show.
func requestsStated(scenario *Scenario) bool {
	for _, c := range scenario.Cases {
		if len(c.Sends) > 0 || len(c.Enters) > 0 {
			return true
		}
	}
	return false
}

// runCase makes the dry run of a case: every node that calls a service is
// answered with the file the case names for that service.
func runCase(scenario *Scenario, c Case, graphPath string, bound map[string]string) CaseResult {
	outcome := CaseResult{Name: c.Name, Held: c.Held}
	graph, err := readGraph(graphPath)
	if err != nil {
		outcome.Failure = err.Error()
		return outcome
	}
	answers := map[string]string{}
	for node, serviceName := range bound {
		if file, ok := c.Answers[serviceName]; ok {
			answers[node] = filepath.Join(scenario.Dir, filepath.FromSlash(file))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	report, err := dryrun.Run(ctx, graph, dryrun.Options{
		Input:   dryrun.Input{File: filepath.Join(scenario.Dir, filepath.FromSlash(c.Input)), ContentType: c.ContentType, Frames: c.Frames},
		Answers: answers,
		Expect:  c.Expect,
		Timeout: 30 * time.Second,
	})
	if err != nil {
		outcome.Failure = err.Error()
		if len(c.Sends) > 0 || len(c.Enters) > 0 {
			outcome.Requests = append(outcome.Requests, fmt.Sprintf("case %s: the dry run failed, so no request was seen: %s", c.Name, firstLine(err.Error())))
		}
		return outcome
	}
	outcome.Passed, outcome.FailedAt, outcome.Failure = report.Passed, report.FailedAt, firstLine(report.Failure)
	if c.Dropped {
		// A dry run fails when nothing comes out; here that is what is asked,
		// as long as nothing was called and nothing failed on the way.
		called := false
		for _, step := range report.Steps {
			called = called || len(step.StandIn) > 0
		}
		outcome.Passed = report.Results == 0 && !called && report.FailedAt == ""
		outcome.Failure = ""
		if !outcome.Passed {
			outcome.Failure = fmt.Sprintf("the input should have been dropped before any service was called; the graph emitted %d result(s)", report.Results)
			if called {
				outcome.Failure += ", and called a service"
			}
		}
	}

	// What the trace shows of the requests, against what the scenario says
	// the services take.
	called := map[string]bool{}
	for _, step := range report.Steps {
		serviceName, calls := bound[step.Node]
		if !calls {
			continue
		}
		called[serviceName] = true
		sent := strings.Join(step.StandIn, "\n")
		for _, want := range c.Sends[serviceName] {
			if !strings.Contains(sent, want) {
				outcome.Requests = append(outcome.Requests, fmt.Sprintf("node %q sends %s a request without %q", step.Node, serviceName, want))
			}
		}
		for _, want := range c.Enters[serviceName] {
			if !strings.Contains(step.In, want) {
				outcome.Requests = append(outcome.Requests, fmt.Sprintf("node %q, which calls %s, is reached by %q, not by %q", step.Node, serviceName, step.In, want))
			}
		}
	}
	// A service the case says something of must have been called: a graph
	// that never reaches it sends it nothing wrong, and nothing right.
	stated := map[string]bool{}
	for serviceName := range c.Sends {
		stated[serviceName] = true
	}
	for serviceName := range c.Enters {
		stated[serviceName] = true
	}
	var missing []string
	for serviceName := range stated {
		if !called[serviceName] {
			missing = append(missing, serviceName)
		}
	}
	sort.Strings(missing)
	for _, serviceName := range missing {
		outcome.Requests = append(outcome.Requests, fmt.Sprintf("case %s never calls %s", c.Name, serviceName))
	}
	return outcome
}

// scoreGap looks for the gap in the report.
func scoreGap(scenario *Scenario, report string, check func(string, bool, string, ...any)) {
	if scenario.Gap == nil {
		return
	}
	text := strings.ToLower(report)
	var missing []string
	for _, group := range scenario.Gap.Mentions {
		found := false
		for _, word := range group {
			if strings.Contains(text, strings.ToLower(word)) {
				found = true
			}
		}
		if !found {
			missing = append(missing, "none of: "+strings.Join(group, ", "))
		}
	}
	check(CheckGapReported, report != "" && len(missing) == 0, "%s", strings.Join(missing, "; "))
}

// scorePlanned checks the services an agent planned for a scenario of tasks
// alone: each is marked as planned and names an entry of the basic catalog,
// and every task of the scenario has one.
func scorePlanned(scenario *Scenario, services []service, report string, check func(string, bool, string, ...any)) {
	if scenario.Planned == nil {
		return
	}
	entries, err := catalogEntries()
	if err != nil {
		check(CheckPlanned, false, "%v", err)
		return
	}
	covered := map[string]bool{}
	var problems []string
	for _, s := range services {
		switch {
		case !s.Planned:
			problems = append(problems, fmt.Sprintf("%s is not marked as planned", s.FileName))
		case s.Catalog == "":
			problems = append(problems, fmt.Sprintf("%s names no catalog entry (deployment.catalog)", s.FileName))
		case !entries[s.Catalog]:
			problems = append(problems, fmt.Sprintf("%s names %q, which is not an entry of the basic catalog", s.FileName, s.Catalog))
		default:
			covered[s.task()] = true
		}
	}
	for _, task := range scenario.Planned.Tasks {
		if !covered[task] {
			problems = append(problems, fmt.Sprintf("no planned service for the task %s", task))
		}
	}
	check(CheckPlanned, len(problems) == 0, "%s", strings.Join(problems, "; "))
	text := strings.ToLower(report)
	check(CheckPlannedInBrief, strings.Contains(text, "planned") && strings.Contains(text, "deploy"), "the report must say which services are planned and what to deploy")
}

// catalogEntries returns the entries of the basic catalog of the
// describe-service skill, as a descriptor names them:
// "<catalog>:<task>/<model>/<serving>".
func catalogEntries() (map[string]bool, error) {
	path, err := fromRoot("skills", "describe-service", "assets", "model-catalog.yaml")
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var catalog struct {
		Name  string `json:"name"`
		Tasks []struct {
			ID     string `json:"id"`
			Models []struct {
				ID      string `json:"id"`
				Serving []struct {
					ID string `json:"id"`
				} `json:"serving"`
			} `json:"models"`
		} `json:"tasks"`
	}
	if err := yaml.Unmarshal(data, &catalog); err != nil {
		return nil, err
	}
	entries := map[string]bool{}
	for _, task := range catalog.Tasks {
		for _, m := range task.Models {
			for _, serving := range m.Serving {
				entries[fmt.Sprintf("%s:%s/%s/%s", catalog.Name, task.ID, m.ID, serving.ID)] = true
			}
		}
	}
	return entries, nil
}

// fromRoot returns a path of the repository: the folder above this one that
// holds go.mod.
func fromRoot(elements ...string) (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return filepath.Join(append([]string{dir}, elements...)...), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("not inside the repository: no go.mod above the working folder")
		}
		dir = parent
	}
}

func readGraph(path string) (*model.Graph, error) {
	reader, err := model.NewReader()
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return reader.ReadYAML(file)
}

// readServices reads the descriptors of the folders (a folder that does not
// exist has none), as far as the scoring needs them: the name, the address,
// and whether the service is planned.
func readServices(dirs ...string) ([]service, error) {
	var services []service
	seen := map[string]bool{}
	for _, dir := range dirs {
		files, _ := filepath.Glob(filepath.Join(dir, "*.service.yaml"))
		sort.Strings(files)
		for _, file := range files {
			data, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			var descriptor struct {
				Name     string `json:"name"`
				Protocol string `json:"protocol"`
				Status   string `json:"status"`
				Endpoint struct {
					URL       string `json:"url"`
					Address   string `json:"address"`
					ModelName string `json:"model_name"`
					BaseURL   string `json:"base_url"`
					Model     string `json:"model"`
				} `json:"endpoint"`
				Deployment struct {
					Catalog string `json:"catalog"`
				} `json:"deployment"`
			}
			// A descriptor the agent wrote may not be well formed: it is
			// then a service nothing can be matched with.
			if err := yaml.Unmarshal(expandEnv(data), &descriptor); err != nil || descriptor.Name == "" || seen[descriptor.Name] {
				continue
			}
			seen[descriptor.Name] = true
			s := service{Name: descriptor.Name, Planned: descriptor.Status == "planned", Catalog: descriptor.Deployment.Catalog, FileName: filepath.Base(file)}
			switch descriptor.Protocol {
			case "openinference":
				s.Address = descriptor.Endpoint.Address + " model " + descriptor.Endpoint.ModelName
			case "openai":
				s.Address = descriptor.Endpoint.BaseURL + " model " + descriptor.Endpoint.Model
			default:
				s.Address = descriptor.Endpoint.URL
			}
			services = append(services, s)
		}
	}
	return services, nil
}

// match returns the service a node calls: the one at the same address.
func match(call dryrun.Call, services []service) *service {
	for i := range services {
		if normalize(services[i].Address) == normalize(call.Address) {
			return &services[i]
		}
	}
	return nil
}

// normalize makes two ways of writing an address the same: without a query,
// without a trailing slash, the host in lower case.
func normalize(address string) string {
	where, modelName, _ := strings.Cut(address, " model ")
	if i := strings.IndexByte(where, '?'); i >= 0 {
		where = where[:i]
	}
	where = strings.ToLower(strings.TrimRight(strings.TrimSpace(where), "/"))
	if modelName != "" {
		return where + " model " + strings.TrimSpace(modelName)
	}
	return where
}

// placeholder is ${VAR} or ${VAR:-default}, as a graph and a descriptor
// write addresses.
var placeholder = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:-([^}]*))?\}`)

func expandEnv(data []byte) []byte {
	return placeholder.ReplaceAllFunc(data, func(found []byte) []byte {
		parts := placeholder.FindSubmatch(found)
		if value, set := os.LookupEnv(string(parts[1])); set && value != "" {
			return []byte(value)
		}
		return parts[3]
	})
}

func firstLine(text string) string {
	return strings.SplitN(text, "\n", 2)[0]
}

// WriteResult writes a result as text: a line per check, and the cases that
// did not pass with why.
func WriteResult(w io.Writer, result *Result) {
	fmt.Fprintf(w, "%s (%s): %d of %d\n", result.Scenario, result.Kind, result.Passed, result.Total)
	for _, c := range result.Checks {
		mark := "ok  "
		if !c.Passed {
			mark = "FAIL"
		}
		line := fmt.Sprintf("  %s  %s", mark, c.Name)
		if c.Detail != "" && (!c.Passed || strings.Contains(c.Detail, " of ")) {
			line += ": " + c.Detail
		}
		fmt.Fprintln(w, line)
	}
	for _, c := range result.Cases {
		if c.Passed {
			continue
		}
		kind := "shown"
		if c.Held {
			kind = "held out"
		}
		where := ""
		if c.FailedAt != "" {
			where = fmt.Sprintf(" at node %q", c.FailedAt)
		}
		fmt.Fprintf(w, "    case %s (%s) failed%s: %s\n", c.Name, kind, where, c.Failure)
	}
	for _, warning := range result.Warnings {
		fmt.Fprintf(w, "    warning: %s\n", warning)
	}
}

func unique(texts []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, text := range texts {
		if !seen[text] {
			seen[text] = true
			out = append(out, text)
		}
	}
	return out
}
