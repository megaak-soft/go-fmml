/*
* Copyright (c) 2026 MEGAAK SOFT (https://megaak.com)
* SPDX-License-Identifier: MIT
*
* Full license text is available in the LICENSE file at the root of this repository.
*/

package fmcore

import (
	"encoding/binary"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/ebitengine/oto/v3"

	"github.com/megaak-soft/go-fmml/pcmcore"
	"github.com/megaak-soft/go-fmml/reverb"
)

const bytesPerFrame = 8 // stereo, 32-bit float samples

// renderAheadChunkFrames is how many frames backgroundRenderLoop synthesizes
// per step (~11.6ms @44100Hz). Read's caller dictates nothing about how much
// synthesis happens in one go anymore - without this, a caller that pulls in
// large chunks (oto's own internal mux, in particular, pulls roughly half a
// second at a time) would force render to do that much work in a single
// e.mu-holding burst. On slower/older CPUs that burst can take long enough
// to miss its real-time deadline outright (audible dropouts), and even when
// it doesn't, briefly pegging a CPU core for that long competes with a host
// game's own update/render loop for CPU time on a low-core machine. Keeping
// each step this small bounds e.mu's (and ringMu's) hold time to a few
// milliseconds of work no matter how it's being pulled.
const renderAheadChunkFrames = 512

// renderAheadBufferFrames is the look-ahead ring buffer's fixed capacity
// (~185ms @44100Hz): how far past Read's caller backgroundRenderLoop is
// allowed to render ahead. Large enough to comfortably absorb jitter between
// render steps without running dry; small enough not to add much latency on
// top of whatever buffering the host audio backend already applies on its
// own (see NewEngineWithBufferSize's doc comment on that separate, larger
// latency knob).
const renderAheadBufferFrames = 8192

// renderAheadPollInterval is how often backgroundRenderLoop rechecks the
// ring for room once it's found the buffer full. Not audio-critical - it
// only paces a background producer, never fires a note itself.
const renderAheadPollInterval = 2 * time.Millisecond

// Engine is the FM synthesis core: a bank of registered voices, a set of
// multi-timbral parts, and the currently sounding notes across them. All
// exported methods are safe to call concurrently with audio rendering;
// NoteOn in particular only sets up note state and returns immediately, the
// actual synthesis happens continuously on oto's playback goroutine.
type Engine struct {
	mu         sync.Mutex
	sampleRate int
	voices     map[VoiceID]Voice
	parts      map[PartID]*part

	sampleClock int64
	nextNoteID  uint64

	// masterRamp is the engine-wide, persistent master volume (Phase 9):
	// survives across Play calls, independent of whatever sequence is
	// loaded - go-fmml/player's Play/Pause/Resume/Stop/Fade* methods never
	// touch it. sequenceRamp is the currently loaded sequence's own
	// relative volume (its [global] volume), reset to that value each time
	// a new sequence starts playing (see go-fmml/player's newPlayback) and
	// what those Play/Pause/Resume/Stop/Fade* methods glide instead. render
	// multiplies both together each sample (see render's final mix) - see
	// volumeRamp's doc comment for the glide mechanics both share.
	masterRamp   volumeRamp
	sequenceRamp volumeRamp

	// reverb is the master reverb send/return effect (Phase 4): every FM
	// part's/PCM part's/PCM oneShot note's own reverb send (see part.go's
	// reverbSend, pcmcore's identical fields) feeds a shared send bus,
	// processed once per sample here and mixed back into the dry output
	// scaled by reverbLevel. Inert (Process returns silence) until
	// SetReverb configures it. See go-fmml/reverb's doc comment for why
	// this single shared instance - rather than one per part - is what
	// CLAUDE.md's Phase 4 spec means by "1個だけ" master reverb.
	reverb      *reverb.Processor
	reverbLevel float64 // [0,1]; see SetReverb

	// reverbEnabled/reverbKind/reverbTimeSeconds mirror SetReverb's own
	// arguments verbatim (Phase 9), purely so ReverbInfo can report back
	// what SetReverb was last called with - e.reverb/reverbLevel above
	// already drive the actual effect; these add nothing to render's own
	// per-sample work.
	reverbEnabled     bool
	reverbKind        string
	reverbTimeSeconds float64

	scheduled    []scheduledAction
	nextSchedSeq uint64

	// pcm mixes PCM sample playback (go-fmml/pcmcore, Phase 3) into the
	// same render loop and sample clock as the FM synthesis above, so the
	// two never drift apart. Every access goes through this Engine's mu,
	// same as parts/scheduled above; see pcmcore.Engine's doc comment.
	pcm *pcmcore.Engine

	ctx    *oto.Context
	player *oto.Player

	// ringMu/ring/renderStop/renderDone implement Read's look-ahead ring
	// buffer (see renderAheadChunkFrames's doc comment for why this exists):
	// backgroundRenderLoop continuously renders small steps into ring, and
	// Read drains it instead of calling render itself for however much its
	// caller asked for in one go. Lazily started by the first Read call
	// (ensureBackgroundRenderStarted) - an Engine whose caller only ever
	// calls render directly (every existing test; see newTestEngine) never
	// starts it at all. Guarded by ringMu rather than mu: deliberately a
	// separate lock from the one render/NoteOn/etc. use, so this package's
	// normal (non-audio-thread) callers are never blocked behind it.
	ringMu     sync.Mutex
	ring       []byte
	renderStop chan struct{}
	renderDone chan struct{}

	// inspectionEnabled gates Phase 9's external-tool introspection API
	// (PartSnapshots/PCMPartSnapshots/GetVoice/GetPCMVoice, see inspect.go)
	// - off by default, so a normal game embedding that never calls
	// SetInspectionEnabled pays nothing extra for it.
	inspectionEnabled bool
}

