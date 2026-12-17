// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"encoding/binary"
	"testing"
)

// wavFile builds a WAV file with the given fmt fields and extra chunks before
// its data.
func wavFile(format, channels uint16, rate uint32, bits uint16, extensible bool, extra []byte, data []byte) []byte {
	var fmtChunk []byte
	code := format
	if extensible {
		code = wavFormatExtensible
	}
	fmtChunk = binary.LittleEndian.AppendUint16(fmtChunk, code)
	fmtChunk = binary.LittleEndian.AppendUint16(fmtChunk, channels)
	fmtChunk = binary.LittleEndian.AppendUint32(fmtChunk, rate)
	block := uint32(channels) * uint32((bits+7)/8)
	fmtChunk = binary.LittleEndian.AppendUint32(fmtChunk, rate*block)
	fmtChunk = binary.LittleEndian.AppendUint16(fmtChunk, uint16(block))
	fmtChunk = binary.LittleEndian.AppendUint16(fmtChunk, bits)
	if extensible {
		fmtChunk = binary.LittleEndian.AppendUint16(fmtChunk, 22)
		fmtChunk = binary.LittleEndian.AppendUint16(fmtChunk, bits)
		fmtChunk = binary.LittleEndian.AppendUint32(fmtChunk, 0)
		fmtChunk = binary.LittleEndian.AppendUint16(fmtChunk, format)
		fmtChunk = append(fmtChunk, make([]byte, 14)...)
	}
	out := []byte("RIFF\x00\x00\x00\x00WAVE")
	out = append(out, "fmt "...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(fmtChunk)))
	out = append(out, fmtChunk...)
	out = append(out, extra...)
	out = append(out, "data"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	return append(out, data...)
}

func TestDecodeWAV(t *testing.T) {
	// What WAV writes, DecodeWAV reads.
	pcm := NewPCM([]byte{1, 2, 3, 4, 5, 6, 7, 8}, 22050, 16, 2, "lpcm")
	audio, err := DecodeWAV(WAV(pcm))
	if err != nil {
		t.Fatal(err)
	}
	if audio.SampleRate() != 22050 || audio.Channels() != 2 || audio.BitDepth() != 16 || audio.IsFloat() || audio.Frames() != 2 {
		t.Errorf("got %d Hz, %d ch, %d bit, float %v, %d frames", audio.SampleRate(), audio.Channels(), audio.BitDepth(), audio.IsFloat(), audio.Frames())
	}
	floats, err := DecodeWAV(WAV(NewFloatPCM(make([]byte, 16), 48000, 1, "x")))
	if err != nil || !floats.IsFloat() || floats.Frames() != 4 {
		t.Errorf("float WAV: %v, %v", floats, err)
	}

	// An extensible format, a LIST chunk of odd size before the data (padded),
	// 24-bit samples, and a data size left unknown by a streaming writer.
	list := []byte("LIST\x03\x00\x00\x00abc\x00")
	file := wavFile(wavFormatPCM, 1, 16000, 24, true, list, make([]byte, 9))
	audio, err = DecodeWAV(file)
	if err != nil || audio.BitDepth() != 24 || audio.Frames() != 3 {
		t.Fatalf("extensible WAV: %v, %v", audio, err)
	}
	streaming := wavFile(wavFormatPCM, 1, 8000, 8, false, nil, make([]byte, 5))
	binary.LittleEndian.PutUint32(streaming[len(streaming)-9:], 0xFFFFFFFF)
	audio, err = DecodeWAV(streaming)
	if err != nil || audio.Frames() != 5 {
		t.Fatalf("WAV with an unknown data size: %v, %v", audio, err)
	}

	for name, data := range map[string][]byte{
		"not a WAV":     []byte("ID3\x04"),
		"no data":       wavFile(wavFormatPCM, 1, 8000, 16, false, nil, nil)[:36],
		"a-law":         wavFile(6, 1, 8000, 8, false, nil, make([]byte, 4)),
		"64-bit floats": wavFile(wavFormatFloat, 1, 8000, 64, false, nil, make([]byte, 8)),
		"no channels":   wavFile(wavFormatPCM, 0, 8000, 16, false, nil, make([]byte, 4)),
		"0 bits":        wavFile(wavFormatPCM, 1, 8000, 0, false, nil, make([]byte, 4)),
		"12 bits":       wavFile(wavFormatPCM, 1, 8000, 12, false, nil, make([]byte, 4)),
		"0-bit floats":  wavFile(wavFormatFloat, 2, 8000, 0, false, nil, make([]byte, 4)),
	} {
		if _, err := DecodeWAV(data); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
