package main

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const ROWS_PER_PATTERN = 64

// --------------------------------------------------------------------------------------------------

type Modfile struct {
	Title			string
	Format			string
	ChannelCount	int
	SampleCount		int				// 16 or 32 (I'm including the abstract sample 0)
	Table			[]int			// Will be the required size only, not 128
	Samples			[]*Sample
	Patterns		[]*Pattern
	Filesize		int
	Unread			int
	Warnings		[]string
}

func (self *Modfile) PrintSummary() {

	sample_length_sum := 0
	for n := 1; n < len(self.Samples); n++ {
		sample_length_sum += len(self.Samples[n].Data)
	}

	fmt.Printf("\n")
	fmt.Printf("Title: \"%v\" -- format: \"%s\" -- %v bytes of sample data\n", self.Title, self.Format, sample_length_sum)
	fmt.Printf("Table:")
	for n := 0; n < len(self.Table); n++ {
		fmt.Printf(" %v", self.Table[n])
	}
	fmt.Printf("\n")
	fmt.Printf("File size: %v (%v unread bytes)\n", self.Filesize, self.Unread)
	fmt.Printf("\n")
}

func (self *Modfile) PrintSamples() {
	for n := 1; n < len(self.Samples); n++ {
		self.Samples[n].Print()
	}
	fmt.Printf("\n")
}

func (self *Modfile) PrintPatterns() {

	fmt.Printf("\n")

	for _, val := range self.Table {
		fmt.Printf("Pattern %v.....\n", val)
		self.Patterns[val].Print()
	}
}

// --------------------------------------------------------------------------------------------------

type Pattern struct {
	Lines			[][]*Note
}

func (self *Pattern) Print() {
	for i := 0; i < len(self.Lines); i++ {
		fmt.Printf("| ")
		for ch := 0; ch < len(self.Lines[i]); ch++ {
			fmt.Printf("%3v - %3v (%2v: %4v) |", self.Lines[i][ch].Sample, self.Lines[i][ch].Period, self.Lines[i][ch].Effect, self.Lines[i][ch].Parameter)
		}
		fmt.Printf("\n")
	}
}

// --------------------------------------------------------------------------------------------------

type Note struct {
	Sample			int
	Period			int				// Inversely proportional to the pitch
	Effect			int
	Parameter		int
}

// Sometimes the parameter value is valid as is, but sometimes the left 4 and right 4 bits
// have their own separate meanings...

func (self *Note) ParameterLeft() int {
	return self.Parameter >> 4
}

func (self *Note) ParameterRight() int {
	return self.Parameter & 0x0f
}

// --------------------------------------------------------------------------------------------------

type Sample struct {
	Name			string
	Finetune		int
	Volume			int
	RepOffset		int				// In "words" (2 bytes)
	RepLength		int				// Likewise. 0 or 1 means no loop.

	Length			int				// Likewise. Set at the time of reading the metadata; 0 or 1 are considered empty.
	Data			[]byte			// Twice the nominal "length". Each byte is really a signed value.

	LoopStart		int				// In bytes. These are derived from the above, but are guaranteed to make sense...
	LoopEnd			int				// ...except they're both 0 if there's no loop.
}

func (self *Sample) Looped() bool {
	return self.LoopEnd > 0
}

func (self *Sample) set_loop() {

	self.LoopStart, self.LoopEnd = 0, 0

	if self.RepLength < 2 || len(self.Data) < 4 {
		return
	}

	start := self.RepOffset * 2
	length := self.RepLength * 2

	// Very old trackers stored the offset (but not the length) in bytes. Assume that if it makes a bad loop good.

	if start + length > len(self.Data) && self.RepOffset + length <= len(self.Data) {
		start = self.RepOffset
	}

	if start >= len(self.Data) {
		return
	}

	self.LoopStart = start
	self.LoopEnd = min(start + length, len(self.Data))
}

func (self *Sample) Print() {
	fmt.Printf("%22v (%5v bytes) - ft %v, v %v, rep %v %v\n", self.Name, len(self.Data), self.Finetune, self.Volume, self.RepOffset, self.RepLength)
}

// --------------------------------------------------------------------------------------------------

