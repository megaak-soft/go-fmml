/*
* Copyright (c) 2026 MEGAAK SOFT (https://megaak.com)
* SPDX-License-Identifier: MIT
*
* Full license text is available in the LICENSE file at the root of this repository.
*/

package pcmcore

import "math"

type envStage int

const (
	stageAttack envStage = iota
	stageDecay1
	stageDecay2
	stageRelease
)

// envelope is the runtime state of a Long PCM voice's amplitude envelope
// generator. Its shape and math are identical to fmcore's operator envelope
// (see that package's envelope.go for the reasoning); duplicated here
// rather than shared to avoid an fmcore<->pcmcore import cycle.
type envelope struct {
	params EnvelopeParams
	stage  envStage
	level  float64

	// coefStage/coefValid/coef cache rateCoefficient's result for the
	// current stage - see fmcore's identical envelope.currentCoef for why
	// this matters (recomputing math.Pow/math.Exp every sample instead of
	// once per stage transition scales badly with polyphony).
	coefStage envStage
	coefValid bool
	coef      float64
}

func newEnvelope(params EnvelopeParams) envelope {
	return envelope{params: params, stage: stageAttack, level: 0}
}

// currentCoef mirrors fmcore's envelope.currentCoef.
func (e *envelope) currentCoef(sampleRate int) float64 {
	if e.coefValid && e.coefStage == e.stage {
		return e.coef
	}
	var rate uint8
	switch e.stage {
	case stageAttack:
		rate = e.params.AttackRate
	case stageDecay1:
		rate = e.params.Decay1Rate
	case stageDecay2:
		rate = e.params.Decay2Rate
	case stageRelease:
		rate = e.params.ReleaseRate
	}
	e.coef = rateCoefficient(rate, sampleRate)
	e.coefStage = e.stage
	e.coefValid = true
	return e.coef
}

func (e *envelope) noteOff() {
	e.stage = stageRelease
}

func (e *envelope) finished() bool {
	return e.stage == stageRelease && e.level <= silenceThreshold
}

const silenceThreshold = 0.0005

func (e *envelope) advance(sampleRate int) float64 {
	switch e.stage {
	case stageAttack:
		coef := e.currentCoef(sampleRate)
		e.level += (1 - e.level) * coef
		if e.params.AttackRate == 0 || e.level >= 1-silenceThreshold {
			e.level = 1
			e.stage = stageDecay1
		}
	case stageDecay1:
		target := clamp01(e.params.SustainLevel)
		coef := e.currentCoef(sampleRate)
		e.level -= (e.level - target) * coef
		if e.params.Decay1Rate == 0 || math.Abs(e.level-target) <= silenceThreshold {
			e.level = target
			e.stage = stageDecay2
		}
	case stageDecay2:
		coef := e.currentCoef(sampleRate)
		e.level -= e.level * coef
	case stageRelease:
		coef := e.currentCoef(sampleRate)
		e.level -= e.level * coef
		if e.level <= silenceThreshold {
			e.level = 0
		}
	}
	if e.level < 0 {
		e.level = 0
	} else if e.level > 1 {
		e.level = 1
	}
	return e.level
}

func rateCoefficient(rate uint8, sampleRate int) float64 {
	if rate == 0 {
		return 0
	}
	const minTau = 0.001
	const maxTau = 8.0
	t := float64(rate-1) / 30.0
	tau := maxTau * math.Pow(minTau/maxTau, t)
	return 1 - math.Exp(-1/(tau*float64(sampleRate)))
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