// NewEngine initializes the FM core and starts asynchronous audio output by
// creating its own oto.Context. sampleRate of 0 defaults to 44100Hz.
//
// oto (and, since it's built on top of oto, Ebitengine's own
// github.com/hajimehoshi/ebiten/v2/audio package) can only have one
// oto.Context created per OS process - a second call anywhere in the
// process fails with "oto: context is already created". If your program
// already owns an audio context of its own (an ebiten/v2/audio.Context, or
// your own oto.Context), don't call NewEngine: call
// NewEngineWithoutOutput instead and feed the returned Engine (which
// implements io.Reader, streaming the same interleaved stereo float32LE
// samples oto expects) into that context's own player - see
// NewEngineWithoutOutput's doc comment for the exact call.
func NewEngine(sampleRate int) (*Engine, error) {
	return newEngineWithOutput(sampleRate, 0)
}

// NewEngineWithBufferSize is NewEngine, but lets the caller override the
// output device's buffer size instead of leaving it at the driver's
// default. On some setups (Windows/WASAPI in particular) the default
// buffer adds a consistent latency of a few hundred milliseconds between
// scheduling a note/sample and actually hearing it; passing a smaller
// duration (e.g. 20*time.Millisecond) trades some buffer-underrun margin
// for lower latency. bufferSize <= 0 behaves exactly like NewEngine (driver
// default) - see oto.NewContextOptions.BufferSize for the exact semantics
// and its own latency/glitch trade-off warning.
//
// If instead you're feeding an Engine from NewEngineWithoutOutput into a
// host-owned oto.Context or Ebitengine audio.Context, this function doesn't
// apply - call SetBufferSize on the player you create there instead (both
// oto.Player and Ebitengine's audio.Player implement it).
func NewEngineWithBufferSize(sampleRate int, bufferSize time.Duration) (*Engine, error) {
	return newEngineWithOutput(sampleRate, bufferSize)
}

func newEngineWithOutput(sampleRate int, bufferSize time.Duration) (*Engine, error) {
	e := NewEngineWithoutOutput(sampleRate)

	ctx, ready, err := oto.NewContext(&oto.NewContextOptions{
		SampleRate:   e.sampleRate,
		ChannelCount: 2,
		Format:       oto.FormatFloat32LE,
		BufferSize:   bufferSize,
	})
	if err != nil {
		return nil, fmt.Errorf("fmcore: failed to initialize audio output: %w", err)
	}
	<-ready

	e.ctx = ctx
	e.player = ctx.NewPlayer(e)
	e.player.Play()
	return e, nil
}