func main() {

	outfile := flag.String("o", "", "output filename (default is the input filename plus .wav)")
	verbose := flag.Bool("v", false, "print all patterns")

	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: %s [options] file.mod [more files...]\n", os.Args[0])
		flag.PrintDefaults()
	}

	flag.Parse()

	if flag.NArg() == 0 || (flag.NArg() > 1 && *outfile != "") {
		flag.Usage()
		os.Exit(2)
	}

	failed := false

	for _, infile := range flag.Args() {

		target := *outfile
		if target == "" {
			target = infile + ".wav"
		}

		err := convert(infile, target, *verbose)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", infile, err)
			failed = true
		}
	}

	if failed {
		os.Exit(1)
	}
}


func convert(infile string, outfile string, verbose bool) error {

	data, err := os.ReadFile(infile)
	if err != nil {
		return err
	}

	modfile, err := load_modfile(data)
	if err != nil {
		return err
	}

	if verbose {
		modfile.PrintPatterns()
	}
	modfile.PrintSummary()
	modfile.PrintSamples()

	for _, warning := range modfile.Warnings {
		fmt.Printf("WARNING: %s\n", warning)
	}

	wav := generate_wav(modfile)

	err = wav.Save(outfile)
	if err != nil {
		return err
	}

	seconds := wav.FrameCount() / OUTPUT_RATE
	fmt.Printf("Saved %s (%d:%02d)\n", outfile, seconds / 60, seconds % 60)

	return nil
}


func load_modfile(data []byte) (*Modfile, error) {

	var err error

	modfile := new(Modfile)
	modfile.Filesize = len(data)

	if bytes.HasPrefix(data, []byte("Extended Module: ")) {
		return nil, fmt.Errorf("this is an XM file, not a MOD file")
	}

	modfile.Format, modfile.ChannelCount, modfile.SampleCount = get_format(data)

	infile := bytes.NewReader(data)

	// Load title...

	modfile.Title, err = load_string(infile, 20)
	if err != nil {
		return nil, err
	}

	// Load sample metadata...

	modfile.Samples = make([]*Sample, modfile.SampleCount)
	modfile.Samples[0] = nil		// No sample zero

	for n := 1; n < modfile.SampleCount; n++ {
		modfile.Samples[n], err = load_sample_info(infile)
		if err != nil {
			return nil, err
		}
	}

	// Load position count, which is how long the useful part of the table is, followed by
	// an irrelevant byte that we "can safely ignore" allegedly, followed by the table of patterns
	// to play (always 128 long regardless of actual song length)...

	raw := make([]byte, 130)
	_, err = io.ReadFull(infile, raw)
	if err != nil {
		return nil, fmt.Errorf("file ended before the pattern table did")
	}

	positions := int(raw[0])
	raw_table := raw[2:]

	if positions == 0 || positions > 128 {
		return nil, fmt.Errorf("not a MOD file, or corrupt (song length was %v)", positions)
	}

	// If there was no format string, we've just been assuming this is an old 15-sample file, but it could be
	// anything at all. Check that it's plausible...

	if modfile.Format == "" {
		for _, sample := range modfile.Samples[1:] {
			if sample.Volume > 64 {
				return nil, fmt.Errorf("not a MOD file, or an unknown type of one")
			}
		}
		for _, val := range raw_table {
			if val >= 128 {
				return nil, fmt.Errorf("not a MOD file, or an unknown type of one")
			}
		}
	}

	for _, val := range raw_table[:positions] {
		modfile.Table = append(modfile.Table, int(val))
	}

	// If the file was found to have a 4 byte format string, skip past it...

	if modfile.Format != "" {
		infile.Seek(4, io.SeekCurrent)
	}

	// The number of patterns isn't stored anywhere, we have to deduce it from the highest one mentioned in the table.
	// This normally includes the part of the table that isn't played, but some files have junk there, so ignore that
	// part if doing so makes the file size exactly right, or if there otherwise isn't enough file.

	pattern_count := modfile.count_patterns(raw_table)
	played_pattern_count := modfile.count_patterns(raw_table[:positions])

	if pattern_count != played_pattern_count {
		small, large := expected_filesizes(modfile, played_pattern_count)
		if small == len(data) || large == len(data) || pattern_count * modfile.pattern_size() > infile.Len() {
			pattern_count = played_pattern_count
		}
	}

	// Load the pattern data...

	if pattern_count * modfile.pattern_size() > infile.Len() {
		return nil, fmt.Errorf("file is too short to contain its %v patterns", pattern_count)
	}

	for n := 0; n < pattern_count; n++ {
		pattern, err := load_pattern(infile, modfile.pattern_size() / (ROWS_PER_PATTERN * 4))
		if err != nil {
			return nil, err
		}
		modfile.Patterns = append(modfile.Patterns, pattern)
	}

	if modfile.Format == "FLT8" {
		merge_pattern_pairs(modfile)
	}

	// With all metadata loaded, we can now calculate an expected filesize...

	small_filesize, large_filesize := expected_filesizes(modfile, pattern_count)

	if small_filesize != modfile.Filesize && large_filesize != modfile.Filesize {
		modfile.warn("Filesize was %v, expected %v", modfile.Filesize, small_filesize)
	}

	// Load the samples...

	for n, sample := range modfile.Samples {

		if sample == nil {
			continue
		}

		// Apply a correction for blank samples having length 1 (meaning 2 bytes)...

		if sample.Length == 0 && small_filesize != modfile.Filesize && large_filesize == modfile.Filesize {
			sample.Length = 1		// Gets doubled, below
		}

		// If the file is too short, make do with what's there...

		length := sample.Length * 2
		if length > infile.Len() {
			modfile.warn("Sample %v is missing %v of its %v bytes", n, length - infile.Len(), length)
			length = infile.Len()
		}

		sample.Data = make([]byte, length)
		_, err = io.ReadFull(infile, sample.Data)
		if err != nil {
			return nil, err
		}

		sample.set_loop()
	}

	modfile.Unread = infile.Len()

	return modfile, nil
}


