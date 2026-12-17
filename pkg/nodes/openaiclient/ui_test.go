// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package openaiclient

import (
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The graph designer checks the settings of an openai node against its own
// list (SPEC_FIELDS.node.openai in web/src/validate.js), and its operations
// against OPENAI_OPERATIONS. Both lists must be those of this package: a
// setting the designer accepts and the node does not have fails the graph at
// start-up, and one it does not know is refused there.
func TestDesignerKnowsTheSettingsAndOperations(t *testing.T) {
	source, err := os.ReadFile("../../../web/src/validate.js")
	require.NoError(t, err)
	names := func(text []byte) []string {
		var out []string
		for _, match := range regexp.MustCompile(`'([a-z_]+)'`).FindAllSubmatch(text, -1) {
			out = append(out, string(match[1]))
		}
		sort.Strings(out)
		return out
	}

	settings := regexp.MustCompile(`(?s)\n\s+openai:\s+\[(.*?)\]`).FindSubmatch(source)
	require.NotNil(t, settings, "SPEC_FIELDS.node.openai is declared in web/src/validate.js")
	var tags []string
	configuration := reflect.TypeOf(Configuration{})
	for i := 0; i < configuration.NumField(); i++ {
		if tag := strings.Split(configuration.Field(i).Tag.Get("json"), ",")[0]; tag != "" && tag != "-" {
			tags = append(tags, tag)
		}
	}
	sort.Strings(tags)
	assert.Equal(t, tags, names(settings[1]),
		"SPEC_FIELDS.node.openai in web/src/validate.js must list exactly the settings of Configuration")

	declaration := regexp.MustCompile(`(?s)export const OPENAI_OPERATIONS = \{(.*?)\n\}`).FindSubmatch(source)
	require.NotNil(t, declaration, "OPENAI_OPERATIONS is declared in web/src/validate.js")
	var designer []string
	for _, match := range regexp.MustCompile(`(?m)^\s+([a-z_]+):\s+\{`).FindAllSubmatch(declaration[1], -1) {
		designer = append(designer, string(match[1]))
	}
	sort.Strings(designer)
	assert.Equal(t, operationNames(), designer,
		"OPENAI_OPERATIONS in web/src/validate.js must list exactly the operations of the node")
	for name, op := range operations {
		entry := regexp.MustCompile(`(?m)^\s+` + name + `:\s+\{ required: \[(.*?)\]`).FindSubmatch(declaration[1])
		if assert.NotNil(t, entry, name) {
			required := names(entry[1])
			want := append([]string(nil), op.required...)
			sort.Strings(want)
			assert.Equal(t, want, required, "required fields of %s", name)
		}
	}
}