// NewEngineWithoutOutput builds the FM+PCM synthesis core without opening
// any audio output device itself, for embedding into a program that
// already owns an audio context (see NewEngine's doc comment for why that
// matters). sampleRate of 0 defaults to 44100Hz. Since no device is
// opened, this cannot fail.
//
// The returned Engine implements io.Reader, producing the same
// interleaved stereo float32LE PCM stream NewEngine's own internal oto
// player would - feed it directly into whatever owns your process's one
// audio context:
//
//	// Your own oto.Context:
//	player := ctx.NewPlayer(engine)
//
//	// Ebitengine's github.com/hajimehoshi/ebiten/v2/audio.Context (its
//	// sampleRate must match the one passed here):
//	player, err := audioContext.NewPlayerF32(engine)
//
// Either way, call the resulting player's Play method yourself; Engine has
// nothing more to do with starting or owning playback once handed off like
// this - except for Close, which you should still call when you're done
// with the Engine even though there's no device to close here: the first
// Read call lazily starts a small background goroutine (see
// renderAheadChunkFrames's doc comment), and Close is what stops it.
// Closing the player/context you created it for remains your own
// responsibility.
func NewEngineWithoutOutput(sampleRate int) *Engine {
	if sampleRate <= 0 {
		sampleRate = 44100
	}
	return &Engine{
		sampleRate:   sampleRate,
		voices:       make(map[VoiceID]Voice),
		parts:        make(map[PartID]*part),
		pcm:          pcmcore.NewEngine(sampleRate),
		masterRamp:   newVolumeRamp(defaultMasterVolume),
		sequenceRamp: newVolumeRamp(1),
		reverb:       reverb.New(sampleRate),
	}
}

// defaultMasterVolume is the engine-wide master volume (see SetMasterVolume)
// a freshly-created Engine starts at, before anything calls SetMasterVolume
// itself: CLAUDE.md's Phase 9 default of 100 on the [global]-volume-style
// 0-127 scale.
const defaultMasterVolume = 100.0 / 127.0

// Read implements io.Reader, filling buf with interleaved stereo
// float32LE samples - see NewEngineWithoutOutput for feeding this into an
// audio context/player your own program already owns. It's the exact same
// audio NewEngine's own internal oto player pulls, just drained from a
// small internal look-ahead ring buffer instead of rendered fresh on every
// call - see renderAheadChunkFrames's doc comment for why.
func (e *Engine) Read(buf []byte) (int, error) {
	e.ensureBackgroundRenderStarted()
	return e.readFromRing(buf)
}

// ensureBackgroundRenderStarted lazily starts backgroundRenderLoop on the
// first Read call, so an Engine that's only ever driven directly via
// render (every existing test; see newTestEngine) never pays for the
// goroutine/ring buffer at all.
func (e *Engine) ensureBackgroundRenderStarted() {
	e.ringMu.Lock()
	defer e.ringMu.Unlock()
	if e.renderStop != nil {
		return
	}
	e.ring = make([]byte, 0, renderAheadBufferFrames*bytesPerFrame)
	e.renderStop = make(chan struct{})
	e.renderDone = make(chan struct{})
	go e.backgroundRenderLoop(e.renderStop, e.renderDone)
}

// backgroundRenderLoop is Read's actual producer: it keeps e.ring topped up
// with small (renderAheadChunkFrames), freshly-rendered steps, stopping
// when stop is closed. Each step holds ringMu - and, inside render, mu -
// only for that small step's worth of work, never for however much a
// caller's single Read happens to ask for (see renderAheadChunkFrames's
// doc comment). Holding ringMu across the render call itself (rather than
// releasing it first) is what keeps this from ever racing with
// readFromRing's own fallback render call below over which sample comes
// next.
func (e *Engine) backgroundRenderLoop(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	chunk := make([]byte, renderAheadChunkFrames*bytesPerFrame)
	capBytes := renderAheadBufferFrames * bytesPerFrame
	for {
		select {
		case <-stop:
			return
		default:
		}

		e.ringMu.Lock()
		if len(e.ring)+len(chunk) > capBytes {
			e.ringMu.Unlock()
			select {
			case <-stop:
				return
			case <-time.After(renderAheadPollInterval):
			}
			continue
		}
		n, _ := e.render(chunk)
		e.ring = append(e.ring, chunk[:n]...)
		e.ringMu.Unlock()
	}
}

