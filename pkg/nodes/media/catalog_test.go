// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The catalog of the build-service-graph skill describes the operations of
// this node (see AGENTS.md at the root of the repository): every operation
// registered, and no other; whether it may drop events; what it accepts;
// and parameters this node knows. An operation added, removed or changed
// here without updating the catalog fails this test.
func TestSkillCatalogDescribesTheOperations(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "skills", "build-service-graph", "assets", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Nodes map[string]struct {
			Operations []struct {
				Name    string   `json:"name"`
				Doc     string   `json:"doc"`
				Accepts []string `json:"accepts"`
				Drops   bool     `json:"drops"`
				Params  []struct {
					Name string `json:"name"`
					Doc  string `json:"doc"`
				} `json:"params"`
			} `json:"operations"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	described := document.Nodes[Kind].Operations
	var names []string
	for _, op := range described {
		names = append(names, op.Name)
		spec, ok := catalog[op.Name]
		if !ok {
			t.Errorf("the skill catalog describes operation %q, which is not registered", op.Name)
			continue
		}
		if op.Doc == "" {
			t.Errorf("operation %q has no description", op.Name)
		}
		if op.Drops != spec.drops {
			t.Errorf("operation %q: the skill catalog says drops=%t, the operation %t", op.Name, op.Drops, spec.drops)
		}
		accepted := map[string]bool{}
		for _, k := range spec.accepts {
			accepted[strings.TrimPrefix(strings.TrimPrefix(k.String(), "an "), "a ")] = true
		}
		for _, k := range op.Accepts {
			if !accepted[k] {
				t.Errorf("operation %q: the skill catalog says it accepts %q, which it does not", op.Name, k)
			}
		}
		// A parameter described is one the operation knows: building the
		// operation with it may fail on its value, never on its name.
		for _, param := range op.Params {
			if param.Doc == "" {
				t.Errorf("operation %q: parameter %q has no description", op.Name, param.Name)
			}
			if _, err := spec.build(map[string]any{param.Name: nil}); err != nil && strings.Contains(err.Error(), "unknown field") {
				t.Errorf("operation %q: the skill catalog describes parameter %q, which the operation does not know: %v", op.Name, param.Name, err)
			}
		}
	}
	sort.Strings(names)
	if strings.Join(names, " ") != strings.Join(operationNames(), " ") {
		t.Errorf("the skill catalog describes the operations %v, the node registers %v", names, operationNames())
	}
}
