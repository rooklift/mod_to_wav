package main

// The playback half of the program. Things happen at 3 timescales:
//
//   - Rows:    each channel reads a note / sample number / effect from the pattern.
//   - Ticks:   each row lasts for some number of ticks (6 by default). Most effects adjust the pitch or
//              volume once per tick, except the row's first tick, which is when the row gets read.
//   - Frames:  44100 per second. Each voice moves through its (original, 8 bit) sample data at a speed
//              determined by its period, and everything gets mixed together.
//
// Where sources disagree about what some effect does, we try to do what ProTracker 2 does.

import (
	"fmt"
	"math"

	w "github.com/rooklift/wavmaker"
)

const (
	OUTPUT_RATE = 44100
	PAULA_CLOCK = 3546895.0				// PAL Amiga. Divide by period to get sample bytes per second.

	DEFAULT_SPEED = 6					// Ticks per row
	DEFAULT_BPM = 125

	MAX_VOLUME = 64

	MIN_PERIOD = 113					// ProTracker's limits for pitch slides (B-3 and C-1)...
	MAX_PERIOD = 856
	MIN_PERIOD_EXTENDED = 28			// ...and the limits for files from PC trackers with extra octaves.
	MAX_PERIOD_EXTENDED = 3424

	RESIDUE_DECAY = 0.98				// Per frame, see Voice.Residue

	FADEOUT_SECONDS = 3
	MAX_SONG_SECONDS = 30 * 60			// Just in case of infinite loops that we failed to detect
)

const (
	ARPEGGIO = 0
	PORTAMENTO_UP = 1
	PORTAMENTO_DOWN = 2
	TONE_PORTAMENTO = 3
	VIBRATO = 4
	TONE_PORTAMENTO_VOLUME_SLIDE = 5
	VIBRATO_VOLUME_SLIDE = 6
	TREMOLO = 7
	SET_PANNING = 8
	SAMPLE_OFFSET = 9
	VOLUME_SLIDE = 10
	POSITION_JUMP = 11
	SET_VOLUME = 12
	PATTERN_BREAK = 13
	EXTENDED = 14						// Left 4 bits of the parameter say which of the below it is
	SET_SPEED = 15
)

const (
	FINE_PORTAMENTO_UP = 1
	FINE_PORTAMENTO_DOWN = 2
	GLISSANDO_CONTROL = 3
	VIBRATO_WAVEFORM = 4
	SET_FINETUNE = 5
	PATTERN_LOOP = 6
	TREMOLO_WAVEFORM = 7
	RETRIGGER = 9
	FINE_VOLUME_UP = 10
	FINE_VOLUME_DOWN = 11
	NOTE_CUT = 12
	NOTE_DELAY = 13
	PATTERN_DELAY = 14
)

// --------------------------------------------------------------------------------------------------

// A Voice is the thing that actually makes sound. Like the Amiga's sound chip, it plays from its start
// point to its end point, and then goes to whatever loop it has been told to play next. That's usually
// the loop of the same sample, but songs can (and do) swap it for another one without playing a note.

type Voice struct {
	Sample			*Sample				// nil when silent
	Next			*Sample				// What to loop when we reach the end. Might have no loop.
	Started			bool				// Whether any note has ever been played

	Position		float64				// Index into Sample.Data
	End				int
	Looping			bool				// Whether we are past the first run through the sample

	Step			float64				// How much to increase Position per frame
	Volume			int
	Pan				float64				// 0.0 (left) to 1.0 (right)

	// Sudden jumps in the output (e.g. when a note interrupts another) sound like clicks. When one is
	// about to happen, the size of the jump goes in Residue, which is added to the output and fades
	// to nothing in a millisecond or so.

	Residue			float64
	Jumped			bool				// Whether there's a jump on the next frame...
	Expected		float64				// ...and if so, what the next frame would have been without it.
	Last			float64
}

func (self *Voice) about_to_jump() {
	if !self.Jumped {
		self.Jumped = true
		self.Expected = self.value()
	}
}