// readFromRing implements Read: it drains whatever's already been rendered
// ahead into e.ring, and only falls back to rendering directly (still
// under ringMu, so it can never race with backgroundRenderLoop over
// ordering) for a shortfall - which only ever happens right at startup,
// before the background goroutine has caught up, or if it's fallen behind
// on exceptionally slow hardware. Either way, Read's caller always gets
// len(buf) bytes back, exactly like before this ring buffer existed.
func (e *Engine) readFromRing(buf []byte) (int, error) {
	e.ringMu.Lock()
	defer e.ringMu.Unlock()

	n := copy(buf, e.ring)
	e.ring = e.ring[:copy(e.ring, e.ring[n:])]

	if n < len(buf) {
		m, err := e.render(buf[n:])
		if err != nil {
			return n, err
		}
		n += m
	}
	return n, nil
}

// stopBackgroundRender stops backgroundRenderLoop and waits for it to exit,
// if Read ever started it in the first place - a no-op otherwise, so
// calling Close on an Engine whose Read was never called (every existing
// test; an Engine embedded via NewEngineWithoutOutput whose caller happens
// not to use Read) stays exactly as cheap as before. Clearing
// renderStop/renderDone back to nil (rather than leaving the now-closed
// channel in place) makes this safe to call more than once - e.g. two
// concurrent Close calls - without double-closing stop.
func (e *Engine) stopBackgroundRender() {
	e.ringMu.Lock()
	stop, done := e.renderStop, e.renderDone
	e.renderStop, e.renderDone = nil, nil
	e.ringMu.Unlock()
	if stop == nil {
		return
	}
	close(stop)
	<-done
}

// Close stops go-fmml's own internal background rendering goroutine (see
// renderAheadChunkFrames's doc comment), if Read ever started one, and -
// for an Engine built with NewEngine/NewEngineWithBufferSize - also stops
// audio playback and releases the output player it opened. Call this even
// on an Engine built with NewEngineWithoutOutput (see that function's doc
// comment): there's no device for it to close there, but it's still what
// stops the background goroutine from outliving the Engine.
func (e *Engine) Close() error {
	e.stopBackgroundRender()
	if e.player == nil {
		return nil
	}
	return e.player.Close()
}

// RegisterVoice stores a voice (音色) definition in the voice bank under id,
// overwriting any existing voice with the same id.
func (e *Engine) RegisterVoice(id VoiceID, voice Voice) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.voices[id] = voice
}

// SetPart assigns a registered voice to a sounding part, with volume in
// [0,1] and pan in [-1,1] (-1 = full left, 0 = center, 1 = full right) -
// a continuous scale, not just those three points: it's the normalized
// form of CLAUDE.md's -16..16 MML pan scale (see analyze's normalizePan16
// and its 'P' command), so e.g. an MML pan of 7 arrives here as roughly
// 0.44, a position slightly right of center, and panGains renders it that
// way rather than snapping to hard left/center/right.
func (e *Engine) SetPart(id PartID, voice VoiceID, volume, pan float64) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.voices[voice]; !ok {
		return fmt.Errorf("fmcore: voice %d is not registered", voice)
	}
	p, ok := e.parts[id]
	if !ok {
		p = &part{}
		e.parts[id] = p
	}
	p.voiceID = voice
	p.volume = clamp01(volume)
	p.pan = clampPan(pan)
	return nil
}

// SetMasterVolume sets the engine's own persistent master volume in [0,1]
// (Phase 9): multiplied together with SetSequenceVolume's value (see
// render's final mix), on top of each part's own volume. Survives across
// Play calls - unlike SetSequenceVolume, go-fmml/player's Play/Pause/
// Resume/Stop/Fade* methods never touch this. Defaults to
// defaultMasterVolume (CLAUDE.md's Phase 9 default of 100/127) until
// called.
func (e *Engine) SetMasterVolume(volume float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.masterRamp.set(clamp01(volume))
}

