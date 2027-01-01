/*
* Copyright (c) 2026 MEGAAK SOFT (https://megaak.com)
* SPDX-License-Identifier: MIT
*
* Full license text is available in the LICENSE file at the root of this repository.
*/

package fmcore

import "github.com/megaak-soft/go-fmml/pcmcore"

// PartSnapshot is one FM part's current, read-only playback state (Phase
// 9's external-tool telemetry API): its voice assignment, volume/pan/
// reverb send, and whatever notes are currently sounding on it - meant for
// building an external tool on top of a running Engine (a piano-roll/
// mixer display, a live FM-parameter editor) without go-fmml itself
// knowing anything about that tool's existence. See SetInspectionEnabled.
type PartSnapshot struct {
	PartID     PartID
	VoiceID    VoiceID
	Volume     float64
	Pan        float64
	ReverbSend float64
	Notes      []NoteSnapshot
}

// NoteSnapshot is one currently-sounding note within a PartSnapshot.
type NoteSnapshot struct {
	NoteNumber uint8
	Velocity   uint8
	Released   bool // already in its envelope release stage
}

// SetInspectionEnabled turns Phase 9's external-tool introspection API
// (PartSnapshots/PCMPartSnapshots/GetVoice/GetPCMVoice) on or off - off
// (the default) until called, so a normal game embedding that never calls
// this pays nothing extra for it. Does not affect RegisterVoice/SetPart/
// NoteOn/etc, which remain always available regardless - this only gates
// the read-back surface Phase 9 adds on top of them.
//
// PartSnapshots/PCMPartSnapshots do no background capture or throttling of
// their own: each call is just a cheap copy of whatever render already
// has live, taken on demand under mu. Deciding how often to poll (CLAUDE.md
// asks for "CPU負荷がかかり過ぎない程度の頻度粒度" - a frequency coarse
// enough not to cost much) is accordingly the caller's responsibility, not
// something enforced here.
func (e *Engine) SetInspectionEnabled(enabled bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.inspectionEnabled = enabled
}

// InspectionEnabled reports whether SetInspectionEnabled's introspection
// API is currently turned on.
func (e *Engine) InspectionEnabled() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.inspectionEnabled
}

// PartSnapshots returns a read-only snapshot of every configured FM
// part's current state (see PartSnapshot's doc comment), or ok=false if
// SetInspectionEnabled hasn't been called with true.
func (e *Engine) PartSnapshots() (snapshots []PartSnapshot, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.inspectionEnabled {
		return nil, false
	}
	out := make([]PartSnapshot, 0, len(e.parts))
	for id, p := range e.parts {
		snap := PartSnapshot{
			PartID:     id,
			VoiceID:    p.voiceID,
			Volume:     p.volume,
			Pan:        p.pan,
			ReverbSend: p.reverbSend,
		}
		for _, n := range p.notes {
			snap.Notes = append(snap.Notes, NoteSnapshot{
				NoteNumber: n.noteNumber,
				Velocity:   n.velocity,
				Released:   n.released,
			})
		}
		out = append(out, snap)
	}
	return out, true
}

// PCMPartSnapshots is PartSnapshots for PCM parts instead of FM ones - see
// pcmcore.PartSnapshot's doc comment for its shape. Same
// SetInspectionEnabled gate as PartSnapshots (a single toggle covers both
// FM and PCM, see CLAUDE.md's Phase 9 spec).
func (e *Engine) PCMPartSnapshots() (snapshots []pcmcore.PartSnapshot, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.inspectionEnabled {
		return nil, false
	}
	return e.pcm.PartSnapshots(), true
}

// GetVoice returns the FM voice currently registered under id (see
// RegisterVoice), or ok=false if either id isn't registered or
// SetInspectionEnabled hasn't been called with true. Reading a voice this
// way never affects anything already sounding: a runningNote keeps its
// own copy of the operator parameters it was triggered with, so editing
// the registered voice (via RegisterVoice) and reading it back here only
// ever reflects what the *next* NoteOn on that voice ID will sound like.
func (e *Engine) GetVoice(id VoiceID) (voice Voice, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.inspectionEnabled {
		return Voice{}, false
	}
	voice, ok = e.voices[id]
	return voice, ok
}

// GetPCMVoice is GetVoice for a PCM voice instead of an FM one - see
// pcmcore.Voice. Same SetInspectionEnabled gate and same "next trigger
// only" caveat as GetVoice.
func (e *Engine) GetPCMVoice(id pcmcore.VoiceID) (voice pcmcore.Voice, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.inspectionEnabled {
		return pcmcore.Voice{}, false
	}
	return e.pcm.GetVoice(id)
}