func (self *Voice) Trigger(sample *Sample, start int) {

	self.about_to_jump()

	self.Sample = sample
	self.Next = sample
	self.Started = true
	self.Position = float64(start)
	self.Looping = false

	if sample == nil {
		return
	}

	// ProTracker plays the whole sample once before looping, but only if the loop starts at the
	// very beginning. Otherwise, whatever comes after the loop is never heard.

	self.End = len(sample.Data)
	if sample.Looped() && sample.LoopStart > 0 {
		self.End = sample.LoopEnd
	}

	if start >= self.End {
		self.EnterLoop(0)
	}
}

func (self *Voice) EnterLoop(overshoot float64) {

	if self.Next == nil || !self.Next.Looped() {
		if !self.Jumped {
			self.Jumped = true
			self.Expected = self.Last
		}
		self.Sample = nil
		return
	}

	self.Sample = self.Next
	self.Position = float64(self.Sample.LoopStart) + math.Mod(overshoot, float64(self.Sample.LoopEnd - self.Sample.LoopStart))
	self.End = self.Sample.LoopEnd
	self.Looping = true
}

func (self *Voice) SetNext(sample *Sample) {
	self.Next = sample
	if self.Started && self.Sample == nil {
		self.about_to_jump()
		self.EnterLoop(0)
	}
}

func (self *Voice) byte_at(n int) float64 {

	// Get a byte near our position, or whatever will be played (or was played) in its place
	// if it's outside the region we're playing.

	sample := self.Sample

	if n >= self.End {
		sample = self.Next
		if sample == nil || !sample.Looped() {
			return 0
		}
		n = sample.LoopStart + (n - self.End) % (sample.LoopEnd - sample.LoopStart)
	} else if self.Looping && n < sample.LoopStart {
		n += sample.LoopEnd - sample.LoopStart
	}

	if n < 0 {
		n = 0
	}

	return float64(int8(sample.Data[n]))
}

func (self *Voice) value() float64 {

	// The current output, in the range -1 to 1, ignoring residue and panning.

	if self.Sample == nil || self.Volume == 0 {
		return 0
	}

	i := int(self.Position)
	t := self.Position - float64(i)

	// Cubic (Catmull-Rom) interpolation between b and c...

	a, b, c, d := self.byte_at(i - 1), self.byte_at(i), self.byte_at(i + 1), self.byte_at(i + 2)
	result := b + 0.5 * t * (c - a + t * (2 * a - 5 * b + 4 * c - d + t * (3 * (b - c) + d - a)))

	return result * float64(self.Volume) / (128 * MAX_VOLUME)
}

func (self *Voice) NextFrame() float64 {

	val := self.value()

	if self.Jumped {
		self.Residue += self.Expected - val
		self.Jumped = false
	}

	self.Last = val

	if self.Residue != 0 {
		val += self.Residue
		self.Residue *= RESIDUE_DECAY
		if math.Abs(self.Residue) < 1e-6 {			// Inaudible. Incredibly tiny floats are slow.
			self.Residue = 0
		}
	}

	if self.Sample != nil {
		self.Position += self.Step
		if self.Position >= float64(self.End) {
			self.EnterLoop(self.Position - float64(self.End))
		}
	}

	return val
}

// --------------------------------------------------------------------------------------------------

type Oscillator struct {				// For vibrato and tremolo
	Speed			int
	Depth			int
	Waveform		int					// 0: sine, 1: ramp, 2 or 3: square. Add 4 to not restart on new notes.
	Position		int					// 0 to 63
}

func (self *Oscillator) SetParameters(note *Note) {		// Zero means keep using the old value
	if note.ParameterLeft() > 0 {
		self.Speed = note.ParameterLeft()
	}
	if note.ParameterRight() > 0 {
		self.Depth = note.ParameterRight()
	}
}

func (self *Oscillator) Restart() {
	if self.Waveform & 4 == 0 {
		self.Position = 0
	}
}

func (self *Oscillator) Next() int {

	// Returns a value in the range -255 to 255, times depth.

	var val int

	half := self.Position % 32

	switch self.Waveform & 3 {
	case 0:
		val = int(255 * math.Sin(float64(half) * math.Pi / 32))
	case 1:
		val = half * 8
		if self.Position >= 32 {
			val = 255 - val
		}
	default:
		val = 255
	}

	if self.Position >= 32 {
		val = -val
	}

	self.Position = (self.Position + self.Speed) % 64

	return val * self.Depth
}

// --------------------------------------------------------------------------------------------------