// SetMasterVolumeSmooth is SetMasterVolume, but glides there linearly over
// rampSeconds instead of jumping instantly, starting from whatever the
// output volume actually is right now - including mid-glide - so
// back-to-back calls never produce a discontinuity. rampSeconds <= 0
// behaves exactly like SetMasterVolume.
func (e *Engine) SetMasterVolumeSmooth(target float64, rampSeconds float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.masterRamp.setSmooth(clamp01(target), rampSeconds, e.sampleClock, e.sampleRate)
}

// MasterVolumeTarget reports the master volume SetMasterVolume/
// SetMasterVolumeSmooth last requested, in [0,1] - the value a smooth ramp
// is headed toward (or has already reached), regardless of the
// instantaneous mid-glide output.
func (e *Engine) MasterVolumeTarget() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.masterRamp.target
}

// SetSequenceVolume sets the currently loaded sequence's own relative
// volume in [0,1] (Phase 9's [global] volume semantics - see
// SetMasterVolume's doc comment for how the two combine). go-fmml/player
// resets this to the sequence's own written [global] volume on every Play,
// and uses SetSequenceVolumeSmooth internally for Pause/Resume/Stop/the
// Fade* methods; call this/go-fmml/player's SetSequenceVolumePercent
// directly only to override that from outside normal playback control.
func (e *Engine) SetSequenceVolume(volume float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sequenceRamp.set(clamp01(volume))
}

// SetSequenceVolumeSmooth is SetSequenceVolume, but glides there linearly
// over rampSeconds instead of jumping instantly - see
// SetMasterVolumeSmooth's doc comment; the same mechanics, applied to the
// sequence-volume channel instead.
func (e *Engine) SetSequenceVolumeSmooth(target float64, rampSeconds float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sequenceRamp.setSmooth(clamp01(target), rampSeconds, e.sampleClock, e.sampleRate)
}

// SequenceVolumeTarget reports the sequence volume SetSequenceVolume/
// SetSequenceVolumeSmooth last requested, in [0,1] - see
// MasterVolumeTarget's doc comment; used by go-fmml/player's Pause/Resume
// to know what level to glide back up to.
func (e *Engine) SequenceVolumeTarget() float64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.sequenceRamp.target
}

// SetReverb configures the master reverb send/return effect (Phase 4) from
// a sequence's [global] reverb*/reverbType/reverbTime/reverbLevel settings
// (see go-fmml/memory.SequenceData's Reverb* fields, already resolved by
// go-fmml/analyze's ParseMML). enabled=false, or timeSeconds at or below
// reverb.MinDecaySeconds, bypasses the effect entirely - render's Process
// call then costs only a cheap Active() check per sample. kind is "simple"
// or "normal" (case-insensitive; anything else defaults to "normal"), level
// is the wet mix applied on top of the always-present dry mix, in [0,1].
func (e *Engine) SetReverb(enabled bool, kind string, timeSeconds, level float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reverbLevel = clamp01(level)
	e.reverbEnabled = enabled
	e.reverbKind = kind
	e.reverbTimeSeconds = timeSeconds
	if !enabled || timeSeconds <= reverb.MinDecaySeconds {
		e.reverb.Disable()
		return
	}
	k, _ := reverb.ParseKind(kind)
	e.reverb.Configure(k, timeSeconds)
}

// ReverbInfo reports the arguments SetReverb was last called with
// (Phase 9's external-tool telemetry API) - enabled/kind/timeSeconds
// verbatim, level normalized to [0,1]. Zero-valued until SetReverb is
// ever called. Unlike PartSnapshots/GetVoice, this isn't gated by
// SetInspectionEnabled: it's a single cheap scalar read, not a per-note/
// per-part capture, so there's no meaningful cost to avoid.
func (e *Engine) ReverbInfo() (enabled bool, kind string, timeSeconds, level float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.reverbEnabled, e.reverbKind, e.reverbTimeSeconds, e.reverbLevel
}