func (self *Modfile) warn(format_string string, args ...interface{}) {
	self.Warnings = append(self.Warnings, fmt.Sprintf(format_string, args...))
}


func (self *Modfile) pattern_size() int {				// As stored in the file, in bytes
	if self.Format == "FLT8" {
		return 4 * ROWS_PER_PATTERN * 4
	}
	return self.ChannelCount * ROWS_PER_PATTERN * 4
}


func (self *Modfile) count_patterns(table []byte) int {	// As stored in the file
	highest := 0
	for _, val := range table {
		highest = max(highest, int(val))
	}
	if self.Format == "FLT8" {
		return (highest / 2 + 1) * 2
	}
	return highest + 1
}


func merge_pattern_pairs(modfile *Modfile) {

	// In FLT8 files, each 8 channel pattern is stored as two consecutive 4 channel ones, and
	// the table refers to them by the first one's number.

	var merged []*Pattern

	for n := 0; n + 1 < len(modfile.Patterns); n += 2 {
		pattern := modfile.Patterns[n]
		for i := range pattern.Lines {
			pattern.Lines[i] = append(pattern.Lines[i], modfile.Patterns[n + 1].Lines[i]...)
		}
		merged = append(merged, pattern)
	}

	modfile.Patterns = merged

	for n := range modfile.Table {
		modfile.Table[n] /= 2
	}
}


func get_format(data []byte) (format string, channels int, samples int) {

	// Look for known format strings at location 1080 (decimal). Note that the sample
	// counts returned are 1 too high because they include the abstract sample 0.

	if len(data) >= 1084 {

		format = string(data[1080:1084])

		digit := func(n int) int {
			if format[n] >= '0' && format[n] <= '9' {
				return int(format[n] - '0')
			}
			return -1000						// Low enough to make any sum involving it negative
		}

		switch {

		case format == "M.K." || format == "M!K!" || format == "M&K!" || format == "N.T." || format == "FLT4":
			channels = 4

		case format == "OCTA" || format == "OKTA" || format == "CD81" || format == "FLT8":
			channels = 8

		case strings.HasSuffix(format, "CHN"):				// e.g. 6CHN
			channels = digit(0)

		case strings.HasSuffix(format, "CH") || strings.HasSuffix(format, "CN"):		// e.g. 12CH
			channels = digit(0) * 10 + digit(1)

		case strings.HasPrefix(format, "TDZ"):				// e.g. TDZ1
			channels = digit(3)
		}

		if channels > 0 {
			return format, channels, 32
		}
	}

	return "", 4, 16
}