type Channel struct {
	Note			*Note				// The most recent row's note
	Voice			Voice

	Sample			*Sample
	Finetune		int
	Start			int					// Where in the sample new notes start. Usually 0.
	LastOffset		int

	// The channel's real period and volume. Some effects (e.g. vibrato) temporarily send
	// something different to the voice without changing these.

	Period			int
	Volume			int

	TargetPeriod	int					// 0 if there's nothing to slide to
	SlideSpeed		int
	Glissando		bool				// Whether tone portamento moves in semitones

	Vibrato			Oscillator
	Tremolo			Oscillator

	LoopRow			int
	LoopCount		int
}

func (self *Channel) send_period(period int) {
	if period < 1 {
		period = 1
	}
	self.Voice.Step = PAULA_CLOCK / (float64(period) * OUTPUT_RATE)
}

func (self *Channel) send_volume(volume int) {
	volume = clamp(volume, 0, MAX_VOLUME)
	if self.Voice.Volume != volume {
		self.Voice.about_to_jump()
		self.Voice.Volume = volume
	}
}

func (self *Channel) trigger() {
	self.Voice.Trigger(self.Sample, self.Start)
	self.send_period(self.Period)
}

func (self *Channel) slide_volume(note *Note) {
	if note.ParameterLeft() > 0 {
		self.Volume += note.ParameterLeft()
	} else {
		self.Volume -= note.ParameterRight()
	}
	self.Volume = clamp(self.Volume, 0, MAX_VOLUME)
}

func (self *Channel) slide_to_target() {

	if self.TargetPeriod == 0 {
		return
	}

	if self.Period < self.TargetPeriod {
		self.Period = min(self.Period + self.SlideSpeed, self.TargetPeriod)
	} else {
		self.Period = max(self.Period - self.SlideSpeed, self.TargetPeriod)
	}

	if self.Period == self.TargetPeriod {
		self.TargetPeriod = 0
	}

	if self.Glissando {
		self.send_period(nearest_semitone(self.Period, self.Finetune))
	} else {
		self.send_period(self.Period)
	}
}

func (self *Channel) apply_offset() {

	if self.Note.Parameter > 0 {
		self.LastOffset = self.Note.Parameter * 256
	}

	self.Start += self.LastOffset
}

// --------------------------------------------------------------------------------------------------

type Player struct {
	Modfile			*Modfile
	Channels		[]*Channel
	Output			[]float32			// Interleaved left and right

	Speed			int
	Bpm				int
	NextBpm			int
	LeftoverFrames	float64				// Ticks aren't a whole number of frames

	Position		int					// Index into the table of patterns
	Row				int
	Visited			map[[2]int]bool		// Keys are position, row

	// What to do when the current row is over...

	JumpPosition	int					// -1 for none
	JumpRow			int					// -1 for none
	LoopRow			int					// -1 for none
	Delay			int
	Stopped			bool

	FromPC			bool				// Not from ProTracker, or anything else on the Amiga
	MinPeriod		int
	MaxPeriod		int
	PanningMax		int
}

func NewPlayer(modfile *Modfile) *Player {

	self := new(Player)

	self.Modfile = modfile
	self.Speed = DEFAULT_SPEED
	self.Bpm = DEFAULT_BPM
	self.NextBpm = DEFAULT_BPM
	self.Visited = make(map[[2]int]bool)

	for n := 0; n < modfile.ChannelCount; n++ {
		channel := new(Channel)
		channel.Voice.Pan = 1.0 / 3						// The Amiga is hard left / right, but that's unpleasant.
		if n % 4 == 1 || n % 4 == 2 {
			channel.Voice.Pan = 2.0 / 3
		}
		self.Channels = append(self.Channels, channel)
	}

	// Files with more than 4 channels can't be from an Amiga, and nor can files with notes outside the usual
	// 3 octaves. PC trackers made some different decisions about how to play things.
	//
	// One is that they have a panning effect. Its range is sometimes 0-255, but often 0-128 instead (with 164
	// meaning "surround").

	self.FromPC = modfile.ChannelCount > 4
	self.PanningMax = 128

	for _, pattern := range modfile.Patterns {
		for _, line := range pattern.Lines {
			for _, note := range line {
				if note.Period != 0 && (note.Period < MIN_PERIOD || note.Period > MAX_PERIOD) {
					self.FromPC = true
				}
				if note.Effect == SET_PANNING && note.Parameter > 128 && note.Parameter != 164 {
					self.PanningMax = 255
				}
			}
		}
	}

	self.MinPeriod, self.MaxPeriod = MIN_PERIOD, MAX_PERIOD
	if self.FromPC {
		self.MinPeriod, self.MaxPeriod = MIN_PERIOD_EXTENDED, MAX_PERIOD_EXTENDED
	}

	return self
}

