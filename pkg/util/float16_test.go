// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"math"
	"math/rand"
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

// A float64 is rounded to half precision once. Rounding it to float32 first
// can land exactly half-way between two half-precision values, and the
// second rounding then goes the wrong way.
func TestFloat64ToFloat16_RoundsOnce(t *testing.T) {
	above := 1 + 0x1p-11 + 0x1p-40 // just above half-way between 1 and the next half
	if got := float64ToFloat16(above); got != 0x3C01 {
		t.Errorf("float64ToFloat16(1+2^-11+2^-40) = %#04x, want 0x3c01", got)
	}
	if got := float64ToFloat16(1 + 0x1p-11); got != 0x3C00 { // exactly half-way: to even
		t.Errorf("float64ToFloat16(1+2^-11) = %#04x, want 0x3c00", got)
	}
}

// Every result is the nearest half-precision value (ties to even), checked
// against its neighbours on random inputs across the whole range.
func TestFloat64ToFloat16_IsNearest(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	value := func(h uint16) float64 { return float64(float16ToFloat32(h)) }
	for i := 0; i < 200000; i++ {
		x := math.Ldexp(r.Float64(), r.Intn(44)-26) // from below the smallest subnormal to past the largest finite
		h := float64ToFloat16(x)
		if h == 0x7C00 { // overflow: x must be at or past half-way to the next power
			if x < 65520 {
				t.Fatalf("%g became infinity", x)
			}
			continue
		}
		got := math.Abs(x - value(h))
		for _, n := range []uint16{h - 1, h + 1} {
			if h == 0 && n == h-1 || n >= 0x7C00 {
				continue
			}
			other := math.Abs(x - value(n))
			if other < got || (other == got && h&1 == 1) {
				t.Fatalf("float64ToFloat16(%g) = %#04x (%g), but %#04x (%g) is nearer", x, h, value(h), n, value(n))
			}
		}
	}
}
