// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package payload

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// Content types of the encoded media this package recognises.
const (
	ContentTypePNG  = "image/png"
	ContentTypeWAV  = "audio/wav"
	ContentTypeMP3  = "audio/mpeg"
	ContentTypeFLAC = "audio/flac"
	ContentTypeOgg  = "audio/ogg"
	ContentTypeMP4A = "audio/mp4"
	ContentTypeWebM = "audio/webm"
)

// SniffMedia returns the content type of encoded media from their first
// bytes: a JPEG or PNG picture, or a WAV, MP3, FLAC, Ogg, MP4 (M4A) or WebM
// audio file. Nothing is decoded. It returns "" for anything else.
//
// MP4 and WebM files are containers that may hold video as well; they are
// reported as audio, as what this is used for is to name an upload.
func SniffMedia(data []byte) string {
	switch {
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return ContentTypeJPEG
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return ContentTypePNG
	case len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE")):
		return ContentTypeWAV
	case bytes.HasPrefix(data, []byte("ID3")):
		return ContentTypeMP3
	case len(data) >= 2 && data[0] == 0xFF && data[1]&0xE0 == 0xE0 && (data[1]>>1)&0x03 != 0:
		// An MPEG audio frame header: 11 bits of sync, and a layer that is
		// not 0 (layer bits 00 are the ADTS header of AAC).
		return ContentTypeMP3
	case bytes.HasPrefix(data, []byte("fLaC")):
		return ContentTypeFLAC
	case bytes.HasPrefix(data, []byte("OggS")):
		return ContentTypeOgg
	case len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")):
		return ContentTypeMP4A
	case bytes.HasPrefix(data, []byte{0x1A, 0x45, 0xDF, 0xA3}):
		return ContentTypeWebM
	}
	return ""
}

// AudioFormat returns the short name of an audio content type, as APIs that
// take audio files name them ("wav", "mp3", "flac", "ogg", "m4a", "webm"),
// and "" for a content type that is not one of these.
func AudioFormat(contentType string) string {
	switch MediaType(contentType) {
	case ContentTypeWAV, "audio/x-wav", "audio/wave", "audio/vnd.wave":
		return "wav"
	case ContentTypeMP3, "audio/mp3":
		return "mp3"
	case ContentTypeFLAC, "audio/x-flac":
		return "flac"
	case ContentTypeOgg:
		return "ogg"
	case ContentTypeMP4A, "audio/m4a", "audio/x-m4a":
		return "m4a"
	case ContentTypeWebM:
		return "webm"
	}
	return ""
}

// WAV returns audio as a WAV file: a 44-byte header followed by the samples.
// Integer samples are written as PCM, 32-bit float samples as IEEE floats.
func WAV(audio *Audio) []byte {
	data := audio.data
	format := uint16(1) // integer PCM
	if audio.IsFloat() {
		format = 3 // IEEE float
	}
	sampleBytes := (audio.BitDepth() + 7) / 8
	blockAlign := audio.Channels() * sampleBytes
	out := make([]byte, 0, 44+len(data))
	out = append(out, "RIFF"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(36+len(data)))
	out = append(out, "WAVEfmt "...)
	out = binary.LittleEndian.AppendUint32(out, 16)
	out = binary.LittleEndian.AppendUint16(out, format)
	out = binary.LittleEndian.AppendUint16(out, uint16(audio.Channels()))
	out = binary.LittleEndian.AppendUint32(out, uint32(audio.SampleRate()))
	out = binary.LittleEndian.AppendUint32(out, uint32(audio.SampleRate()*blockAlign))
	out = binary.LittleEndian.AppendUint16(out, uint16(blockAlign))
	out = binary.LittleEndian.AppendUint16(out, uint16(audio.BitDepth()))
	out = append(out, "data"...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	out = append(out, data...)
	return out
}

// Format codes of the fmt chunk of a WAV file.
const (
	wavFormatPCM        = 1
	wavFormatFloat      = 3
	wavFormatExtensible = 0xFFFE
)

// DecodeWAV reads a WAV file into an audio buffer: integer PCM of 8, 16, 24
// or 32 bits (8-bit samples are unsigned, as in WAV), or 32-bit floats, in
// the plain or the extensible format. The samples are not copied. Chunks
// other than fmt and data are skipped; a data chunk whose size is unknown
// (0 or 0xFFFFFFFF, as streaming writers leave it) runs to the end of the
// file.
func DecodeWAV(data []byte) (*Audio, error) {
	if len(data) < 12 || !bytes.Equal(data[0:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WAVE")) {
		return nil, errors.New("not a WAV file")
	}
	var (
		format, channels, bits uint16
		rate                   uint32
		haveFormat             bool
	)
	rest := data[12:]
	for len(rest) >= 8 {
		id := string(rest[0:4])
		size := binary.LittleEndian.Uint32(rest[4:8])
		body := rest[8:]
		if id == "data" && (size == 0 || size == 0xFFFFFFFF || uint64(size) > uint64(len(body))) {
			size = uint32(len(body))
		}
		if uint64(size) > uint64(len(body)) {
			return nil, fmt.Errorf("the %q chunk of the WAV file is cut short", id)
		}
		chunk := body[:size]
		switch id {
		case "fmt ":
			if len(chunk) < 16 {
				return nil, errors.New("the fmt chunk of the WAV file is too short")
			}
			format = binary.LittleEndian.Uint16(chunk[0:2])
			channels = binary.LittleEndian.Uint16(chunk[2:4])
			rate = binary.LittleEndian.Uint32(chunk[4:8])
			bits = binary.LittleEndian.Uint16(chunk[14:16])
			if format == wavFormatExtensible {
				if len(chunk) < 26 {
					return nil, errors.New("the fmt chunk of the extensible WAV file is too short")
				}
				// The first two bytes of the sub-format GUID are the format.
				format = binary.LittleEndian.Uint16(chunk[24:26])
			}
			haveFormat = true
		case "data":
			if !haveFormat {
				return nil, errors.New("the WAV file has its data before its format")
			}
			if channels == 0 || rate == 0 {
				return nil, fmt.Errorf("the WAV file has no valid format (%d Hz, %d channels)", rate, channels)
			}
			// The format is checked before the size of a frame is computed
			// from it: 0 bits would make it 0.
			integer := format == wavFormatPCM && (bits == 8 || bits == 16 || bits == 24 || bits == 32)
			float := format == wavFormatFloat && bits == 32
			if !integer && !float {
				return nil, fmt.Errorf("WAV audio of format %d with %d bits per sample is not supported (integer PCM of 8, 16, 24 or 32 bits, or 32-bit floats)", format, bits)
			}
			frame := int(channels) * int(bits/8)
			samples := chunk[:len(chunk)-len(chunk)%frame]
			if float {
				return NewFloatPCM(samples, int(rate), int(channels), "wav"), nil
			}
			return NewPCM(samples, int(rate), int(bits), int(channels), "wav"), nil
		}
		// Chunks are padded to an even size.
		next := 8 + int(size) + int(size%2)
		if next > len(rest) {
			break
		}
		rest = rest[next:]
	}
	return nil, errors.New("the WAV file has no data chunk")
}