func (self *Player) Play() {

	// The song is over when it gets back to somewhere it's already been.

	for !self.Stopped && !self.Visited[[2]int{self.Position, self.Row}] {

		if len(self.Output) / 2 > MAX_SONG_SECONDS * OUTPUT_RATE {
			fmt.Printf("WARNING: giving up after %v minutes.\n", MAX_SONG_SECONDS / 60)
			break
		}

		self.play_row()
		self.advance()
	}

	self.fade_out()
}

func (self *Player) play_row() {

	self.Visited[[2]int{self.Position, self.Row}] = true

	self.JumpPosition = -1
	self.JumpRow = -1
	self.LoopRow = -1
	self.Delay = 0

	line := self.Modfile.Patterns[self.Modfile.Table[self.Position]].Lines[self.Row]

	for n, channel := range self.Channels {
		self.start_row(channel, line[n])
	}

	if self.Stopped {
		return
	}

	if self.FromPC {
		self.Bpm = self.NextBpm
	}

	for repeat := 0; repeat <= self.Delay; repeat++ {
		for tick := 0; tick < self.Speed; tick++ {
			if repeat > 0 || tick > 0 {
				for _, channel := range self.Channels {
					self.do_tick(channel, tick)
				}
			}
			self.mix(self.tick_length())
			self.Bpm = self.NextBpm						// ProTracker is one tick late with this
		}
	}
}

func (self *Player) advance() {

	if self.JumpPosition >= 0 || self.JumpRow >= 0 {

		if self.JumpPosition >= 0 {
			self.Position = self.JumpPosition
		} else {
			self.Position++
		}
		self.Row = max(self.JumpRow, 0)

	} else if self.LoopRow >= 0 {

		// We're legitimately going back to somewhere we've already been...

		for n := self.LoopRow; n <= self.Row; n++ {
			delete(self.Visited, [2]int{self.Position, n})
		}
		self.Row = self.LoopRow

	} else {

		self.Row++
		if self.Row >= ROWS_PER_PATTERN {
			self.Row = 0
			self.Position++
		}
	}

	// Going past the end means going back to the start, which would normally mean we're done. But in the case of a
	// pattern break from the last pattern, we can end up at some row of the first pattern which hasn't been played.

	if self.Position >= len(self.Modfile.Table) {
		self.Position = 0
	}
}

