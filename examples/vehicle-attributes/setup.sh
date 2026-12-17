#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Downloads what the example needs and does not keep in the repository:
#
# - CLIP, by running the setup of the visual-search example, whose models/
#   folder this example's services use (it also downloads that example's
#   pictures);
# - pictures/*.jpg: five photographs of vehicles from Wikimedia Commons, all
#   CC0 (see the README).

set -eu
cd "$(dirname "$0")"
UA="servicegraph-examples/1.0 (https://github.com/scc-digitalhub/digitalhub-servicegraph)"
COMMONS="https://upload.wikimedia.org/wikipedia/commons/thumb"

../visual-search/setup.sh

mkdir -p pictures
get() {
	[ -f "pictures/$1" ] || { curl -fsSL -A "$UA" -o "pictures/$1" "$COMMONS/$2"; sleep 1; }
}
get iveco-ostuni.jpg "2/22/Iveco_Daily_30-8_in_Ostuni%2C_Italy_%281%29.jpg/1280px-Iveco_Daily_30-8_in_Ostuni%2C_Italy_%281%29.jpg"
get hymer-azay.jpg "7/78/Mercedes-Benz_Hymer_S700_in_Azay-le-Rideau%2C_France_%282%29.jpg/1280px-Mercedes-Benz_Hymer_S700_in_Azay-le-Rideau%2C_France_%282%29.jpg"
get lt28-paimpol.jpg "8/88/Volkswagen_LT28_in_Paimpol%2C_France.jpg/1280px-Volkswagen_LT28_in_Paimpol%2C_France.jpg"
get t2-paimpol.jpg "9/9d/Volkswagen_Transporter_T2_in_Paimpol%2C_France.jpg/1280px-Volkswagen_Transporter_T2_in_Paimpol%2C_France.jpg"
get blue-truck.jpg "2/2e/Blue_truck_and_yellow_building_%28Unsplash%29.jpg/960px-Blue_truck_and_yellow_building_%28Unsplash%29.jpg"

echo "Ready: pictures/"
