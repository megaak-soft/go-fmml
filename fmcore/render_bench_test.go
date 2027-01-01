/*
* Copyright (c) 2026 MEGAAK SOFT (https://megaak.com)
* SPDX-License-Identifier: MIT
*
* Full license text is available in the LICENSE file at the root of this repository.
*/

package fmcore

import "testing"

// BenchmarkRenderDensePolyphony renders one second of audio across all 16
// FM parts, each at its 8-note polyphony cap, to measure render()'s
// per-sample cost under a worst-case simultaneous note count - the scenario
// where the per-sample math.Pow/math.Exp waste fixed in operator.go/
// envelope.go would show up most.
func BenchmarkRenderDensePolyphony(b *testing.B) {
	const sampleRate = 44100
	e := newTestEngine(sampleRate)
	e.RegisterVoice(1, testVoice())

	for partID := PartID(1); partID <= 16; partID++ {
		if err := e.SetPart(partID, 1, 1, 0); err != nil {
			b.Fatal(err)
		}
		for note := uint8(60); note < 68; note++ { // 8 notes = polyphony cap
			if _, err := e.NoteOnRow(partID, note, 0, 100); err != nil {
				b.Fatal(err)
			}
		}
	}

	buf := make([]byte, sampleRate*bytesPerFrame) // 1 second of audio per Read

	for b.Loop() {
		if _, err := e.render(buf); err != nil {
			b.Fatal(err)
		}
	}
}
