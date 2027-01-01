/*
* Copyright (c) 2026 MEGAAK SOFT (https://megaak.com)
* SPDX-License-Identifier: MIT
*
* Full license text is available in the LICENSE file at the root of this repository.
*/

package fmcore

// volumeRamp is the shared smooth-glide state machine behind both of
// Engine's two volume channels (Phase 9): masterRamp, the engine-wide
// persistent master volume, and sequenceRamp, the currently loaded
// sequence's own relative volume - render multiplies both together each
// sample (see render's final mix). Phase 7 had only one such channel; this
// type is what let it split into two without duplicating the glide math.
type volumeRamp struct {
	// current is the instantaneous, possibly-mid-glide value actually
	// applied each sample (see advance); target is the authoritative value
	// it's headed toward.
	current float64
	target  float64

	active     bool
	from       float64
	fromSample int64
	toSample   int64
}

func newVolumeRamp(initial float64) volumeRamp {
	return volumeRamp{current: initial, target: initial}
}

// set jumps straight to target, cancelling any in-progress glide.
func (r *volumeRamp) set(target float64) {
	r.current = target
	r.target = target
	r.active = false
}

// setSmooth glides to target over rampSeconds starting from whatever r's
// value actually is right now - including mid-glide - so back-to-back
// calls never produce a discontinuity. rampSeconds <= 0 behaves exactly
// like set.
func (r *volumeRamp) setSmooth(target float64, rampSeconds float64, nowSample int64, sampleRate int) {
	r.target = target
	if rampSeconds <= 0 {
		r.current = target
		r.active = false
		return
	}
	r.from = r.current
	r.fromSample = nowSample
	r.toSample = nowSample + int64(rampSeconds*float64(sampleRate))
	r.active = r.toSample > r.fromSample
	if !r.active {
		r.current = target
	}
}

// advance steps r one sample along its active glide (if any), called once
// per sample from render before that sample is mixed.
func (r *volumeRamp) advance(sampleClock int64) {
	if !r.active {
		return
	}
	if sampleClock >= r.toSample {
		r.current = r.target
		r.active = false
		return
	}
	t := float64(sampleClock-r.fromSample) / float64(r.toSample-r.fromSample)
	r.current = r.from + (r.target-r.from)*t
}
