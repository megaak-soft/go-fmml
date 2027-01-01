/*
* Copyright (c) 2026 MEGAAK SOFT (https://megaak.com)
* SPDX-License-Identifier: MIT
*
* Full license text is available in the LICENSE file at the root of this repository.
*/

package pcmcore

// PartSnapshot is one PCM part's current, read-only playback state (Phase
// 9's external-tool telemetry API): its voice assignment, volume/pan/
// reverb send, and whatever notes are currently sounding on it. See
// fmcore.Engine.PCMPartSnapshots - the only public entry point for this an
// embedding game's external-tool surface should use, gated by that
// Engine's own inspection toggle. PartSnapshots itself has no such gate:
// it's always available as the cheap building block that method forwards
// to, since it does nothing but copy already-live state - no background
// capture of its own to turn on or off.
type PartSnapshot struct {
	PartID     PartID
	VoiceID    VoiceID
	VoiceType  VoiceType
	Volume     float64
	Pan        float64
	ReverbSend float64
	Notes      []NoteSnapshot
}

// NoteSnapshot is one currently-sounding note within a PartSnapshot.
// Velocity isn't included: a PCM note bakes its velocity into a fixed
// per-note gain at trigger time (see runningNote's gain field) rather than
// keeping it around as its own value.
type NoteSnapshot struct {
	NoteNumber uint8
	Released   bool
}

// PartSnapshots returns a snapshot of every configured PCM part's current
// state - see PartSnapshot's doc comment. Must be called with the owning
// fmcore.Engine's mu held, same as every other pcmcore.Engine method (see
// this package's doc comment on why pcmcore.Engine has no lock of its
// own).
func (e *Engine) PartSnapshots() []PartSnapshot {
	out := make([]PartSnapshot, 0, len(e.parts))
	for id, p := range e.parts {
		snap := PartSnapshot{
			PartID:     id,
			VoiceID:    p.voiceID,
			VoiceType:  p.voiceType,
			Volume:     p.volume,
			Pan:        p.pan,
			ReverbSend: p.reverbSend,
		}
		for _, n := range p.notes {
			snap.Notes = append(snap.Notes, NoteSnapshot{NoteNumber: n.triggerNote, Released: n.released})
		}
		out = append(out, snap)
	}
	return out
}

// GetVoice returns the voice currently registered under id, if any - see
// Engine.RegisterVoice. Same locking requirement as PartSnapshots; see
// fmcore.Engine.GetPCMVoice for the gated public entry point.
func (e *Engine) GetVoice(id VoiceID) (Voice, bool) {
	v, ok := e.voices[id]
	return v, ok
}
