/*
* Copyright (c) 2026 MEGAAK SOFT (https://megaak.com)
* SPDX-License-Identifier: MIT
*
* Full license text is available in the LICENSE file at the root of this repository.
*/

package fmcore

import (
	"testing"

	"github.com/megaak-soft/go-fmml/pcmcore"
)

// TestInspectionDisabledByDefault confirms Phase 9's introspection API
// (PartSnapshots/PCMPartSnapshots/GetVoice/GetPCMVoice) returns nothing
// until SetInspectionEnabled(true) is called, even once a voice/part/note
// exists to report on.
func TestInspectionDisabledByDefault(t *testing.T) {
	e := newTestEngine(44100)
	e.RegisterVoice(1, testVoice())
	if err := e.SetPart(0, 1, 1, 0); err != nil {
		t.Fatalf("SetPart failed: %v", err)
	}
	if _, err := e.NoteOnRow(0, 69, 0, 100); err != nil {
		t.Fatalf("NoteOnRow failed: %v", err)
	}

	if e.InspectionEnabled() {
		t.Fatalf("expected inspection to default to disabled")
	}
	if _, ok := e.PartSnapshots(); ok {
		t.Fatalf("expected PartSnapshots to report ok=false while disabled")
	}
	if _, ok := e.PCMPartSnapshots(); ok {
		t.Fatalf("expected PCMPartSnapshots to report ok=false while disabled")
	}
	if _, ok := e.GetVoice(1); ok {
		t.Fatalf("expected GetVoice to report ok=false while disabled, even for a registered voice")
	}
}

// TestPartSnapshotsReflectsLiveState confirms PartSnapshots, once enabled,
// reports a part's current voice/volume/pan/reverb send and its
// currently-sounding note(s).
func TestPartSnapshotsReflectsLiveState(t *testing.T) {
	e := newTestEngine(44100)
	e.SetInspectionEnabled(true)
	e.RegisterVoice(1, testVoice())
	if err := e.SetPart(0, 1, 0.5, 0.25); err != nil {
		t.Fatalf("SetPart failed: %v", err)
	}
	e.SetPartReverbSend(0, 0.3)
	if _, err := e.NoteOnRow(0, 69, 0, 100); err != nil {
		t.Fatalf("NoteOnRow failed: %v", err)
	}

	snapshots, ok := e.PartSnapshots()
	if !ok {
		t.Fatalf("expected PartSnapshots to report ok=true once enabled")
	}
	if len(snapshots) != 1 {
		t.Fatalf("expected 1 part snapshot, got %+v", snapshots)
	}
	snap := snapshots[0]
	if snap.PartID != 0 || snap.VoiceID != 1 || snap.Volume != 0.5 || snap.Pan != 0.25 || snap.ReverbSend != 0.3 {
		t.Fatalf("unexpected part fields: %+v", snap)
	}
	if len(snap.Notes) != 1 {
		t.Fatalf("expected 1 sounding note, got %+v", snap.Notes)
	}
	if n := snap.Notes[0]; n.NoteNumber != 69 || n.Velocity != 100 || n.Released {
		t.Fatalf("unexpected note snapshot: %+v", n)
	}
}

// TestGetVoiceReturnsRegisteredVoice confirms GetVoice, once enabled,
// round-trips exactly what RegisterVoice stored, and reports ok=false for
// an unregistered ID.
func TestGetVoiceReturnsRegisteredVoice(t *testing.T) {
	e := newTestEngine(44100)
	e.SetInspectionEnabled(true)
	want := testVoice()
	e.RegisterVoice(5, want)

	got, ok := e.GetVoice(5)
	if !ok {
		t.Fatalf("expected GetVoice(5) to report ok=true")
	}
	if got != want {
		t.Fatalf("expected GetVoice to return exactly what was registered, got %+v want %+v", got, want)
	}
	if _, ok := e.GetVoice(999); ok {
		t.Fatalf("expected GetVoice(999) to report ok=false for an unregistered ID")
	}
}

// TestPCMPartSnapshotsAndGetPCMVoice mirrors
// TestPartSnapshotsReflectsLiveState/TestGetVoiceReturnsRegisteredVoice
// for the PCM side.
func TestPCMPartSnapshotsAndGetPCMVoice(t *testing.T) {
	e := newTestEngine(44100)
	e.SetInspectionEnabled(true)

	voice := pcmcore.Voice{
		VoiceType: pcmcore.Long,
		Settings: []pcmcore.VoiceSetting{{
			Wave:     &pcmcore.WAVData{SampleRate: 44100, Samples: make([]float32, 44100)},
			BaseNote: 60,
			Envelope: pcmcore.EnvelopeParams{AttackRate: 31, Decay1Rate: 0, SustainLevel: 1, Decay2Rate: 0, ReleaseRate: 12},
		}},
	}
	e.RegisterPCMVoice(2, voice)
	if err := e.SetPCMPart('A', 2, 0.6, -0.5); err != nil {
		t.Fatalf("SetPCMPart failed: %v", err)
	}
	e.SetPCMPartReverbSend('A', 0.4)
	if err := e.ScheduleNoteOnPCMLong(e.SampleClock(), 'A', "C4", "NOTE4", 100, 90); err != nil {
		t.Fatalf("ScheduleNoteOnPCMLong failed: %v", err)
	}
	buf := make([]byte, bytesPerFrame)
	if _, err := e.render(buf); err != nil {
		t.Fatalf("render failed: %v", err)
	}

	gotVoice, ok := e.GetPCMVoice(2)
	if !ok {
		t.Fatalf("expected GetPCMVoice(2) to report ok=true")
	}
	if gotVoice.VoiceType != pcmcore.Long {
		t.Fatalf("expected the registered Long voice back, got %+v", gotVoice)
	}

	snapshots, ok := e.PCMPartSnapshots()
	if !ok {
		t.Fatalf("expected PCMPartSnapshots to report ok=true once enabled")
	}
	if len(snapshots) != 1 {
		t.Fatalf("expected 1 PCM part snapshot, got %+v", snapshots)
	}
	snap := snapshots[0]
	if snap.PartID != 'A' || snap.VoiceID != 2 || snap.Volume != 0.6 || snap.Pan != -0.5 || snap.ReverbSend != 0.4 {
		t.Fatalf("unexpected PCM part fields: %+v", snap)
	}
	if len(snap.Notes) != 1 || snap.Notes[0].NoteNumber != 60 {
		t.Fatalf("expected one sounding note at C4 (60), got %+v", snap.Notes)
	}
}

// TestReverbInfoReportsSetReverbArguments confirms ReverbInfo isn't gated
// by SetInspectionEnabled (see its own doc comment) and reports back
// exactly what SetReverb was last called with.
func TestReverbInfoReportsSetReverbArguments(t *testing.T) {
	e := newTestEngine(44100)
	// Deliberately left disabled, to confirm ReverbInfo works regardless.

	e.SetReverb(true, "simple", 1.5, 0.6)
	enabled, kind, timeSeconds, level := e.ReverbInfo()
	if !enabled || kind != "simple" || timeSeconds != 1.5 || level != 0.6 {
		t.Fatalf("expected {true,simple,1.5,0.6}, got {%v,%v,%v,%v}", enabled, kind, timeSeconds, level)
	}

	e.SetReverb(false, "normal", 2.0, 0.6)
	enabled, _, _, _ = e.ReverbInfo()
	if enabled {
		t.Fatalf("expected ReverbInfo to reflect the most recent SetReverb(false, ...) call")
	}
}
