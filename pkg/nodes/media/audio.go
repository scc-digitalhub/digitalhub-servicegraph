// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams"
	"github.com/scc-digitalhub/digitalhub-servicegraph/pkg/streams/payload"
)

func init() {
	audioKinds := []kind{unknownKind, audioKind}
	register("pcm", opSpec{accepts: audioKinds, produces: audioKind, build: buildPCM})
	register("resample", opSpec{accepts: audioKinds, produces: audioKind, build: buildResample})
	register("pad_or_trim", opSpec{accepts: audioKinds, produces: audioKind, build: buildPadOrTrim})
	register("vad", opSpec{accepts: audioKinds, produces: audioKind, drops: true, build: buildVAD})
	register("wav", opSpec{accepts: audioKinds, produces: bytesKind, build: buildWAV})
}

// asAudio returns a value as audio.
func asAudio(value streams.Part) (*payload.Audio, error) {
	audio, ok := value.(*payload.Audio)
	if !ok {
		return nil, fmt.Errorf("expected audio, got %s (audio comes from the RTSP source, with its sample rate and format)", describe(value))
	}
	if audio.Channels() < 1 || audio.SampleRate() < 1 {
		return nil, fmt.Errorf("the audio has no valid format (%d Hz, %d channels)", audio.SampleRate(), audio.Channels())
	}
	return audio, nil
}

// samples returns the samples of an audio buffer as floats from -1 to 1,
// interleaved.
func samples(audio *payload.Audio) ([]float32, error) {
	data, _ := audio.Bytes()
	if audio.IsFloat() {
		out := make([]float32, len(data)/4)
		for i := range out {
			out[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:]))
		}
		return out, nil
	}
	switch audio.BitDepth() {
	case 16:
		out := make([]float32, len(data)/2)
		for i := range out {
			out[i] = float32(int16(binary.LittleEndian.Uint16(data[2*i:]))) / 32768
		}
		return out, nil
	case 24:
		out := make([]float32, len(data)/3)
		for i := range out {
			v := int32(data[3*i]) | int32(data[3*i+1])<<8 | int32(int8(data[3*i+2]))<<16
			out[i] = float32(v) / 8388608
		}
		return out, nil
	case 32:
		out := make([]float32, len(data)/4)
		for i := range out {
			out[i] = float32(float64(int32(binary.LittleEndian.Uint32(data[4*i:]))) / 2147483648)
		}
		return out, nil
	case 8:
		// 8-bit PCM is unsigned.
		out := make([]float32, len(data))
		for i, b := range data {
			out[i] = (float32(b) - 128) / 128
		}
		return out, nil
	}
	return nil, fmt.Errorf("audio of %d bits per sample is not supported", audio.BitDepth())
}

// fromSamples builds an audio buffer from floats from -1 to 1: 32-bit floats
// when float is set, otherwise 16-bit integers (values outside the range are
// clipped).
func fromSamples(values []float32, sampleRate, channels int, codec string, float bool) *payload.Audio {
	if float {
		data := make([]byte, 0, 4*len(values))
		for _, v := range values {
			data = binary.LittleEndian.AppendUint32(data, math.Float32bits(v))
		}
		return payload.NewFloatPCM(data, sampleRate, channels, codec)
	}
	data := make([]byte, 0, 2*len(values))
	for _, v := range values {
		data = binary.LittleEndian.AppendUint16(data, uint16(toInt16(v)))
	}
	return payload.NewPCM(data, sampleRate, 16, channels, codec)
}

func toInt16(v float32) int16 {
	scaled := math.Round(float64(v) * 32768)
	if scaled > 32767 {
		return 32767
	}
	if scaled < -32768 {
		return -32768
	}
	return int16(scaled)
}

// keepsFormat reports whether an operation that works on floats should give
// its result back as floats: it does when it was given floats, and gives
// 16-bit integers otherwise.
func keepsFormat(audio *payload.Audio) bool {
	return audio.IsFloat()
}

// ---- pcm

