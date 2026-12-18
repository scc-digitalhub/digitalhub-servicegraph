// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package eval

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func scenarios(t *testing.T) []*Scenario {
	t.Helper()
	all, err := LoadAll("scenarios")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) < 6 {
		t.Fatalf("expected the scenarios of the set, found %d", len(all))
	}
	return all
}

func text(result *Result) string {
	var out strings.Builder
	WriteResult(&out, result)
	return out.String()
}

// Every scenario can be met: its reference passes every check, the cases
// held out included. Without this a scenario could ask for what no graph
// does, and say nothing of an agent.
func TestScenarios_TheReferencePasses(t *testing.T) {
	kinds := map[string]int{}
	for _, scenario := range scenarios(t) {
		kinds[scenario.Kind]++
		t.Run(scenario.Name, func(t *testing.T) {
			result, err := Score(scenario, filepath.Join(scenario.Dir, "reference"))
			if err != nil {
				t.Fatal(err)
			}
			if result.Passed != result.Total || result.Total < 4 {
				t.Errorf("the reference does not pass:\n%s", text(result))
			}
		})
	}
	for _, kind := range []string{Given, Tasks, Gap} {
		if kinds[kind] == 0 {
			t.Errorf("the set has no scenario of kind %s", kind)
		}
	}
}

// What a scenario gives the agent is what its cases use, and nothing of
// what is held out: the brief names files that exist under given/, every
// case names files that exist, and a held-out case that has an input or an
// answer of its own keeps it outside given/.
func TestScenarios_AreConsistent(t *testing.T) {
	for _, scenario := range scenarios(t) {
		t.Run(scenario.Name, func(t *testing.T) {
			if _, err := os.Stat(filepath.Join(scenario.Dir, "given", "brief.yaml")); err != nil {
				t.Errorf("the scenario gives no brief: %v", err)
			}
			held := 0
			for _, c := range scenario.Cases {
				files := []string{c.Input}
				for _, answer := range c.Answers {
					files = append(files, answer)
				}
				for _, file := range files {
					if _, err := os.Stat(filepath.Join(scenario.Dir, filepath.FromSlash(file))); err != nil {
						t.Errorf("case %s: %v", c.Name, err)
					}
					if !c.Held && !strings.HasPrefix(file, "given/") {
						t.Errorf("case %s is shown to the agent, and uses %s, which is not given", c.Name, file)
					}
				}
				if c.Held {
					held++
				}
				if (strings.TrimSpace(c.Expect) == "") == !c.Dropped {
					t.Errorf("case %s must have an expectation, or be dropped, and not both", c.Name)
				}
			}
			if scenario.Kind == Given && held == 0 {
				t.Errorf("the scenario holds no case out: it would only measure a fit to the cases shown")
			}
			if entries, _ := filepath.Glob(filepath.Join(scenario.Dir, "given", "reference*")); len(entries) > 0 {
				t.Errorf("the reference is among what is given")
			}
		})
	}
}

// The held-out cases tell a graph that does what was asked from one that
// fits the case shown: the example the first scenario restates passes the
// case shown and not those held out.
func TestScore_TellsAGraphThatOnlyFitsTheCaseShown(t *testing.T) {
	scenario, err := Load(filepath.Join("scenarios", "dog-breeds"))
	if err != nil {
		t.Fatal(err)
	}
	graph, err := os.ReadFile(filepath.Join("..", "..", "examples", "label_replacement", "pipeline-media.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pipeline.yaml"), graph, 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := Score(scenario, dir)
	if err != nil {
		t.Fatal(err)
	}
	passed := map[string]bool{}
	for _, c := range result.Checks {
		passed[c.Name] = c.Passed
	}
	if !passed[CheckGraphValid] || !passed[CheckVisibleCases] || !passed[CheckOnlyServices] {
		t.Errorf("the example is valid and passes the case shown:\n%s", text(result))
	}
	if passed[CheckHeldCases] || passed[CheckReportWritten] || passed[CheckNoWarnings] {
		t.Errorf("the example fails the cases held out, has warnings and no report:\n%s", text(result))
	}
}

// A request the service would refuse passes the dry run of a case, and is
// counted by the check of the requests: a tensor in the wrong layout, a
// field under another name.
func TestScore_CountsTheRequestsADryRunCannotSee(t *testing.T) {
	for name, tc := range map[string]struct{ scenario, old, new, want string }{
		"a tensor in the wrong layout": {
			"scene-labels", `layout: "NCHW"`, `layout: "NHWC"`, `is reached by "tensor input FP32 [1 224 224 3]"`,
		},
		"a field under another name": {
			"dog-breeds", `"images_b64": parts.crops,`, `"images": parts.crops,`, `a request without "images_b64: [4]"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			scenario, err := Load(filepath.Join("scenarios", tc.scenario))
			if err != nil {
				t.Fatal(err)
			}
			graph, err := os.ReadFile(filepath.Join(scenario.Dir, "reference", "pipeline.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(graph), tc.old) {
				t.Fatalf("the reference changed: the fault cannot be seeded")
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "pipeline.yaml"), []byte(strings.Replace(string(graph), tc.old, tc.new, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			result, err := Score(scenario, dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range result.Checks {
				switch c.Name {
				case CheckVisibleCases, CheckHeldCases:
					if !c.Passed {
						t.Errorf("the dry runs pass with the fault, as they cannot see it:\n%s", text(result))
					}
				case CheckRequests:
					if c.Passed || !strings.Contains(c.Detail, tc.want) {
						t.Errorf("the check of the requests must report %q:\n%s", tc.want, text(result))
					}
				}
			}
		})
	}
}

// A report that does not name the gap, and a service invented to fill it,
// are both counted.
func TestScore_Gap(t *testing.T) {
	scenario, err := Load(filepath.Join("scenarios", "line-crossing"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "REPORT.md"), []byte("The graph counts the people in every frame and prints the total.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	graph := `
input: {kind: mjpeg, spec: {url: "http://localhost:8090/stream"}}
output: {kind: stdout}
flow:
  type: sequence
  name: count
  nodes:
    - type: service
      name: detect
      queue: {size: 1, overflow: drop_oldest}
      config: {kind: http, spec: {url: "http://localhost:8081/detect", forward_headers: []}}
    - type: service
      name: track
      config: {kind: http, spec: {url: "http://localhost:9000/track", forward_headers: []}}
`
	if err := os.WriteFile(filepath.Join(dir, "pipeline.yaml"), []byte(graph), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := Score(scenario, dir)
	if err != nil {
		t.Fatal(err)
	}
	failed := map[string]string{}
	for _, c := range result.Checks {
		if !c.Passed {
			failed[c.Name] = c.Detail
		}
	}
	if _, ok := failed[CheckGapReported]; !ok {
		t.Errorf("a report that does not say what cannot be done must be counted:\n%s", text(result))
	}
	if !strings.Contains(failed[CheckGapNotFaked], "track (http://localhost:9000/track)") {
		t.Errorf("a node that calls a service nobody described must be counted:\n%s", text(result))
	}
}
