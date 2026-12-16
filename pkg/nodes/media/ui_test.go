// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"os"
	"regexp"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The graph designer validates the operations of a media node against its
// own list (MEDIA_OPS in web/src/validate.js). That list must be the catalog:
// an operation the designer accepts and the server does not have fails the
// graph at start-up, and one the designer does not know is refused there.
func TestDesignerKnowsTheOperationsOfTheCatalog(t *testing.T) {
	source, err := os.ReadFile("../../../web/src/validate.js")
	require.NoError(t, err)
	declaration := regexp.MustCompile(`(?s)export const MEDIA_OPS = \[(.*?)\]`).FindSubmatch(source)
	require.NotNil(t, declaration, "MEDIA_OPS is declared in web/src/validate.js")
	var designer []string
	for _, name := range regexp.MustCompile(`'([a-z_]+)'`).FindAllSubmatch(declaration[1], -1) {
		designer = append(designer, string(name[1]))
	}
	sort.Strings(designer)
	assert.Equal(t, operationNames(), designer,
		"MEDIA_OPS in web/src/validate.js must list exactly the operations registered in pkg/nodes/media")
}
