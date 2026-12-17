// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"time"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
)

// ContentTypePCM is the content type of an audio part: raw linear PCM in
// little-endian byte order. (It is not audio/L16, which by definition is
// big-endian.)
const ContentTypePCM = "audio/pcm"

// Audio is an audio part: interleaved linear PCM samples in little-endian
// byte order, signed integers or 32-bit floats in [-1, 1].
type Audio struct {
	data       []byte
	sampleRate int
	bitDepth   int
	channels   int
	codec      string
	float      bool
}

var _ streams.Part = (*Audio)(nil)

// NewPCM returns an audio part for PCM data, which must not be modified
// afterwards. bitDepth is the size of a sample in bits; codec names the
// format the audio had at its source ("lpcm", "g711-ulaw", ...), for
// information.
func NewPCM(data []byte, sampleRate, bitDepth, channels int, codec string) *Audio {
	return &Audio{data: data, sampleRate: sampleRate, bitDepth: bitDepth, channels: channels, codec: codec}
}

// NewFloatPCM returns an audio part for 32-bit float samples, which must not
// be modified afterwards.
func NewFloatPCM(data []byte, sampleRate, channels int, codec string) *Audio {
	return &Audio{data: data, sampleRate: sampleRate, bitDepth: 32, channels: channels, codec: codec, float: true}
}

// IsFloat reports whether the samples are 32-bit floats and not integers.
func (a *Audio) IsFloat() bool { return a.float }

func (a *Audio) ContentType() string    { return ContentTypePCM }
func (a *Audio) Bytes() ([]byte, error) { return a.data, nil }

// SampleRate is the number of frames per second.
func (a *Audio) SampleRate() int { return a.sampleRate }

// BitDepth is the size of a sample in bits.
func (a *Audio) BitDepth() int { return a.bitDepth }

// Channels is the number of samples in a frame.
func (a *Audio) Channels() int { return a.channels }

// Codec names the format the audio had at its source.
func (a *Audio) Codec() string { return a.codec }

// Frames is the number of frames (one sample of every channel) in the part.
func (a *Audio) Frames() int {
	frameBytes := a.channels * ((a.bitDepth + 7) / 8)
	if frameBytes <= 0 {
		return 0
	}
	return len(a.data) / frameBytes
}

// Duration is the playing time of the part.
func (a *Audio) Duration() time.Duration {
	if a.sampleRate <= 0 {
		return 0
	}
	return time.Duration(a.Frames()) * time.Second / time.Duration(a.sampleRate)
}
