// SPDX-FileCopyrightText: © 2026 DSLab - Fondazione Bruno Kessler
//
// SPDX-License-Identifier: Apache-2.0

package media

import (
	"math"
	"sync"
)

// resampler changes the sample rate of a signal by a ratio of two integers
// with a polyphase filter: the signal is, in effect, upsampled by up,
// low-pass filtered with a Kaiser-windowed sinc, and downsampled by down,
// without ever computing the samples that are thrown away.
//
// The filter is the one scipy.signal.resample_poly uses by default (a Kaiser
// window with beta 5 spanning 10 periods of the lower of the two rates on
// each side), and like it the result is not delayed: output sample m is the
// signal at time m*down/up. The signal is taken as zero before its first and
// after its last sample.
type resampler struct {
	up, down int
	// taps is the filter at the upsampled rate, centred on index half.
	taps []float64
	half int
}

// maxCachedResamplers bounds the number of resamplers kept: a graph uses a
// few pairs of rates, but the input rate comes from the stream.
const maxCachedResamplers = 64

// resamplers holds the resamplers built so far, by ratio ([2]int{up, down}).
// A resampler is read-only once built, so one serves every event and node
// with the same ratio: its filter is computed once, not for every event.
var resamplers = struct {
	sync.Mutex
	byRatio map[[2]int]*resampler
}{byRatio: map[[2]int]*resampler{}}

// resamplerFor returns the resampler from a rate to another, from the cache
// when there is one for the ratio.
func resamplerFor(from, to int) *resampler {
	g := gcd(from, to)
	key := [2]int{to / g, from / g}
	resamplers.Lock()
	r, ok := resamplers.byRatio[key]
	resamplers.Unlock()
	if ok {
		return r
	}
	r = newResampler(from, to)
	resamplers.Lock()
	if len(resamplers.byRatio) < maxCachedResamplers {
		resamplers.byRatio[key] = r
	}
	resamplers.Unlock()
	return r
}

// newResampler returns a resampler from a rate to another.
func newResampler(from, to int) *resampler {
	g := gcd(from, to)
	up, down := to/g, from/g
	longest := max(up, down)
	half := 10 * longest
	taps := make([]float64, 2*half+1)
	// A low-pass at the lower of the two Nyquist frequencies: sinc with
	// cutoff 1/longest of the upsampled Nyquist, windowed and normalised to
	// a gain of 1, then multiplied by up to make up for the zeros that
	// upsampling inserts.
	cutoff := 1.0 / float64(longest)
	const beta = 5.0
	sum := 0.0
	for i := range taps {
		n := float64(i - half)
		w := bessel0(beta*math.Sqrt(1-(n/float64(half))*(n/float64(half)))) / bessel0(beta)
		taps[i] = cutoff * sinc(cutoff*n) * w
		sum += taps[i]
	}
	for i := range taps {
		taps[i] *= float64(up) / sum
	}
	return &resampler{up: up, down: down, taps: taps, half: half}
}

// length returns the number of output samples for n input samples.
func (r *resampler) length(n int) int {
	return (n*r.up + r.down - 1) / r.down
}

// resample filters one channel of interleaved samples: in holds frames of
// channels samples, and channel ch of it is written to the same channel of
// out, which holds length(frames) frames.
func (r *resampler) resample(in, out []float32, channels, ch int) {
	frames := len(in) / channels
	outFrames := len(out) / channels
	for m := 0; m < outFrames; m++ {
		// Output m sits at position m*down of the upsampled signal; input k
		// sits at k*up. Input k contributes with tap (m*down - k*up + half).
		centre := m * r.down
		kMin := (centre - r.half + r.up - 1) / r.up
		if centre-r.half < 0 {
			kMin = 0
		}
		kMax := min((centre+r.half)/r.up, frames-1)
		acc := 0.0
		for k := kMin; k <= kMax; k++ {
			acc += r.taps[centre-k*r.up+r.half] * float64(in[k*channels+ch])
		}
		out[m*channels+ch] = float32(acc)
	}
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// sinc is sin(pi x) / (pi x).
func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	return math.Sin(math.Pi*x) / (math.Pi * x)
}

// bessel0 is the modified Bessel function of the first kind of order zero,
// by its power series.
func bessel0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1; k < 60; k++ {
		term *= (x / (2 * float64(k))) * (x / (2 * float64(k)))
		sum += term
		if term < 1e-18*sum {
			break
		}
	}
	return sum
}