func (self *Player) start_row(channel *Channel, note *Note) {

	channel.Note = note

	if note.Sample > 0 && note.Sample < len(self.Modfile.Samples) {
		channel.Sample = self.Modfile.Samples[note.Sample]
		channel.Finetune = channel.Sample.Finetune
		channel.Volume = channel.Sample.Volume
		channel.Start = 0
	}

	extended := -1
	if note.Effect == EXTENDED {
		extended = note.ParameterLeft()
	}

	if extended == SET_FINETUNE {
		channel.Finetune = signed_nibble(note.ParameterRight())
	}

	if self.FromPC {
		channel.Start = 0
	}

	if note.Effect == SAMPLE_OFFSET {
		channel.apply_offset()
	}

	if note.Period != 0 {

		period := finetuned(note.Period, channel.Finetune)

		if note.Effect == TONE_PORTAMENTO || note.Effect == TONE_PORTAMENTO_VOLUME_SLIDE {
			channel.TargetPeriod = period
		} else {
			channel.Period = period
			if extended != NOTE_DELAY {					// In which case it'll get triggered later
				channel.Vibrato.Restart()
				channel.Tremolo.Restart()
				channel.trigger()
			}
		}

		// ProTracker applies the offset again after playing the note, which matters if a
		// later note has no sample number...

		if note.Effect == SAMPLE_OFFSET && !self.FromPC {
			channel.apply_offset()
		}
	}

	// If the last row was messing with the pitch (e.g. vibrato) then set it straight. ProTracker
	// doesn't get around to this until the 2nd tick for some effects.

	switch note.Effect {
	case SAMPLE_OFFSET, POSITION_JUMP, SET_VOLUME, PATTERN_BREAK, EXTENDED, SET_SPEED:
		// Do nothing
	default:
		channel.send_period(channel.Period)
	}

	switch note.Effect {

	case SET_PANNING:

		if self.FromPC {
			if self.PanningMax == 128 && note.Parameter > 128 {
				channel.Voice.Pan = 0.5
			} else {
				channel.Voice.Pan = float64(note.Parameter) / float64(self.PanningMax)
			}
		}

	case POSITION_JUMP:

		self.JumpPosition = note.Parameter
		self.JumpRow = 0

	case SET_VOLUME:

		channel.Volume = min(note.Parameter, MAX_VOLUME)

	case PATTERN_BREAK:

		self.JumpRow = note.ParameterLeft() * 10 + note.ParameterRight()		// Yes, really: it's decimal
		if self.JumpRow >= ROWS_PER_PATTERN {
			self.JumpRow = 0
		}

	case EXTENDED:

		self.do_extended(channel, 0)
		self.do_flow_control(channel)

	case SET_SPEED:

		if note.Parameter == 0 {
			self.Stopped = true
		} else if note.Parameter < 32 {
			self.Speed = note.Parameter
		} else {
			self.NextBpm = note.Parameter
		}
	}

	// A delayed note's volume has to wait until the note does, or there'll be a pop from the old note suddenly being
	// at the wrong volume. (ProTracker didn't wait, but surely nobody wanted that.)

	if extended != NOTE_DELAY || note.Period == 0 || note.ParameterRight() == 0 {
		channel.send_volume(channel.Volume)
	}

	if !self.FromPC {
		channel.Voice.SetNext(channel.Sample)
	}
}

func (self *Player) do_tick(channel *Channel, tick int) {

	// Called for every tick except the first one of the row, which is dealt with by start_row().

	note := channel.Note

	if note.Effect == EXTENDED {
		self.do_extended(channel, tick)
		if note.ParameterLeft() != NOTE_DELAY || note.Period == 0 || tick >= note.ParameterRight() {
			channel.send_volume(channel.Volume)
		}
		return
	}

	volume := channel.Volume
	channel.send_period(channel.Period)

	switch note.Effect {

	case ARPEGGIO:

		semitones := []int{0, note.ParameterLeft(), note.ParameterRight()}[tick % 3]
		if semitones > 0 {
			channel.send_period(arpeggiated(channel.Period, channel.Finetune, semitones))
		}

	case PORTAMENTO_UP:

		self.slide_period(channel, -note.Parameter)

	case PORTAMENTO_DOWN:

		self.slide_period(channel, note.Parameter)

	case TONE_PORTAMENTO:

		if note.Parameter > 0 {
			channel.SlideSpeed = note.Parameter
		}
		channel.slide_to_target()

	case TONE_PORTAMENTO_VOLUME_SLIDE:

		channel.slide_to_target()
		channel.slide_volume(note)
		volume = channel.Volume

	case VIBRATO:

		channel.Vibrato.SetParameters(note)
		channel.send_period(channel.Period + channel.Vibrato.Next() / 128)

	case VIBRATO_VOLUME_SLIDE:

		channel.send_period(channel.Period + channel.Vibrato.Next() / 128)
		channel.slide_volume(note)
		volume = channel.Volume

	case TREMOLO:

		channel.Tremolo.SetParameters(note)
		volume += channel.Tremolo.Next() / 64

	case VOLUME_SLIDE:

		channel.slide_volume(note)
		volume = channel.Volume
	}

	channel.send_volume(volume)
}

