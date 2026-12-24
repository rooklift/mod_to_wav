package main

import (
	"bytes"
	"math"
	"testing"
)

// These tests build tiny MOD files from scratch, so there's no need for any real ones.

const (
	TICK = 882						// Frames per tick at the default tempo
	ROW = TICK * DEFAULT_SPEED
	C2 = 428						// Period
	C3 = 214
)

type TestMod struct {
	format			string
	channels		int
	table			[]byte
	samples			[]TestSample
	patterns		map[int][]byte
}

type TestSample struct {
	data			[]byte
	finetune		int
	volume			int
	rep_offset		int
	rep_length		int
}

func new_test_mod(table ...byte) *TestMod {
	return &TestMod{format: "M.K.", channels: 4, table: table, patterns: make(map[int][]byte)}
}

func (self *TestMod) note(pattern int, row int, ch int, sample int, period int, effect int, parameter int) {
	if self.patterns[pattern] == nil {
		self.patterns[pattern] = make([]byte, 64 * 4 * self.channels)
	}
	copy(self.patterns[pattern][(row * self.channels + ch) * 4:], []byte{
		byte(sample & 0xf0 | period >> 8), byte(period), byte(sample << 4 | effect), byte(parameter),
	})
}

func (self *TestMod) bytes() []byte {

	var out bytes.Buffer
	word := func(val int) { out.Write([]byte{byte(val >> 8), byte(val)}) }

	out.Write(append([]byte("test"), make([]byte, 16)...))

	for n := 0; n < 31; n++ {
		var s TestSample
		if n < len(self.samples) {
			s = self.samples[n]
		}
		out.Write(make([]byte, 22))
		word(len(s.data) / 2)
		out.Write([]byte{byte(s.finetune & 0x0f), byte(s.volume)})
		word(s.rep_offset)
		word(s.rep_length)
	}

	out.Write([]byte{byte(len(self.table)), 127})
	out.Write(append(self.table, make([]byte, 128 - len(self.table))...))
	out.WriteString(self.format)

	highest := 0
	for n := range self.patterns {
		highest = max(highest, n)
	}
	for _, n := range self.table {
		highest = max(highest, int(n))
	}
	for n := 0; n <= highest; n++ {
		if self.patterns[n] != nil {
			out.Write(self.patterns[n])
		} else {
			out.Write(make([]byte, 64 * 4 * self.channels))
		}
	}

	for _, s := range self.samples {
		out.Write(s.data)
	}

	return out.Bytes()
}

func square_wave(length int, cycle int) []byte {
	ret := make([]byte, length)
	for n := range ret {
		ret[n] = 100
		if n % cycle >= cycle / 2 {
			ret[n] = 156				// -100
		}
	}
	return ret
}

