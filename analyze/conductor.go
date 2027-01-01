/*
* Copyright (c) 2026 MEGAAK SOFT (https://megaak.com)
* SPDX-License-Identifier: MIT
*
* Full license text is available in the LICENSE file at the root of this repository.
*/

package analyze

import (
	"fmt"
	"strings"

	"github.com/megaak-soft/go-fmml/common"
)

// parseConductorCommands tokenizes a [conductorPart] MML command string
// (CLAUDE.md's Phase 7 conductor part) into a tempo map, an optional time
// signature map (Phase 9), plus an optional loop jump point, all expressed
// in integer ticks - the same tempo-independent unit every other part's
// commands resolve into (see parsePartCommands's doc comment).
//
// Grammar: 'T' followed by a tempo value sets the tempo from this point in
// the timeline on; a bare "N/D" (e.g. "4/4") sets the time signature from
// this point on - purely informational, see common.TimeSignaturePoint's
// doc comment; 'R' followed by a note length advances the timeline without
// sounding anything (its only purpose is to position a following
// 'T'/'N/D'/'J'); 'J' marks the current position as the loop restart point
// (only the first occurrence counts - a later one is a minor error,
// reported as a warning and ignored). Unrecognized commands and invalid
// values are likewise minor errors: reported as warnings, the offending
// token is skipped, and scanning continues.
// readIntAvoidingSlashCollision reads a digit run exactly like readInt,
// except when that full run is immediately followed by '/': sectionize
// strips all whitespace from a [conductorPart] body before
// parseConductorCommands ever sees it, so "T120 4/4" (CLAUDE.md's own
// worked example) collapses into "T1204/4" with no separator left at all
// between T's tempo value and the following bare "N/D" time-signature
// command. In that situation the run's last digit almost certainly
// belongs to that next command's numerator, not to this value - so it's
// peeled back off (the minimal single digit, keeping as much of the
// original run as possible) and left for the next iteration to re-read as
// its own token. Used for every digit value this grammar reads (T's
// tempo, R's rest length, and a time signature's own numerator/
// denominator), so two such values can never collide with each other
// after whitespace-stripping.
func readIntAvoidingSlashCollision(runes []rune) (value int, consumed int, ok bool) {
	value, consumed, ok = readInt(runes)
	if ok && consumed > 1 && consumed < len(runes) && runes[consumed] == '/' {
		consumed--
		value, _, ok = readInt(runes[:consumed])
	}
	return value, consumed, ok
}

func parseConductorCommands(mml string) (tempoMap []common.TempoPoint, timeSignatureMap []common.TimeSignaturePoint, jumpTick int, hasJump bool, warnings []string) {
	cursor := 0
	runes := []rune(strings.ToUpper(mml))
	i := 0
	for i < len(runes) {
		c := runes[i]
		switch {
		case c == 'T':
			i++
			n, consumed, ok := readIntAvoidingSlashCollision(runes[i:])
			i += consumed
			if !ok {
				warnings = append(warnings, "conductor 'T' is missing a tempo value, ignoring")
				break
			}
			if n <= 0 {
				warnings = append(warnings, fmt.Sprintf("conductor 'T%d' is not a valid tempo, ignoring", n))
				break
			}
			tempoMap = append(tempoMap, common.TempoPoint{AtTick: cursor, BPM: float64(n)})

		case c >= '0' && c <= '9':
			numerator, consumed, ok := readIntAvoidingSlashCollision(runes[i:])
			i += consumed
			if !ok {
				warnings = append(warnings, "unexpected conductor digit, skipping")
				break
			}
			if i >= len(runes) || runes[i] != '/' {
				warnings = append(warnings, fmt.Sprintf("conductor '%d' is missing a following '/denominator' for a time signature, ignoring", numerator))
				break
			}
			i++ // consume '/'
			denominator, consumed2, ok := readIntAvoidingSlashCollision(runes[i:])
			i += consumed2
			if !ok {
				warnings = append(warnings, fmt.Sprintf("conductor '%d/' is missing a denominator for a time signature, ignoring", numerator))
				break
			}
			if numerator <= 0 || denominator <= 0 {
				warnings = append(warnings, fmt.Sprintf("conductor time signature %d/%d is not valid, ignoring", numerator, denominator))
				break
			}
			timeSignatureMap = append(timeSignatureMap, common.TimeSignaturePoint{AtTick: cursor, Numerator: numerator, Denominator: denominator})

		case c == 'R':
			i++
			// Inlines readLength's own digit-run-then-optional-dot grammar,
			// but via readIntAvoidingSlashCollision instead of readInt for
			// the digit run itself - see that function's doc comment for
			// why (the length value's own digits could otherwise collide
			// with an immediately-following whitespace-stripped "N/D" time
			// signature command).
			length, consumed, hasLen := readIntAvoidingSlashCollision(runes[i:])
			var dotted bool
			if hasLen && i+consumed < len(runes) && runes[i+consumed] == '.' {
				dotted = true
				consumed++
			}
			i += consumed
			if !hasLen {
				length, dotted = 4, false
			} else if !validNoteLengths[length] {
				warnings = append(warnings, fmt.Sprintf("conductor rest length %d is not valid, defaulting to 4", length))
				length, dotted = 4, false
			}
			ticks, err := common.NoteTypeTicks(noteTypeString(length, dotted))
			if err != nil {
				warnings = append(warnings, err.Error())
				break
			}
			cursor += ticks

		case c == 'J':
			i++
			if hasJump {
				warnings = append(warnings, "multiple 'J' jump points in [conductorPart], only the first is used")
				break
			}
			jumpTick = cursor
			hasJump = true

		default:
			warnings = append(warnings, fmt.Sprintf("unrecognized conductor command %q, skipping", string(c)))
			i++
		}
	}
	return tempoMap, timeSignatureMap, jumpTick, hasJump, warnings
}