func (self *Player) do_extended(channel *Channel, tick int) {

	// Unlike the others, these get called on every tick and decide for themselves which ones they care about.

	note := channel.Note
	arg := note.ParameterRight()

	switch note.ParameterLeft() {

	case GLISSANDO_CONTROL:

		channel.Glissando = arg != 0

	case VIBRATO_WAVEFORM:

		channel.Vibrato.Waveform = arg

	case TREMOLO_WAVEFORM:

		channel.Tremolo.Waveform = arg

	case RETRIGGER:

		if arg > 0 && tick % arg == 0 && (tick > 0 || note.Period == 0) {
			channel.trigger()
		}

	case NOTE_CUT:

		if tick == arg {
			channel.Volume = 0
		}

	case NOTE_DELAY:

		if tick == arg && note.Period != 0 {
			channel.trigger()
		}
	}

	if tick > 0 {
		return
	}

	switch note.ParameterLeft() {

	case FINE_PORTAMENTO_UP:

		self.slide_period(channel, -arg)

	case FINE_PORTAMENTO_DOWN:

		self.slide_period(channel, arg)

	case FINE_VOLUME_UP:

		channel.Volume = min(channel.Volume + arg, MAX_VOLUME)

	case FINE_VOLUME_DOWN:

		channel.Volume = max(channel.Volume - arg, 0)
	}
}

func (self *Player) do_flow_control(channel *Channel) {

	arg := channel.Note.ParameterRight()

	switch channel.Note.ParameterLeft() {

	case PATTERN_LOOP:

		if arg == 0 {
			channel.LoopRow = self.Row
		} else {
			if channel.LoopCount == 0 {
				channel.LoopCount = arg
			} else {
				channel.LoopCount--
			}
			if channel.LoopCount > 0 {
				self.LoopRow = channel.LoopRow
			}
		}

	case PATTERN_DELAY:

		self.Delay = arg
	}
}

func (self *Player) slide_period(channel *Channel, amount int) {
	if channel.Period != 0 {
		channel.Period = clamp(channel.Period + amount, self.MinPeriod, self.MaxPeriod)
		channel.send_period(channel.Period)
	}
}

// --------------------------------------------------------------------------------------------------

func (self *Player) tick_length() int {
	exact := OUTPUT_RATE * 2.5 / float64(self.Bpm) + self.LeftoverFrames
	frames := int(exact)
	self.LeftoverFrames = exact - float64(frames)
	return frames
}

func (self *Player) mix(frames int) {
	for n := 0; n < frames; n++ {
		var left, right float64
		for _, channel := range self.Channels {
			val := channel.Voice.NextFrame()
			left += val * (1 - channel.Voice.Pan)
			right += val * channel.Voice.Pan
		}
		self.Output = append(self.Output, float32(left), float32(right))
	}
}

func (self *Player) fade_out() {

	// Rather than ending abruptly, let whatever is still playing ring out for a bit.

	const frames = FADEOUT_SECONDS * OUTPUT_RATE

	start := len(self.Output)
	self.mix(frames)

	for n := 0; n < frames; n++ {
		multiplier := 1 - float32(n) / frames
		self.Output[start + n * 2] *= multiplier
		self.Output[start + n * 2 + 1] *= multiplier
	}

	// Remove any silence from the end...

	for len(self.Output) > start && math.Abs(float64(self.Output[len(self.Output) - 1])) < 1.0 / 32768 && math.Abs(float64(self.Output[len(self.Output) - 2])) < 1.0 / 32768 {
		self.Output = self.Output[:len(self.Output) - 2]
	}
}

func generate_wav(modfile *Modfile) *w.WAV {

	player := NewPlayer(modfile)
	player.Play()

	// 4 channels at full blast come to 0.75 with this multiplier. It's possible for a song with lots of channels
	// to be too loud, in which case make the whole thing quieter.

	multiplier := 0.375

	var peak float64
	for _, val := range player.Output {
		peak = max(peak, math.Abs(float64(val)))
	}
	if peak * multiplier > 1 {
		multiplier = 1 / peak
	}

	wav := w.New(uint32(len(player.Output) / 2))

	for n := 0; n < len(player.Output); n += 2 {
		left := math.Round(float64(player.Output[n]) * multiplier * 32767)
		right := math.Round(float64(player.Output[n + 1]) * multiplier * 32767)
		wav.Set(uint32(n / 2), int16(left), int16(right))
	}

	return wav
}

// --------------------------------------------------------------------------------------------------

func signed_nibble(val int) int {						// 0 to 7 are themselves, but 8 means -8, 9 means -7, etc
	if val > 7 {
		return val - 16
	}
	return val
}

func clamp(val int, low int, high int) int {
	return max(low, min(val, high))
}
