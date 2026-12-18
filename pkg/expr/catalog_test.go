// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package expr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The catalog of the build-service-graph skill describes the variables of
// an expression and the functions this package adds to the language (see
// AGENTS.md at the root of the repository): every cel.Function of the
// sources of this package, and no other. A function added or removed here
// without updating the catalog fails this test.
func TestSkillCatalogDescribesTheExpressions(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "skills", "build-service-graph", "assets", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Expressions struct {
			Variables []struct {
				Name string `json:"name"`
				Doc  string `json:"doc"`
			} `json:"variables"`
			Functions []struct {
				Name      string `json:"name"`
				Signature string `json:"signature"`
				Doc       string `json:"doc"`
			} `json:"functions"`
		} `json:"expressions"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}

	// The variables are those the environments of the package declare: an
	// expression over an event, and one that merges the results of the
	// branches of an ensemble.
	declaredSet := map[string]bool{}
	for _, s := range []scope{eventScope, mergeScope} {
		env, err := environment(s)
		if err != nil {
			t.Fatal(err)
		}
		for _, variable := range env.Variables() {
			declaredSet[variable.Name()] = true
		}
	}
	var declaredVariables []string
	for name := range declaredSet {
		declaredVariables = append(declaredVariables, name)
	}
	var variables []string
	for _, variable := range document.Expressions.Variables {
		variables = append(variables, variable.Name)
		if variable.Doc == "" {
			t.Errorf("variable %s has no description", variable.Name)
		}
	}
	sort.Strings(declaredVariables)
	sort.Strings(variables)
	if strings.Join(declaredVariables, " ") != strings.Join(variables, " ") {
		t.Errorf("the skill catalog describes the variables %v, the package declares %v", variables, declaredVariables)
	}

	declaration := regexp.MustCompile(`cel\.Function\("([a-z_]+)"`)
	declared := map[string]bool{}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		if strings.HasSuffix(source, "_test.go") {
			continue
		}
		text, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range declaration.FindAllStringSubmatch(string(text), -1) {
			declared[match[1]] = true
		}
	}
	if len(declared) < 10 {
		t.Fatalf("found only %d function declarations in the sources: the test no longer reads them", len(declared))
	}
	seen := map[string]bool{}
	for _, function := range document.Expressions.Functions {
		seen[function.Name] = true
		if function.Doc == "" || !strings.HasPrefix(function.Signature, function.Name+"(") {
			t.Errorf("function %s has no description, or a signature that is not its own", function.Name)
		}
		if !declared[function.Name] {
			t.Errorf("the skill catalog describes function %s, which the package does not declare", function.Name)
		}
	}
	for name := range declared {
		if !seen[name] {
			t.Errorf("function %s is declared, and the skill catalog does not describe it", name)
		}
	}
}