func buildPCM(params map[string]any) (operation, error) {
	conf := struct {
		// Format is the sample format to produce: "s16" (16-bit integers)
		// or "f32" (32-bit floats from -1 to 1). Omitted: unchanged, except
		// that integers of another size become 16-bit.
		Format string `json:"format,omitempty"`
		// Channels is "mono" to mix the channels down to one. Omitted:
		// unchanged.
		Channels string `json:"channels,omitempty"`
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	switch conf.Format {
	case "", "s16", "f32":
	default:
		return nil, errors.New(`format must be "s16" or "f32"`)
	}
	if conf.Channels != "" && conf.Channels != "mono" {
		return nil, errors.New(`channels must be "mono"`)
	}
	if conf.Format == "" && conf.Channels == "" {
		return nil, errors.New("pcm requires a format or channels")
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		audio, err := asAudio(value)
		if err != nil {
			return nil, err
		}
		values, err := samples(audio)
		if err != nil {
			return nil, err
		}
		channels := audio.Channels()
		if conf.Channels == "mono" && channels > 1 {
			mono := make([]float32, len(values)/channels)
			for i := range mono {
				sum := float32(0)
				for ch := 0; ch < channels; ch++ {
					sum += values[i*channels+ch]
				}
				mono[i] = sum / float32(channels)
			}
			values, channels = mono, 1
		}
		float := keepsFormat(audio)
		if conf.Format != "" {
			float = conf.Format == "f32"
		}
		return fromSamples(values, audio.SampleRate(), channels, audio.Codec(), float), nil
	}, nil
}

// ---- resample

func buildResample(params map[string]any) (operation, error) {
	conf := struct {
		// Rate is the sample rate to produce, in Hz.
		Rate int `json:"rate"`
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	if conf.Rate < 1 {
		return nil, errors.New("resample requires a positive rate")
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		audio, err := asAudio(value)
		if err != nil {
			return nil, err
		}
		if audio.SampleRate() == conf.Rate {
			return audio, nil
		}
		values, err := samples(audio)
		if err != nil {
			return nil, err
		}
		channels := audio.Channels()
		r := newResampler(audio.SampleRate(), conf.Rate)
		out := make([]float32, r.length(len(values)/channels)*channels)
		for ch := 0; ch < channels; ch++ {
			r.resample(values, out, channels, ch)
		}
		return fromSamples(out, conf.Rate, channels, audio.Codec(), keepsFormat(audio)), nil
	}, nil
}

// ---- pad_or_trim

func buildPadOrTrim(params map[string]any) (operation, error) {
	conf := struct {
		// Seconds is the duration to produce; Samples the same as a number
		// of frames. One of the two.
		Seconds float64 `json:"seconds,omitempty"`
		Samples int     `json:"samples,omitempty"`
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	if conf.Seconds < 0 || conf.Samples < 0 || (conf.Seconds == 0) == (conf.Samples == 0) {
		return nil, errors.New("pad_or_trim requires seconds or samples")
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		audio, err := asAudio(value)
		if err != nil {
			return nil, err
		}
		frames := conf.Samples
		if frames == 0 {
			frames = int(math.Round(conf.Seconds * float64(audio.SampleRate())))
		}
		data, _ := audio.Bytes()
		frameBytes := audio.Channels() * ((audio.BitDepth() + 7) / 8)
		want := frames * frameBytes
		if len(data) == want {
			return audio, nil
		}
		// Silence is zero in every signed and float format.
		out := make([]byte, want)
		copy(out, data)
		if audio.BitDepth() == 8 && !audio.IsFloat() {
			for i := len(data); i < want; i++ {
				out[i] = 128
			}
		}
		if audio.IsFloat() {
			return payload.NewFloatPCM(out, audio.SampleRate(), audio.Channels(), audio.Codec()), nil
		}
		return payload.NewPCM(out, audio.SampleRate(), audio.BitDepth(), audio.Channels(), audio.Codec()), nil
	}, nil
}

// ---- vad

func buildVAD(params map[string]any) (operation, error) {
	conf := struct {
		// ThresholdDB is the level, in dB relative to full scale, above
		// which a frame counts as speech (default -40).
		ThresholdDB *float64 `json:"threshold_db,omitempty"`
		// MinSpeechMs is how much speech, in milliseconds, the audio must
		// hold to be passed on (default 200).
		MinSpeechMs *int `json:"min_speech_ms,omitempty"`
		// FrameMs is the length of the frames the level is measured on, in
		// milliseconds (default 20).
		FrameMs int `json:"frame_ms,omitempty"`
	}{}
	if err := decode(params, &conf); err != nil {
		return nil, err
	}
	threshold, minSpeech := -40.0, 200
	if conf.ThresholdDB != nil {
		threshold = *conf.ThresholdDB
	}
	if conf.MinSpeechMs != nil {
		minSpeech = *conf.MinSpeechMs
	}
	if conf.FrameMs == 0 {
		conf.FrameMs = 20
	}
	if threshold > 0 || minSpeech < 0 || conf.FrameMs < 1 {
		return nil, errors.New("vad requires threshold_db of at most 0, a non-negative min_speech_ms and a positive frame_ms")
	}
	// A frame is speech when its mean square exceeds the threshold's.
	power := math.Pow(10, threshold/10)
	return func(_ *call, value streams.Part) (streams.Part, error) {
		audio, err := asAudio(value)
		if err != nil {
			return nil, err
		}
		values, err := samples(audio)
		if err != nil {
			return nil, err
		}
		frame := audio.SampleRate() * conf.FrameMs / 1000 * audio.Channels()
		if frame < 1 {
			frame = audio.Channels()
		}
		speechFrames := 0
		for start := 0; start+frame <= len(values); start += frame {
			sum := 0.0
			for _, v := range values[start : start+frame] {
				sum += float64(v) * float64(v)
			}
			if sum/float64(frame) > power {
				speechFrames++
			}
		}
		if speechFrames*conf.FrameMs < minSpeech || speechFrames == 0 {
			return nil, errDrop
		}
		return audio, nil
	}, nil
}

// ---- wav

func buildWAV(params map[string]any) (operation, error) {
	if err := decode(params, &struct{}{}); err != nil {
		return nil, err
	}
	return func(_ *call, value streams.Part) (streams.Part, error) {
		audio, err := asAudio(value)
		if err != nil {
			return nil, err
		}
		data, _ := audio.Bytes()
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
		return payload.NewRaw(out, "audio/wav"), nil
	}, nil
}

// audioTensor turns audio into a tensor: FP32 samples from -1 to 1 (the
// default) or INT16 samples. One channel gives the shape [frames], several
// give [frames, channels].
func audioTensor(audio *payload.Audio, conf toTensorConf) (*payload.Tensor, error) {
	if conf.Layout != "" || conf.Order != "" || conf.Scale != nil || conf.Mean != nil || conf.Std != nil {
		return nil, errors.New("layout, order, scale, mean and std apply to images, not to audio")
	}
	if audio.Channels() < 1 {
		return nil, errors.New("the audio has no channels")
	}
	values, err := samples(audio)
	if err != nil {
		return nil, err
	}
	frames := len(values) / audio.Channels()
	values = values[:frames*audio.Channels()]
	shape := []int64{int64(frames)}
	if audio.Channels() > 1 {
		shape = append(shape, int64(audio.Channels()))
	}
	switch conf.DType {
	case "", "FP32":
		data := make([]byte, 0, 4*len(values))
		for _, v := range values {
			data = binary.LittleEndian.AppendUint32(data, math.Float32bits(v))
		}
		return payload.NewTensor(conf.Name, "FP32", shape, data)
	case "INT16":
		data := make([]byte, 0, 2*len(values))
		for _, v := range values {
			data = binary.LittleEndian.AppendUint16(data, uint16(toInt16(v)))
		}
		return payload.NewTensor(conf.Name, "INT16", shape, data)
	}
	return nil, fmt.Errorf("an audio tensor is FP32 or INT16, not %s", conf.DType)
}
