#!/usr/bin/env python3

# SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
#
# SPDX-License-Identifier: Apache-2.0

"""
A stand-in for a home automation API (the REST API of Home Assistant, a
building's management system): it keeps the state of a few devices.

- POST /lights      {"room": "kitchen", "on": true}
- POST /thermostat  {"room": "bedroom", "degrees": 21}
- POST /status      {"device": "garage_door"}
- GET  /state       everything
- GET  /health

Every answer is {"ok": true/false, "device": ..., "state": ..., "message": ...}.
Only the Python standard library is used.
"""

import json
import os
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOMS = ["kitchen", "living_room", "bedroom", "bathroom"]
LOCK = threading.Lock()
STATE = {
    "lights": {room: False for room in ROOMS},
    "thermostat": {room: 19.0 for room in ROOMS},
    "garage_door": "open",
    "front_door": "locked",
}


def act(path, body):
    with LOCK:
        if path == "/lights":
            room = body.get("room")
            if room not in ROOMS:
                return {"ok": False, "message": f"there is no room called {room}"}
            STATE["lights"][room] = bool(body.get("on"))
            return {"ok": True, "device": f"{room} light", "state": "on" if STATE["lights"][room] else "off"}
        if path == "/thermostat":
            room = body.get("room")
            if room not in ROOMS:
                return {"ok": False, "message": f"there is no room called {room}"}
            degrees = float(body.get("degrees", 0))
            if not 10 <= degrees <= 28:
                return {"ok": False, "message": f"{degrees} degrees is outside 10 to 28"}
            STATE["thermostat"][room] = degrees
            return {"ok": True, "device": f"{room} thermostat", "state": f"{degrees:g} degrees"}
        if path == "/status":
            device = body.get("device")
            if device in ("garage_door", "front_door"):
                return {"ok": True, "device": device.replace("_", " "), "state": STATE[device]}
            if device == "lights":
                on = [r for r, v in STATE["lights"].items() if v]
                return {"ok": True, "device": "lights", "state": "on in " + ", ".join(on) if on else "all off"}
            return {"ok": False, "message": f"unknown device {device}"}
    return None


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        try:
            body = json.loads(self.rfile.read(length) or b"{}")
        except ValueError:
            self._reply(400, {"ok": False, "message": "not JSON"})
            return
        result = act(self.path, body)
        if result is None:
            self._reply(404, {"ok": False, "message": "not found"})
            return
        print(self.path, json.dumps(body), "->", json.dumps(result), flush=True)
        self._reply(200, result)

    def do_GET(self):
        if self.path == "/health":
            self._reply(200, {"status": "healthy"})
        elif self.path == "/state":
            with LOCK:
                self._reply(200, STATE)
        else:
            self._reply(404, {"ok": False, "message": "not found"})

    def _reply(self, status, document):
        data = json.dumps(document).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


def main():
    port = int(os.getenv("PORT", "8097"))
    print(f"Home API on http://0.0.0.0:{port}", flush=True)
    ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()


if __name__ == "__main__":
    main()