// DuckReverb starts a short fade of the master reverb's wet output to
// silence and clears its decay tail once that fade completes, so a
// playback Pause/Stop/Rewind (see go-fmml/player) never leaves an
// audible reverb tail ringing on past the moment it stopped (see
// reverb.Processor.Duck). A no-op if reverb isn't currently active.
func (e *Engine) DuckReverb() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.reverb.Duck()
}

// SetPartReverbSend sets partID's reverb send level (Phase 4), in [0,1],
// applied to the part's combined dry output each sample (see mixSample).
// Deliberately separate from SetPart/ScheduleSetPart so a mid-sequence
// '@'/'P' voice/pan change never resets it. Lazily creates the part entry
// if SetPart hasn't been called yet, mirroring SetPart's own behavior.
func (e *Engine) SetPartReverbSend(id PartID, send float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p, ok := e.parts[id]
	if !ok {
		p = &part{}
		e.parts[id] = p
	}
	p.reverbSend = clamp01(send)
}

// NoteOnRow requests that the given part sound noteNumber (MIDI note number)
// for durationMs milliseconds at velocity (0-127), then release naturally.
// durationMs <= 0 sustains the note until it is stolen or explicitly
// retriggered. It returns a NoteID immediately; the note itself keeps
// sounding asynchronously on the audio thread.
//
// This is the "raw", numeric-parameter form; see NoteOn for the
// note-name/note-type form.
func (e *Engine) NoteOnRow(partID PartID, noteNumber uint8, durationMs int, velocity uint8) (NoteID, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.triggerNote(partID, noteNumber, durationMs, velocity, resolvedBend{})
}

// triggerNote performs the actual voice-management work for NoteOnRow: note
// retriggering, polyphony/voice-stealing, and starting the new note's
// envelopes. Must be called with mu held.
func (e *Engine) triggerNote(partID PartID, noteNumber uint8, durationMs int, velocity uint8, bend resolvedBend) (NoteID, error) {
	p, ok := e.parts[partID]
	if !ok {
		return 0, fmt.Errorf("fmcore: part %d is not configured", partID)
	}
	voice, ok := e.voices[p.voiceID]
	if !ok {
		return 0, fmt.Errorf("fmcore: voice %d is not registered", p.voiceID)
	}

	p.stopNote(noteNumber, e.sampleClock, e.sampleRate)
	p.stealVoiceIfFull()

	e.nextNoteID++
	id := NoteID(e.nextNoteID)

	releaseAt := int64(-1)
	if durationMs > 0 {
		releaseAt = e.sampleClock + int64(durationMs)*int64(e.sampleRate)/1000
	}

	n := newRunningNote(id, noteNumber, velocity, voice, e.sampleRate, e.sampleClock, releaseAt, bend)
	p.notes = append(p.notes, n)
	return id, nil
}

// glideNoteOn performs a portamento ('&&') note-on: rather than starting a
// fresh note, it retargets partID's currently-sounding note (see
// part.activeNoteForPortamento) to noteNumber's pitch and glides there
// linearly from that note's actual live pitch over bend.attackSamples -
// true legato, since the note's own envelope/operators simply keep
// running rather than being retriggered. Falls back to a fresh attack
// (via triggerNote, using bend's attack offset/duration as an explicit
// pitch-bend) if there's no note left to glide from. Must be called with
// mu held.
func (e *Engine) glideNoteOn(partID PartID, noteNumber uint8, durationMs int, velocity uint8, bend resolvedBend) (NoteID, error) {
	p, ok := e.parts[partID]
	if !ok {
		return 0, fmt.Errorf("fmcore: part %d is not configured", partID)
	}

	n := p.activeNoteForPortamento()
	if n == nil {
		return e.triggerNote(partID, noteNumber, durationMs, velocity, resolvedBend{
			attackOffsetSemitones: bend.attackOffsetSemitones,
			attackSamples:         bend.attackSamples,
		})
	}

	targetFreq := noteToFreq(noteNumber)
	startFreq := n.freqAt(e.sampleClock)
	startOffset := 12 * math.Log2(startFreq/targetFreq)

	n.noteNumber = noteNumber
	n.freq = targetFreq
	n.velocity = velocity
	n.releaseGlide = pitchGlide{}
	if bend.attackSamples > 0 {
		n.attackGlide = pitchGlide{
			active: true, startSample: e.sampleClock, durSamples: bend.attackSamples,
			startSemitones: startOffset, endSemitones: 0,
		}
	} else {
		n.attackGlide = pitchGlide{}
	}

	releaseAt := int64(-1)
	if durationMs > 0 {
		releaseAt = e.sampleClock + int64(durationMs)*int64(e.sampleRate)/1000
	}
	n.releaseAtSample = releaseAt
	return n.id, nil
}

