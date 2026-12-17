#!/bin/sh

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

# Sends a report as the city's app would: a JSON document with the text, the
# position and the photo in base64.
#
#   examples/city-report/report.sh examples/city-report/pictures/pothole.jpg \
#     "There is a deep pothole in via Roma, my scooter nearly fell in it." [lat] [lon] [url]

set -eu
picture=$1
text=$2
lat=${3:-46.0679}
lon=${4:-11.1211}
url=${5:-http://localhost:8080/}

python3 - "$picture" "$text" "$lat" "$lon" <<'EOF' | curl -s -H 'Content-Type: application/json' --data-binary @- "$url"
import base64, json, sys
picture, text, lat, lon = sys.argv[1:5]
with open(picture, "rb") as f:
    image = base64.b64encode(f.read()).decode("ascii")
print(json.dumps({"text": text, "lat": float(lat), "lon": float(lon), "image_b64": image}))
EOF
echo
