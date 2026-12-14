// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package http

import "testing"

func TestParseConfiguration_PortDefault(t *testing.T) {
	conf, err := parseConfiguration(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if conf.Port != 8080 {
		t.Errorf("omitted port must default to 8080, got %d", conf.Port)
	}
	conf, err = parseConfiguration(map[string]any{"port": 0})
	if err != nil {
		t.Fatal(err)
	}
	if conf.Port != 0 {
		t.Errorf("explicit port 0 must be kept (OS-assigned), got %d", conf.Port)
	}
	if conf.ProcessTimeout != 30 || conf.MaxInputSize != 10*1024*1024 {
		t.Errorf("defaults not applied: %+v", conf)
	}
}

func TestForwardsResponseHeader(t *testing.T) {
	conf := &Configuration{ResponseHeaders: []string{"X-Model-Version"}}
	for name, want := range map[string]bool{
		"content-type": true, "x-model-version": true, "Retry-After": true,
		"Set-Cookie": false, "Content-Length": false, "Server": false,
	} {
		if got := conf.forwardsResponseHeader(name); got != want {
			t.Errorf("forwardsResponseHeader(%q) = %v, want %v", name, got, want)
		}
	}
}

// The write timeout covers the whole handling of a request, so its default
// must outlast the process timeout (a fixed 10 s default used to cut off
// pipelines slower than that).
func TestParseConfiguration_WriteTimeoutDerivedFromProcessTimeout(t *testing.T) {
	cases := []struct {
		name string
		spec map[string]any
		want int
	}{
		{"both omitted", map[string]any{}, 35},
		{"process timeout set", map[string]any{"process_timeout": 120}, 125},
		{"write timeout set explicitly", map[string]any{"process_timeout": 120, "write_timeout": 20}, 20},
	}
	for _, tc := range cases {
		conf, err := parseConfiguration(tc.spec)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if conf.WriteTimeout != tc.want {
			t.Errorf("%s: write timeout = %d, want %d", tc.name, conf.WriteTimeout, tc.want)
		}
	}
}
