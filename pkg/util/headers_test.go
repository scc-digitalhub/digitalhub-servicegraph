// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"reflect"
	"testing"
)

func TestHeaderForwarding(t *testing.T) {
	request := map[string]string{
		"Authorization":   "Bearer secret",
		"Cookie":          "sid=1",
		"X-Api-Key":       "k",
		"X-Auth-Token":    "t",
		"X-Tenant":        "acme",
		"Accept":          "application/json",
		"Content-Type":    "image/jpeg",
		"Content-Length":  "10",
		"Accept-Encoding": "gzip",
		"Host":            "gateway",
	}
	list := func(names ...string) *[]string { return &names }

	all := map[string]string{"Authorization": "Bearer secret", "Cookie": "sid=1", "X-Api-Key": "k", "X-Auth-Token": "t", "X-Tenant": "acme", "Accept": "application/json"}

	cases := []struct {
		name   string
		policy HeaderForwarding
		want   map[string]string
	}{
		{"omitted: all headers, credentials included", NewHeaderForwarding(nil), all},
		{"explicit empty list: nothing", NewHeaderForwarding(list()), map[string]string{}},
		{"named headers only, any case", NewHeaderForwarding(list("authorization", "x-tenant")),
			map[string]string{"Authorization": "Bearer secret", "X-Tenant": "acme"}},
		{"star: all", NewHeaderForwarding(list("*")), all},
		{"connection/framing headers are never forwarded", NewHeaderForwarding(list("Host", "Content-Length", "Content-Type")),
			map[string]string{}},
	}
	for _, tc := range cases {
		if got := tc.policy.Select(request); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSetHeader_ReplacesOtherCase(t *testing.T) {
	headers := map[string]string{"content-type": "text/plain"}
	SetHeader(headers, "Content-Type", "application/json")
	if len(headers) != 1 || headers["Content-Type"] != "application/json" {
		t.Errorf("unexpected headers: %v", headers)
	}
}
