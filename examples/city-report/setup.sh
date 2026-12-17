#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Downloads what the example needs and does not keep in the repository:
#
# - the plate detector, by running the setup of the plate-reader example,
#   whose models/ folder this example's plate detector uses (it also
#   downloads that example's pictures);
# - pictures/*.jpg: four photographs of the kind citizens send, from Wikimedia
#   Commons, CC0 or public domain (see the README), 1280 pixels wide.

set -eu
cd "$(dirname "$0")"
UA="servicegraph-examples/1.0 (https://github.com/scc-digitalhub/digitalhub-servicegraph)"
COMMONS="https://upload.wikimedia.org/wikipedia/commons/thumb"

../plate-reader/setup.sh

mkdir -p pictures
get() {
	[ -f "pictures/$1" ] || { curl -fsSL -A "$UA" -o "pictures/$1" "$COMMONS/$2"; sleep 1; }
}
get pothole.jpg "3/36/Potholes_in_Bengaluru_road.jpg/1280px-Potholes_in_Bengaluru_road.jpg"
get pothole-2.jpg "9/9b/Otro_bache.jpg/1280px-Otro_bache.jpg"
get bin.jpg "9/9e/I_was_going_to_pick_up_some_trash%2C_but_the_goldarn_trash_receptacle_was_already_overflowing%2C_2014_06_15_%281%29.jpg/1280px-I_was_going_to_pick_up_some_trash%2C_but_the_goldarn_trash_receptacle_was_already_overflowing%2C_2014_06_15_%281%29.jpg"
get graffiti.jpg "9/9a/Venice_graffiti_%28Unsplash%29.jpg/1280px-Venice_graffiti_%28Unsplash%29.jpg"

echo "Ready: pictures/"
