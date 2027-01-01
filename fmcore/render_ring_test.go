/*
* Copyright (c) 2026 MEGAAK SOFT (https://megaak.com)
* SPDX-License-Identifier: MIT
*
* Full license text is available in the LICENSE file at the root of this repository.
*/

package fmcore

import (
	"sync"
	"testing"
	"time"
)

// TestReadRingBufferStaysContiguous drives Read repeatedly - as oto's own
// mux goroutine would - while NoteOnRow fires concurrently from another
// goroutine, the way a game's own update loop would. It isn't checking
// exact waveform content (that's covered by the render-based tests, which
// this Read path defers to on every shortfall - see readFromRing): it's
// checking a conservation invariant that a lock-ordering mistake between
// backgroundRenderLoop and readFromRing's own fallback render would break -
// every byte either of them ever renders must end up either handed back
// through Read or still sitting in e.ring, never both (an overlap, which
// would double-step some notes' envelopes/phases) and never neither (a
// gap, lost audio). SampleClock()*bytesPerFrame is the total ever
// produced, so it must equal bytes returned via Read plus whatever's left
// in the ring once everything's quiesced.
func TestReadRingBufferStaysContiguous(t *testing.T) {
	e := NewEngineWithoutOutput(44100)
	e.RegisterVoice(1, testVoice())
	for partID := PartID(1); partID <= 4; partID++ {
		if err := e.SetPart(partID, 1, 1, 0); err != nil {
			t.Fatalf("SetPart failed: %v", err)
		}
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})

	wg.Add(1)
	go func() {
		defer wg.Done()
		note := uint8(60)
		for {
			select {
			case <-stop:
				return
			default:
			}
			for partID := PartID(1); partID <= 4; partID++ {
				if _, err := e.NoteOnRow(partID, note, 5, 100); err != nil {
					t.Errorf("NoteOnRow failed: %v", err)
				}
			}
			note++
			if note > 72 {
				note = 60
			}
			time.Sleep(time.Millisecond)
		}
	}()

	buf := make([]byte, bytesPerFrame*256)
	var totalRead int64
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		n, err := e.Read(buf)
		if err != nil {
			t.Fatalf("Read failed: %v", err)
		}
		if n != len(buf) {
			t.Fatalf("expected Read to fill the whole buffer, got %d of %d bytes", n, len(buf))
		}
		totalRead += int64(n)
	}

	close(stop)
	wg.Wait()
	if err := e.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	finalClock := e.SampleClock()
	e.ringMu.Lock()
	remaining := int64(len(e.ring))
	e.ringMu.Unlock()

	wantBytes := finalClock * bytesPerFrame
	gotBytes := totalRead + remaining
	if gotBytes != wantBytes {
		t.Fatalf("frame accounting mismatch: sample clock implies %d bytes produced, but totalRead(%d)+ring(%d)=%d bytes are accounted for - indicates a gap or overlap between backgroundRenderLoop and Read's own fallback render",
			wantBytes, totalRead, remaining, gotBytes)
	}
}

// TestCloseStopsBackgroundRenderPromptly ensures Close actually waits for
// backgroundRenderLoop to exit (not just signals it) and does so quickly,
// rather than hanging - the failure mode a stop-channel/done-channel
// mistake would produce.
func TestCloseStopsBackgroundRenderPromptly(t *testing.T) {
	e := NewEngineWithoutOutput(44100)
	e.RegisterVoice(1, testVoice())
	if err := e.SetPart(0, 1, 1, 0); err != nil {
		t.Fatalf("SetPart failed: %v", err)
	}
	if _, err := e.NoteOnRow(0, 69, 0, 100); err != nil {
		t.Fatalf("NoteOnRow failed: %v", err)
	}

	buf := make([]byte, bytesPerFrame*256)
	if _, err := e.Read(buf); err != nil {
		t.Fatalf("Read failed: %v", err)
	}

	done := make(chan error, 1)
	go func() { done <- e.Close() }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Close returned an error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return within 2s - backgroundRenderLoop likely failed to stop")
	}
}
