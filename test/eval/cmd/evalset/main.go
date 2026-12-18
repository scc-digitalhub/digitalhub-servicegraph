// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

// Command evalset prepares and scores a run of the evaluation set (see
// test/eval/README.md). Run it from the root of the repository:
//
//	go run ./test/eval/cmd/evalset prepare <folder>
//	go run ./test/eval/cmd/evalset score [--json] <folder> [scenario ...]
//
// prepare makes one working folder per scenario under <folder>, each with
// what the agent is given, the two skills, the servicegraph binary of this
// checkout and PROMPT.md, the request to give the agent. It starts no agent.
// score looks at what the agents left in those folders, prints what holds
// of each, and exits with status 1 when a check does not pass.
package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	eval "github.com/scc-digitalhub/digitalhub-servicegraph/test/eval"
)

const usage = `usage:
  evalset prepare <folder>                       a working folder per scenario, with PROMPT.md
  evalset score [--json] <folder> [scenario ...] score what the agents left there`

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "prepare":
		err = prepare(os.Args[2])
	case "score":
		err = score(os.Args[2:])
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// scenariosDir is where the scenarios are, from the root of the repository.
var scenariosDir = filepath.Join("test", "eval", "scenarios")

func prepare(out string) error {
	scenarios, err := eval.LoadAll(scenariosDir)
	if err != nil {
		return fmt.Errorf("%w (run this from the root of the repository)", err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	// One binary for all the folders: that of this checkout.
	binary, err := filepath.Abs(filepath.Join(out, ".servicegraph"))
	if err != nil {
		return err
	}
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("the binary cannot be built: %w", err)
	}
	defer os.Remove(binary)

	for _, scenario := range scenarios {
		dir := filepath.Join(out, scenario.Name)
		if entries, _ := os.ReadDir(dir); len(entries) > 0 {
			return fmt.Errorf("%s exists and is not empty: a run starts from clean folders", dir)
		}
		if err := copyTree(filepath.Join(scenario.Dir, "given"), dir); err != nil {
			return err
		}
		// The skills, where the agents look for them.
		for _, skills := range []string{filepath.Join(".claude", "skills"), filepath.Join(".agents", "skills")} {
			if err := copyTree("skills", filepath.Join(dir, skills)); err != nil {
				return err
			}
		}
		if err := copyFile(binary, filepath.Join(dir, "bin", "servicegraph"), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "PROMPT.md"), []byte(prompt(scenario)), 0o644); err != nil {
			return err
		}
		fmt.Printf("%s: %s\n", scenario.Name, dir)
	}
	fmt.Printf("\nGive each agent the PROMPT.md of its folder, with that folder as its working folder. Then:\n  go run ./test/eval/cmd/evalset score %s\n", out)
	return nil
}

// prompt is what the agent is asked: the request of the scenario, and how
// to work in a folder where nothing runs and nobody answers.
func prompt(scenario *eval.Scenario) string {
	return strings.TrimSpace(scenario.Request) + `

How to work here:

- Two skills are installed in this folder, under .claude/skills and .agents/skills: build-service-graph and describe-service. Follow build-service-graph.
- The servicegraph binary is bin/servicegraph: run it as ./bin/servicegraph.
- Work only in this folder: read nothing outside it, and do not use the network. The services do not run, and you cannot call them.
- Nobody can answer questions. Where you would ask, decide, and say in the report what you assumed.
- Leave the graph as pipeline.yaml at the top of this folder, the service descriptors you write (if any) under services/, and your hand-over report as REPORT.md.
`
}

func score(args []string) error {
	asJSON := false
	var rest []string
	for _, arg := range args {
		if arg == "--json" {
			asJSON = true
		} else {
			rest = append(rest, arg)
		}
	}
	if len(rest) == 0 {
		return fmt.Errorf("%s", usage)
	}
	out, wanted := rest[0], map[string]bool{}
	for _, name := range rest[1:] {
		wanted[name] = true
	}
	// The nodes log every failed event; here a failure is in the result.
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))

	scenarios, err := eval.LoadAll(scenariosDir)
	if err != nil {
		return fmt.Errorf("%w (run this from the root of the repository)", err)
	}
	var results []*eval.Result
	passed, total := 0, 0
	for _, scenario := range scenarios {
		if len(wanted) > 0 && !wanted[scenario.Name] {
			continue
		}
		dir := filepath.Join(out, scenario.Name)
		if _, err := os.Stat(dir); err != nil {
			return fmt.Errorf("%s: no folder for the scenario (was the run prepared?)", dir)
		}
		result, err := eval.Score(scenario, dir)
		if err != nil {
			return fmt.Errorf("%s: %w", scenario.Name, err)
		}
		results = append(results, result)
		passed += result.Passed
		total += result.Total
	}
	if asJSON {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(results); err != nil {
			return err
		}
	} else {
		for _, result := range results {
			eval.WriteResult(os.Stdout, result)
		}
		fmt.Printf("\n%d of %d checks pass, over %d scenario(s)\n", passed, total, len(results))
	}
	if passed != total {
		os.Exit(1)
	}
	return nil
}

// copyTree copies the files of a folder into another, which is created.
func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		target := filepath.Join(to, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return copyFile(path, target, 0o644)
	})
}

func copyFile(from, to string, mode os.FileMode) error {
	data, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	return os.WriteFile(to, data, mode)
}
