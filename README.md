# mod_to_wav

Converts Amiga-style MOD music files to WAV. (Not XM, S3M or IT.)

## Building

With [Go](https://go.dev/) installed, run this in the repo folder:

```
go build
```

## Usage

```
mod_to_wav song.mod                  # Creates song.mod.wav
mod_to_wav -o output.wav song.mod
mod_to_wav *.mod
mod_to_wav -v song.mod               # Also print all the patterns
```

## Features

* Reads ordinary 4 channel files, the 1 to 32 channel files made by various PC trackers, 8 channel Startrekker files, and early 15 sample files.
* Implements every ProTracker 2 effect except the ones below.
* Tries to match ProTracker's behaviour, except when the file obviously came from a PC tracker.
* Stops when the song loops, with a short fadeout.

## Not implemented

* `E0x` (hardware filter), `E8x` (Karplus-Strong) and `EFx` (invert loop).
* The different meanings that some effects had in the very earliest (Ultimate Soundtracker) files.
* "VBlank" timing, where `Fxx` always sets the speed and never the tempo.