func load(t *testing.T, mod *TestMod) *Modfile {
	t.Helper()
	modfile, err := load_modfile(mod.bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(modfile.Warnings) > 0 || modfile.Unread != 0 {
		t.Fatalf("warnings: %v, unread: %v", modfile.Warnings, modfile.Unread)
	}
	return modfile
}

func song_rows(t *testing.T, mod *TestMod) float64 {		// Song length in standard rows, not counting the fadeout
	t.Helper()
	player := NewPlayer(load(t, mod))
	player.Play()
	return float64(len(player.Output)) / 2 / ROW			// Assumes there was only silence at the end
}

func play_rows(t *testing.T, mod *TestMod, count int) *Player {
	t.Helper()
	player := NewPlayer(load(t, mod))
	for n := 0; n < count; n++ {
		player.play_row()
		player.advance()
	}
	return player
}

func measured_frequency(output []float32) float64 {
	crossings := 0
	for n := 2; n < len(output); n += 2 {
		if output[n - 2] < 0 && output[n] >= 0 {
			crossings++
		}
	}
	return float64(crossings) / (float64(len(output)) / 2 / OUTPUT_RATE)
}

// --------------------------------------------------------------------------------------------------

func TestPitch(t *testing.T) {

	// The sample is silence, followed by a looped wave of 32 bytes per cycle. If the loop is wrong then so is the pitch.

	for _, test := range []struct{period, finetune, true_period int}{
		{C2, 0, 428}, {C3, 0, 214}, {C2, 4, 416}, {C2, -8, 453},
	} {
		mod := new_test_mod(0)
		mod.samples = []TestSample{{append(make([]byte, 320), square_wave(320, 32)...), test.finetune, 64, 160, 160}}
		mod.note(0, 0, 0, 1, test.period, 0, 0)

		got := measured_frequency(play_rows(t, mod, 20).Output[ROW * 2:])
		want := PAULA_CLOCK / float64(test.true_period) / 32

		if math.Abs(got / want - 1) > 0.005 {
			t.Errorf("period %v finetune %v: got %.1f Hz, expected %.1f", test.period, test.finetune, got, want)
		}
	}
}

func TestLoopSeam(t *testing.T) {

	// Interpolation needs to see the bytes from the other end of the loop.

	sample := &Sample{Data: []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}, RepOffset: 2, RepLength: 2}
	sample.set_loop()

	voice := new(Voice)
	voice.Trigger(sample, 0)

	check := func(n int, want float64) {
		t.Helper()
		if got := voice.byte_at(n); got != want {
			t.Errorf("byte %v: got %v, expected %v", n, got, want)
		}
	}

	check(3, 3)
	check(8, 4)
	check(9, 5)

	voice.EnterLoop(1.5)

	if voice.Position != 5.5 {
		t.Errorf("position: got %v, expected 5.5", voice.Position)
	}
	check(3, 7)
	check(8, 4)
}

func TestSampleEnds(t *testing.T) {
	mod := new_test_mod(0)
	mod.samples = []TestSample{{square_wave(1000, 20), 0, 64, 0, 1}}
	mod.note(0, 0, 0, 1, C2, 0, 0)
	player := play_rows(t, mod, 2)

	expected_frames := int(math.Round(1000 * OUTPUT_RATE * C2 / PAULA_CLOCK))

	if player.Output[(expected_frames - 100) * 2] == 0 {
		t.Errorf("sample ended early")
	}
	if player.Output[(expected_frames + 1500) * 2] != 0 {
		t.Errorf("sample didn't end")
	}
}

func TestSongLength(t *testing.T) {

	type effect struct{pattern, row, ch, effect, parameter int}

	for _, test := range []struct{name string; table []byte; effects []effect; rows float64}{
		{"plain",				[]byte{0, 1, 0},	nil,									192},
		{"speed",				[]byte{0},			[]effect{{0, 0, 0, 15, 3}},				32},
		{"speed mid-song",		[]byte{0},			[]effect{{0, 32, 0, 15, 12}},			96},
		{"stop",				[]byte{0, 1},		[]effect{{0, 10, 0, 15, 0}},			10},
		{"break",				[]byte{0, 1},		[]effect{{0, 9, 0, 13, 0x32}},			10 + 32},
		{"jump",				[]byte{0, 1, 2},	[]effect{{0, 9, 0, 11, 2}},				10 + 64},
		{"jump and break",		[]byte{0, 1, 2},	[]effect{{0, 9, 0, 11, 2}, {0, 9, 1, 13, 0x60}},	10 + 4},
		{"back to start",		[]byte{0, 1},		[]effect{{1, 9, 0, 11, 0}},				64 + 10},
		{"back to unplayed",	[]byte{0, 1, 2},	[]effect{{0, 0, 0, 11, 2}, {2, 0, 0, 11, 1}, {1, 0, 0, 11, 0}},	3},
		{"loop",				[]byte{0},			[]effect{{0, 4, 0, 14, 0x60}, {0, 7, 0, 14, 0x62}},	64 + 8},
		{"row delay",			[]byte{0},			[]effect{{0, 4, 0, 14, 0xe3}},			64 + 3},
	} {
		mod := new_test_mod(test.table...)
		for _, e := range test.effects {
			mod.note(e.pattern, e.row, e.ch, 0, 0, e.effect, e.parameter)
		}
		if got := song_rows(t, mod); math.Abs(got - test.rows) > 0.001 {
			t.Errorf("%s: got %v rows, expected %v", test.name, got, test.rows)
		}
	}
}