func expected_filesizes(modfile *Modfile, pattern_count int) (int, int) {

	// Only valid to call once the sample metadata has been loaded.
	// Returns 2 values:
	//    - one for a filesize where blank samples have size 0
	//    - one for a filesize where blank samples have size 2

	const (
		TITLE = 20
		SAMPLEMETA = 30
		EXTRAMETA = 2
		TABLE = 128
		FORMAT = 4
	)

	naive := TITLE + SAMPLEMETA * (modfile.SampleCount - 1) + EXTRAMETA + TABLE + pattern_count * modfile.pattern_size()

	if modfile.Format != "" {
		naive += FORMAT
	}

	blank_samples := 0

	for _, sample := range modfile.Samples[1:] {
		naive += sample.Length * 2
		if sample.Length == 0 {
			blank_samples++
		}
	}

	return naive, naive + blank_samples * 2
}


func load_pattern(infile *bytes.Reader, channels int) (*Pattern, error) {

	var err error

	pattern := new(Pattern)

	for i := 0; i < ROWS_PER_PATTERN; i++ {
		line := make([]*Note, channels)
		for ch := 0; ch < channels; ch++ {
			line[ch], err = load_note(infile)
			if err != nil {
				return nil, err
			}
		}
		pattern.Lines = append(pattern.Lines, line)
	}

	return pattern, nil
}


func load_sample_info(infile *bytes.Reader) (*Sample, error) {

	var err error

	sample := new(Sample)

	sample.Name, err = load_string(infile, 22)
	if err != nil {
		return nil, fmt.Errorf("load_sample_info: %v", err)
	}

	sample.Length, err = load_big_endian_16(infile)
	if err != nil {
		return nil, fmt.Errorf("load_sample_info: %v", err)
	}

	finetune, err := infile.ReadByte()
	if err != nil {
		return nil, fmt.Errorf("load_sample_info: %v", err)
	}
	sample.Finetune = signed_nibble(int(finetune & 0x0f))

	volume, err := infile.ReadByte()
	if err != nil {
		return nil, fmt.Errorf("load_sample_info: %v", err)
	}
	sample.Volume = int(volume)

	sample.RepOffset, err = load_big_endian_16(infile)
	if err != nil {
		return nil, fmt.Errorf("load_sample_info: %v", err)
	}

	sample.RepLength, err = load_big_endian_16(infile)
	if err != nil {
		return nil, fmt.Errorf("load_sample_info: %v", err)
	}

	return sample, nil
}


func load_big_endian_16(infile *bytes.Reader) (int, error) {

	var a, b byte
	var err error

	a, err = infile.ReadByte()
	if err != nil {
		return 0, fmt.Errorf("load_big_endian_16: %v", err)
	}

	b, err = infile.ReadByte()
	if err != nil {
		return 0, fmt.Errorf("load_big_endian_16: %v", err)
	}

	return (int(a) << 8) + int(b), nil
}


func load_string(infile *bytes.Reader, length int) (string, error) {
	raw := make([]byte, length)
	_, err := io.ReadFull(infile, raw)
	if err != nil {
		return "", fmt.Errorf("load_string: %v", err)
	}
	return strings.TrimRight(string(raw), "\x00"), nil
}


func load_note(infile *bytes.Reader) (*Note, error) {
	raw := make([]byte, 4)
	_, err := io.ReadFull(infile, raw)
	if err != nil {
		return nil, fmt.Errorf("load_note: %v", err)
	}

	note := new(Note)

	note.Sample = int((raw[0] & 0xf0) | (raw[2] >> 4))		// Make a new byte out of left 4 bits of 1st byte and left 4 bits of 3rd byte
	note.Period = 256 * int(raw[0] & 0x0f) + int(raw[1])	// A 12-bit value comprised of the right 4 bits of 1st byte and all the 2nd byte
	note.Effect = int(raw[2] & 0x0f)						// Value in range 0-15, from the right 4 bits of 3rd byte
	note.Parameter = int(raw[3])							// The 4th byte

	return note, nil
}
