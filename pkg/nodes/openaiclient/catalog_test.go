// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The catalog of the build-service-graph skill describes the operations of
// this node as its table has them (see AGENTS.md at the root of the
// repository): an operation added, removed or changed here without updating
// the catalog fails this test.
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
				Path     string   `json:"path"`
				Encoding string   `json:"encoding"`
				Requires []string `json:"requires"`
				Streams  bool     `json:"streams"`
				Outputs  []string `json:"outputs"`
				Messages string   `json:"messages"`
			} `json:"operations"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, described := range document.Nodes[Kind].Operations {
		names = append(names, described.Name)
		op, ok := operations[described.Name]
		if !ok {
			t.Errorf("the skill catalog describes operation %q, which the node does not have", described.Name)
			continue
		}
		encoding := "json"
		if op.form {
			encoding = "multipart"
		}
		if described.Doc == "" || described.Path != op.path || described.Encoding != encoding ||
			strings.Join(described.Requires, ",") != strings.Join(op.required, ",") || described.Streams != op.streams {
			t.Errorf("operation %q: the skill catalog says path %s, %s, requires %v, streams %t; the node has %s, %s, %v, %t (or the description is missing)",
				described.Name, described.Path, described.Encoding, described.Requires, described.Streams, op.path, encoding, op.required, op.streams)
		}
		// The values of output the node accepts for the operation, as its
		// validation decides them; and the field the messages go in.
		outputs := []string{outputResponse}
		if op.text != nil {
			outputs = append(outputs, outputText)
		}
		if op.generated {
			outputs = append(outputs, outputJSON)
		}
		if described.Name == "embeddings" {
			outputs = append(outputs, outputTensor)
		}
		if strings.Join(described.Outputs, ",") != strings.Join(outputs, ",") {
			t.Errorf("operation %q: the skill catalog says the values of output are %v; the node accepts %v", described.Name, described.Outputs, outputs)
		}
		if described.Messages != op.messagesField {
			t.Errorf("operation %q: the skill catalog says the messages go in %q; the node puts them in %q", described.Name, described.Messages, op.messagesField)
		}
	}
	sort.Strings(names)
	if strings.Join(names, " ") != strings.Join(operationNames(), " ") {
		t.Errorf("the skill catalog describes the operations %v, the node has %v", names, operationNames())
	}
}
