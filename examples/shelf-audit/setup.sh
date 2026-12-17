#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Downloads three large photographs of shelves from Wikimedia Commons, all CC0
# (see the README), which are not kept in the repository.

set -eu
cd "$(dirname "$0")"
UA="servicegraph-examples/1.0 (https://github.com/scc-digitalhub/digitalhub-servicegraph)"
COMMONS="https://upload.wikimedia.org/wikipedia/commons/thumb"

mkdir -p pictures
get() {
	[ -f "pictures/$1" ] || { curl -fsSL -A "$UA" -o "pictures/$1" "$COMMONS/$2"; sleep 1; }
}
get bookshelf.jpg "1/13/Bookshelf_%28Unsplash%29.jpg/3840px-Bookshelf_%28Unsplash%29.jpg"
get bookstore.jpg "4/4c/Bookstore_shelves.jpg/1920px-Bookstore_shelves.jpg"
get water.jpg "5/55/Rows_of_gallons_of_drinking_water_and_spring_water_on_a_supermarket_shelf_in_Clearwater%2C_Florida%2C_US%2C_on_12_October_2022_%2802%29.jpg/3840px-Rows_of_gallons_of_drinking_water_and_spring_water_on_a_supermarket_shelf_in_Clearwater%2C_Florida%2C_US%2C_on_12_October_2022_%2802%29.jpg"

echo "Ready: pictures/"
