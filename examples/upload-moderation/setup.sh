#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Downloads a picture to try the example with, which is not kept in the
# repository: crew.jpg, the official portrait of the crew of Apollo 11 (NASA,
# public domain, from Wikimedia Commons), 1280 pixels wide.

set -eu
cd "$(dirname "$0")"
UA="servicegraph-examples/1.0 (https://github.com/scc-digitalhub/digitalhub-servicegraph)"

if [ ! -f crew.jpg ]; then
	curl -fsSL -A "$UA" -o crew.jpg \
		"https://upload.wikimedia.org/wikipedia/commons/thumb/3/3d/Apollo_11_Crew.jpg/1280px-Apollo_11_Crew.jpg"
fi
echo "Ready: crew.jpg"