func TestTempo(t *testing.T) {
	mod := new_test_mod(0)
	mod.note(0, 0, 0, 0, 0, 15, 0x70)			// 112 bpm, which isn't a whole number of frames per tick
	got := song_rows(t, mod) * ROW / TICK

	want := 1 + (64 * 6 - 1) * 125.0 / 112		// Doesn't affect the first tick
	if math.Abs(got - want) > 0.01 {
		t.Errorf("got %v ticks, expected %v", got, want)
	}
}

func TestEffects(t *testing.T) {

	// Play a C-2 with a sample of volume 40, then a row (or 2) with some effect, and see what we end up with.
	// Remember that slides happen on 5 of the 6 ticks.

	type step struct{sample, period, effect, parameter int}

	for _, test := range []struct{name string; steps []step; period int; volume int}{
		{"nothing",						[]step{{0, 0, 0, 0}},							428, 40},
		{"arpeggio",					[]step{{0, 0, 0, 0x47}},						428, 40},
		{"slide up",					[]step{{0, 0, 1, 4}},							408, 40},
		{"slide up to limit",			[]step{{0, 0, 1, 0xff}},						113, 40},
		{"slide down",					[]step{{0, 0, 2, 4}},							448, 40},
		{"slide to note",				[]step{{0, C3, 3, 10}},							378, 40},
		{"slide to note continued",		[]step{{0, C3, 3, 10}, {0, 0, 3, 0}},			328, 40},
		{"slide to note completed",		[]step{{0, C3, 3, 80}, {0, 0, 3, 0}},			214, 40},
		{"slide to note and volume",	[]step{{0, C3, 3, 10}, {0, 0, 5, 0x02}},		328, 30},
		{"vibrato",						[]step{{0, 0, 4, 0x4f}},						428, 40},
		{"vibrato and volume",			[]step{{0, 0, 4, 0x4f}, {0, 0, 6, 0x10}},		428, 45},
		{"tremolo",						[]step{{0, 0, 7, 0x4f}},						428, 40},
		{"volume slide up",				[]step{{0, 0, 10, 0x30}},						428, 55},
		{"volume slide down",			[]step{{0, 0, 10, 0x0f}},						428, 0},
		{"set volume",					[]step{{0, 0, 12, 99}},							428, 64},
		{"fine slide up",				[]step{{0, 0, 14, 0x14}},						424, 40},
		{"fine slide down",				[]step{{0, 0, 14, 0x24}},						432, 40},
		{"set finetune",				[]step{{0, C2, 14, 0x54}},						416, 40},
		{"fine volume up",				[]step{{0, 0, 14, 0xa3}},						428, 43},
		{"fine volume down",			[]step{{0, 0, 14, 0xb3}},						428, 37},
		{"note cut",					[]step{{0, 0, 14, 0xc3}},						428, 0},
		{"sample number only",			[]step{{0, 0, 12, 3}, {1, 0, 0, 0}},			428, 40},
		{"nonexistent sample",			[]step{{200, C3, 0, 0}},						214, 40},
	} {
		mod := new_test_mod(0)
		mod.samples = []TestSample{{square_wave(640, 32), 0, 40, 0, 320}}
		mod.note(0, 0, 0, 1, C2, 0, 0)
		for n, s := range test.steps {
			mod.note(0, n + 1, 0, s.sample, s.period, s.effect, s.parameter)
		}
		channel := play_rows(t, mod, 1 + len(test.steps)).Channels[0]
		if channel.Period != test.period || channel.Volume != test.volume {
			t.Errorf("%s: got period %v, volume %v; expected %v, %v", test.name, channel.Period, channel.Volume, test.period, test.volume)
		}
	}
}