// render fills buf with interleaved stereo float32LE samples, mixing every
// active note across every part. It is invoked repeatedly by oto's playback
// goroutine and is the only place actual sample synthesis happens. Before
// each frame it also fires any scheduled actions (see schedule.go) whose
// target sample has been reached, so note timing is driven by the same
// clock that generates audio rather than by a separate real-time timer.
func (e *Engine) render(buf []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	frames := len(buf) / bytesPerFrame
	for f := 0; f < frames; f++ {
		e.runDueScheduled()
		e.masterRamp.advance(e.sampleClock)
		e.sequenceRamp.advance(e.sampleClock)
		volume := e.masterRamp.current * e.sequenceRamp.current
		fmLeft, fmRight, fmSendL, fmSendR := e.mixSample()
		pcmLeft, pcmRight, pcmSendL, pcmSendR := e.pcm.Advance(e.sampleClock)
		wetL, wetR := e.reverb.Process(float32(fmSendL+pcmSendL), float32(fmSendR+pcmSendR))
		left := math.Tanh((fmLeft + pcmLeft + float64(wetL)*e.reverbLevel) * volume)
		right := math.Tanh((fmRight + pcmRight + float64(wetR)*e.reverbLevel) * volume)
		binary.LittleEndian.PutUint32(buf[f*bytesPerFrame:], math.Float32bits(float32(left)))
		binary.LittleEndian.PutUint32(buf[f*bytesPerFrame+4:], math.Float32bits(float32(right)))
		e.sampleClock++
	}
	for i := frames * bytesPerFrame; i < len(buf); i++ {
		buf[i] = 0
	}
	return len(buf), nil
}

// mixSample mixes every active FM note across every part into the dry
// stereo output, and separately accumulates the reverb-bus (Phase 4) send
// stereo pair: each part's post-volume/pan dry signal, scaled by that
// part's own reverbSend. Feeding the send bus with the already-panned
// signal (rather than a pre-pan sum) is what keeps a hard-panned part's
// reverb roughly on the same side in the wet output (see reverb.Processor's
// "true stereo" doc comment).
func (e *Engine) mixSample() (dryL, dryR, sendL, sendR float64) {
	for _, p := range e.parts {
		if len(p.notes) == 0 {
			continue
		}
		var sum float64
		kept := p.notes[:0]
		for _, n := range p.notes {
			if !n.released && n.releaseAtSample >= 0 && e.sampleClock >= n.releaseAtSample {
				n.release()
			}
			sum += n.render(e.sampleRate, e.sampleClock) * n.muteGain(e.sampleClock)
			if !n.finished() && !n.muteDone(e.sampleClock) {
				kept = append(kept, n)
			}
		}
		p.notes = kept

		sum *= p.volume
		lg, rg := panGains(p.pan)
		l, r := sum*lg, sum*rg
		dryL += l
		dryR += r
		if p.reverbSend > 0 {
			sendL += l * p.reverbSend
			sendR += r * p.reverbSend
		}
	}
	return dryL, dryR, sendL, sendR
}

// panGains converts a pan in [-1,1] (-1 = full left, 0 = center, 1 = full
// right) into equal-power left/right gain multipliers. The conversion is
// continuous (a plain sin/cos curve over the whole range), so it renders
// every intermediate position CLAUDE.md's -16..16 MML pan scale can
// express - not just hard left/center/right.
func panGains(pan float64) (float64, float64) {
	angle := (pan + 1) / 2 * (math.Pi / 2)
	return math.Cos(angle), math.Sin(angle)
}

func clampPan(v float64) float64 {
	if v < -1 {
		return -1
	}
	if v > 1 {
		return 1
	}
	return v
}
