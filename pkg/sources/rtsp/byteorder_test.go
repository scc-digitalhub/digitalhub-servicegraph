// SPDX-FileCopyrightText: © 2025 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package rtsp

import (
	"bytes"
	"testing"
)

// Each sample is reversed by its own width; 24-bit audio used to be swapped
// in pairs of bytes, and the last byte of 8-bit audio was zeroed.
func TestToLittleEndian(t *testing.T) {
	for _, tc := range []struct {
		name     string
		bitDepth int
		in, want []byte
	}{
		{"16-bit", 16, []byte{0x12, 0x34, 0xab, 0xcd}, []byte{0x34, 0x12, 0xcd, 0xab}},
		{"24-bit", 24, []byte{0x12, 0x34, 0x56, 0xab, 0xcd, 0xef}, []byte{0x56, 0x34, 0x12, 0xef, 0xcd, 0xab}},
		{"8-bit", 8, []byte{0x01, 0x02, 0x03}, []byte{0x01, 0x02, 0x03}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := toLittleEndian(tc.in, tc.bitDepth); !bytes.Equal(got, tc.want) {
				t.Errorf("got % x, want % x", got, tc.want)
			}
		})
	}
}

// The rolling buffer drops whole frames, so that every snapshot and chunk
// starts on a sample boundary.
func TestAudioBuffer_KeepsWholeFrames(t *testing.T) {
	b := newAudioBuffer(7) // not a multiple of the 6-byte frame (24-bit stereo)
	b.setFormat(24, 2)
	b.append([]byte{1, 2, 3, 4, 5, 6})
	b.append([]byte{7, 8, 9, 10, 11, 12})
	if got := b.snapshot(); !bytes.Equal(got, []byte{7, 8, 9, 10, 11, 12}) {
		t.Errorf("snapshot: got %v, want the last whole frame", got)
	}
	if got := b.latestChunk(10); !bytes.Equal(got, []byte{7, 8, 9, 10, 11, 12}) {
		t.Errorf("chunk: got %v, want one whole frame", got)
	}
}