func TestVoicePeriods(t *testing.T) {

	// Effects that change the pitch we hear without changing the channel's real period.

	mod := new_test_mod(0)
	mod.samples = []TestSample{{square_wave(640, 32), 0, 40, 0, 320}}
	player := NewPlayer(load(t, mod))
	channel := player.Channels[0]

	check := func(name string, note Note, want []int) {
		t.Helper()
		player.start_row(channel, &note)
		for tick := range want {
			if tick > 0 {
				player.do_tick(channel, tick)
			}
			got := int(math.Round(PAULA_CLOCK / (channel.Voice.Step * OUTPUT_RATE)))
			if got != want[tick] {
				t.Errorf("%s: tick %v: got %v, expected %v", name, tick, got, want[tick])
			}
		}
	}

	check("arpeggio", Note{1, C2, ARPEGGIO, 0x47}, []int{428, 339, 285, 428, 339, 285})
	check("vibrato", Note{1, C2, VIBRATO, 0x88}, []int{428, 428, 428 + 11, 428 + 15, 428 + 11, 428})
	check("after vibrato", Note{0, 0, 0, 0}, []int{428, 428})
}

func TestSampleOffset(t *testing.T) {
	mod := new_test_mod(0)
	mod.samples = []TestSample{{square_wave(4000, 32), 0, 64, 0, 1}}
	mod.note(0, 0, 0, 1, C2, SAMPLE_OFFSET, 4)
	player := NewPlayer(load(t, mod))
	player.start_row(player.Channels[0], player.Modfile.Patterns[0].Lines[0][0])
	if got := player.Channels[0].Voice.Position; got != 1024 {
		t.Errorf("got %v, expected 1024", got)
	}
}

func TestNoClipping(t *testing.T) {
	mod := new_test_mod(0)
	mod.format = "32CH"
	mod.channels = 32
	mod.samples = []TestSample{{square_wave(640, 32), 0, 64, 0, 320}}
	for ch := 0; ch < 32; ch++ {
		mod.note(0, 0, ch, 1, C2, 0, 0)
	}
	modfile := load(t, mod)
	wav := generate_wav(modfile)

	player := NewPlayer(modfile)
	player.Play()

	var peak float64
	for _, val := range player.Output {
		peak = max(peak, math.Abs(float64(val)))
	}

	for n := uint32(0); n < ROW; n++ {
		left, _ := wav.Get(n)
		want := float64(player.Output[n * 2]) / peak * 32767
		if math.Abs(float64(left) - want) > 1 {
			t.Fatalf("frame %v: got %v, expected %v", n, left, want)
		}
	}
}

func TestPeriodTable(t *testing.T) {
	for finetune := -8; finetune < 8; finetune++ {
		for n, val := range period_table[finetune] {
			want := 856 * math.Pow(2, -float64(n) / 12 - float64(finetune) / 96)
			if math.Abs(float64(val) - want) > 2 {
				t.Errorf("finetune %v note %v: got %v, expected about %.1f", finetune, n, val, want)
			}
		}
	}
}

func TestUnplayedPatterns(t *testing.T) {

	// A pattern mentioned only in the unused part of the table still takes up space in the file...

	mod := new_test_mod(0, 1)
	mod.samples = []TestSample{{[]byte{1, 2, 3, 4}, 0, 64, 0, 1}}
	data := mod.bytes()
	data[950] = 1
	modfile, err := load_modfile(data)
	if err != nil || len(modfile.Warnings) > 0 || !bytes.Equal(modfile.Samples[1].Data, []byte{1, 2, 3, 4}) {
		t.Errorf("err %v, %v, data %v", err, modfile.Warnings, modfile.Samples[1].Data)
	}

	// ...unless it's just junk.

	mod.table = []byte{0}
	data = mod.bytes()
	data[952 + 100] = 77
	modfile, err = load_modfile(data)
	if err != nil || len(modfile.Warnings) > 0 || !bytes.Equal(modfile.Samples[1].Data, []byte{1, 2, 3, 4}) {
		t.Errorf("junk: err %v", err)
	}
}

