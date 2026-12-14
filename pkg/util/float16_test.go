// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"math"
	"testing"
)

func TestFloat32ToFloat16(t *testing.T) {
	known := map[float32]uint16{
		0: 0x0000, 1: 0x3C00, -2: 0xC000, 0.5: 0x3800, 65504: 0x7BFF,
		float32(math.Inf(1)): 0x7C00, float32(math.Inf(-1)): 0xFC00,
		1e10:               0x7C00, // overflow
		5.9604645e-08:      0x0001, // smallest subnormal
		1e-10:              0x0000, // underflow
		float32(1.0 / 3.0): 0x3555,
	}
	for in, want := range known {
		if got := float32ToFloat16(in); got != want {
			t.Errorf("float32ToFloat16(%g) = %#04x, want %#04x", in, got, want)
		}
	}
	// Every half-precision value must survive a round trip.
	for bits := 0; bits <= 0xFFFF; bits++ {
		f := float16ToFloat32(uint16(bits))
		if f != f { // NaN
			continue
		}
		if got := float32ToFloat16(f); got != uint16(bits) {
			t.Fatalf("round trip failed for %#04x: got %#04x", bits, got)
		}
	}
}
