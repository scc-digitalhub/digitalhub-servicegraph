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
// registered, and no other; whether it may drop events; what it accepts and
// what it produces, as the operation declares them; and parameters this node
// knows. An operation added, removed or changed here without updating the
// catalog fails this test.
func TestSkillCatalogDescribesTheOperations(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "skills", "build-service-graph", "assets", "catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Nodes map[string]struct {
			Operations []struct {
				Name     string   `json:"name"`
				Doc      string   `json:"doc"`
				Accepts  []string `json:"accepts"`
				Produces string   `json:"produces"`
				Drops    bool     `json:"drops"`
				Params   []struct {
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
		// What it accepts, in both directions. The content of the event,
		// whose kind is known only when it runs, is not a kind the catalog
		// names.
		accepted := map[string]bool{}
		for _, k := range spec.accepts {
			if k != unknownKind {
				accepted[kindName(k)] = true
			}
		}
		listed := map[string]bool{}
		for _, k := range op.Accepts {
			listed[k] = true
			if !accepted[k] {
				t.Errorf("operation %q: the skill catalog says it accepts %q, which it does not", op.Name, k)
			}
		}
		for k := range accepted {
			if !listed[k] {
				t.Errorf("operation %q accepts %s, and the skill catalog does not say so", op.Name, k)
			}
		}
		// What it produces: the catalog writes it as alternatives ("image,
		// or list of images when given one"), each starting with a kind the
		// operation can produce, and every kind it can produce has one.
		producible := map[string]bool{kindName(spec.produces): true}
		if spec.mapsLists {
			producible[kindName(imageListKind)] = true
		}
		if spec.producesFor != nil {
			delete(producible, kindName(spec.produces))
			producible[kindName(spec.producesFor(map[string]any{}))] = true
			for _, param := range op.Params {
				producible[kindName(spec.producesFor(map[string]any{param.Name: nil}))] = true
			}
		}
		stated := map[string]bool{}
		for _, alternative := range strings.Split(op.Produces, ", or ") {
			found := ""
			for k := range producible {
				if strings.HasPrefix(alternative, k) && len(k) > len(found) {
					found = k
				}
			}
			if found == "" {
				t.Errorf("operation %q: the skill catalog says it produces %q, which it does not (it produces %v)", op.Name, alternative, keys(producible))
			}
			stated[found] = true
		}
		for k := range producible {
			if !stated[k] {
				t.Errorf("operation %q produces %s, and the skill catalog does not say so (%q)", op.Name, k, op.Produces)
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

// kindName is the name of a kind as the catalog writes it: without the
// article.
func kindName(k kind) string {
	return strings.TrimPrefix(strings.TrimPrefix(k.String(), "an "), "a ")
}

func keys(set map[string]bool) []string {
	var out []string
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