func TestStartrekker(t *testing.T) {
	mod := new_test_mod(0, 2)
	mod.format = "FLT8"
	mod.note(1, 5, 2, 0, C2, 0, 0)			// i.e. channel 6 of the first (double) pattern
	mod.note(2, 5, 2, 0, C3, 0, 0)			// i.e. channel 2 of the second
	mod.note(3, 0, 0, 0, 0, 0, 0)
	modfile := load(t, mod)
	if len(modfile.Patterns) != 2 || modfile.Patterns[0].Lines[5][6].Period != C2 || modfile.Patterns[1].Lines[5][2].Period != C3 {
		t.Errorf("wrong patterns")
	}
	if modfile.Table[1] != 1 {
		t.Errorf("wrong table: %v", modfile.Table)
	}
}

func TestBadFiles(t *testing.T) {

	mod := new_test_mod(0)
	mod.samples = []TestSample{{square_wave(640, 32), 0, 64, 0, 320}}
	mod.note(0, 0, 0, 1, C2, 0, 0)
	good := mod.bytes()

	for name, data := range map[string][]byte{
		"empty":				{},
		"tiny":					[]byte("hello"),
		"text":					bytes.Repeat([]byte("This is not a MOD file. "), 1000),
		"zeroes":				make([]byte, 5000),
		"truncated patterns":	good[:1500],
		"xm":					append([]byte("Extended Module: "), good...),
	} {
		if _, err := load_modfile(data); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}

	// Truncated samples are common enough in the wild, and we can cope...

	modfile, err := load_modfile(good[:len(good) - 100])
	if err != nil || len(modfile.Warnings) == 0 {
		t.Fatalf("truncated samples: err %v", err)
	}
	generate_wav(modfile)
}

func TestDelayedNoteVolume(t *testing.T) {

	// The old note must keep its own volume until the new one actually starts.

	mod := new_test_mod(0)
	mod.samples = []TestSample{{square_wave(640, 32), 0, 64, 0, 320}}
	player := NewPlayer(load(t, mod))
	channel := player.Channels[0]

	player.start_row(channel, &Note{1, C2, SET_VOLUME, 16})
	player.start_row(channel, &Note{1, C3, EXTENDED, 0xd2})

	for tick, want := range []int{16, 16, 64, 64} {
		if tick > 0 {
			player.do_tick(channel, tick)
		}
		if channel.Voice.Volume != want {
			t.Errorf("tick %v: got volume %v, expected %v", tick, channel.Voice.Volume, want)
		}
	}
}

func TestNoClicks(t *testing.T) {

	// Whatever happens, the next frame should be what it would have been anyway.

	sample := &Sample{Data: square_wave(640, 7), RepLength: 320}
	sample.set_loop()

	for name, interrupt := range map[string]func(*Channel){
		"volume":		func(channel *Channel) { channel.send_volume(1) },
		"new note":		func(channel *Channel) { channel.Voice.Trigger(sample, 100) },
		"both":			func(channel *Channel) { channel.Voice.Trigger(sample, 100); channel.send_volume(1) },
		"silence":		func(channel *Channel) { channel.Voice.Trigger(nil, 0) },
	} {
		for frames := 50; frames < 70; frames++ {

			var outputs [2]float64

			for n := range outputs {
				channel := new(Channel)
				channel.Voice.Trigger(sample, 0)
				channel.send_period(C2)
				channel.send_volume(64)
				channel.Voice.Residue = 0
				for i := 0; i < frames; i++ {
					channel.Voice.NextFrame()
				}
				channel.Voice.Residue = 0
				if n == 1 {
					interrupt(channel)
				}
				outputs[n] = channel.Voice.NextFrame()
			}

			if math.Abs(outputs[0] - outputs[1]) > 1e-9 {
				t.Errorf("%s: got %v, expected %v", name, outputs[1], outputs[0])
			}
		}
	}
}
