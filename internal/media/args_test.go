package media

import (
	"strings"
	"testing"
)

func TestParseImageStickerCommand(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		res := ParseImageStickerCommand(".s")
		if !res.Valid {
			t.Fatalf("expected valid, got err=%q", res.Error)
		}
		o := res.Options
		if o.Fit != "crop" || o.BG != "" || o.NoBG || o.Flip != "" || o.Rot != 0 || o.Quality != 90 || o.Pack != "" || o.Author != "" {
			t.Fatalf("unexpected defaults: %+v", o)
		}
	})

	t.Run("all options with quotes and smart quotes", func(t *testing.T) {
		res := ParseImageStickerCommand(`.S fit=circle bg=#abc nobg=on flip=h rot=270 q=80 pack="Meme Indo" author=“Budi Santoso”`)
		if !res.Valid {
			t.Fatalf("expected valid, got err=%q", res.Error)
		}
		o := res.Options
		if o.Fit != "circle" || o.BG != "0xAABBCC" || !o.NoBG || o.Flip != "h" || o.Rot != 270 || o.Quality != 80 {
			t.Fatalf("unexpected image options: %+v", o)
		}
		if o.Pack != "Meme Indo" || o.Author != "Budi Santoso" {
			t.Fatalf("expected preserved pack/author case and spaces, got pack=%q author=%q", o.Pack, o.Author)
		}
	})

	t.Run("bg presets and nobg variants", func(t *testing.T) {
		res := ParseImageStickerCommand(`.s fit=full bg=white nobg=true flip=v rot=90 pack=Meme_Indo author=Budi`)
		if !res.Valid {
			t.Fatalf("expected valid, got err=%q", res.Error)
		}
		if res.Options.Fit != "full" || res.Options.BG != "0xFFFFFF" || !res.Options.NoBG || res.Options.Flip != "v" || res.Options.Rot != 90 {
			t.Fatalf("unexpected options: %+v", res.Options)
		}
		res2 := ParseImageStickerCommand(`.s bg=black nobg=0`)
		if !res2.Valid || res2.Options.BG != "0x000000" || res2.Options.NoBG {
			t.Fatalf("unexpected res2: %+v", res2)
		}
		res3 := ParseImageStickerCommand(`.s bg=none nobg=1`)
		if !res3.Valid || res3.Options.BG != "" || !res3.Options.NoBG {
			t.Fatalf("unexpected res3: %+v", res3)
		}
	})

	invalidCases := []struct {
		in  string
		sub string
	}{
		{`.s fit=stretch`, "fit"},
		{`.s bg=rainbow`, "bg"},
		{`.s bg=#12`, "bg"},
		{`.s nobg=maybe`, "nobg"},
		{`.s flip=x`, "flip"},
		{`.s rot=45`, "rot"},
		{`.s q=0`, "q"},
		{`.s q=101`, "q"},
		{`.s unknown=1`, "tidak dikenal"},
		{`.s pack="unclosed`, "tanda kutip"},
		{`.s bareword`, "tidak valid"},
	}
	for _, tc := range invalidCases {
		res := ParseImageStickerCommand(tc.in)
		if res.Valid || !strings.Contains(strings.ToLower(res.Error), strings.ToLower(tc.sub)) {
			t.Fatalf("input %q: expected error containing %q, got %+v", tc.in, tc.sub, res)
		}
	}
}

func TestParseVideoStickerCommandArguments(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		res := ParseVStickerCommand(".sv")
		if !res.Valid {
			t.Fatalf("expected valid, got err=%q", res.Error)
		}
		o := res.Options
		if o.Start != 0 || o.Duration != 5 || o.FPS != 15 || o.Fit != "crop" || o.Speed != 1 || o.Quality != 50 {
			t.Fatalf("unexpected defaults: %+v", o)
		}
	})

	t.Run("all options", func(t *testing.T) {
		res := ParseVStickerCommand(`.sv start=01:15 dur=7 fps=10 fit=full speed=1.5 q=35 pack="Clip Lucu" author=Dewa`)
		if !res.Valid {
			t.Fatalf("expected valid, got err=%q", res.Error)
		}
		o := res.Options
		if o.Start != 75 || o.Duration != 7 || o.FPS != 10 || o.Fit != "full" || o.Speed != 1.5 || o.Quality != 35 || o.Pack != "Clip Lucu" || o.Author != "Dewa" {
			t.Fatalf("unexpected options: %+v", o)
		}
	})

	t.Run("hh:mm:ss start and clamping dur > 15", func(t *testing.T) {
		res := ParseVStickerCommand(`.sv start=00:01:02.5 dur=20`)
		if !res.Valid || res.Options.Start != 62.5 || res.Options.Duration != 15 || res.Warning == "" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	invalidCases := []string{
		`.sv start=01:90`,
		`.sv start=-5`,
		`.sv dur=0.5`,
		`.sv fps=4`,
		`.sv fps=25`,
		`.sv fit=circle`,
		`.sv speed=0.4`,
		`.sv speed=3.5`,
		`.sv q=0`,
		`.sv q=101`,
		`.sv foo=bar`,
	}
	for _, in := range invalidCases {
		if res := ParseVStickerCommand(in); res.Valid {
			t.Fatalf("expected %q to be rejected, got %+v", in, res)
		}
	}
}

func TestParseSoundStickerCommandArguments(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		res := ParseSoundStickerCommand(".sa")
		if !res.Valid {
			t.Fatalf("expected valid, got err=%q", res.Error)
		}
		o := res.Options
		if o.Start != 0 || o.Duration != 5 || o.Volume != 1 || o.BitrateKbps != 24 || o.Speed != 1 || o.FX != "" {
			t.Fatalf("unexpected defaults: %+v", o)
		}
	})

	t.Run("all options including long dur > 10", func(t *testing.T) {
		res := ParseSoundStickerCommand(`.sa start=00:45 dur=120 vol=2 kb=16 speed=1.25 fx=chipmunk pack="Sound Meme" author=Budi`)
		if !res.Valid {
			t.Fatalf("expected valid, got err=%q", res.Error)
		}
		o := res.Options
		if o.Start != 45 || o.Duration != 120 || o.Volume != 2 || o.BitrateKbps != 16 || o.Speed != 1.25 || o.FX != "chipmunk" || o.Pack != "Sound Meme" || o.Author != "Budi" {
			t.Fatalf("unexpected options: %+v", o)
		}
	})

	t.Run("merge options preserves step 1 and overrides explicit step 2", func(t *testing.T) {
		step1 := ParseSoundStickerCommand(`.sa start=10 dur=15 fx=bass pack="Pack1"`)
		step2 := ParseSoundStickerCommand(`.sa vol=2 author=Budi`)
		merged := MergeSoundStickerOptions(step1.Options, step2.Options, step2.Explicit)
		if merged.Start != 10 || merged.Duration != 15 || merged.FX != "bass" || merged.Pack != "Pack1" || merged.Volume != 2 || merged.Author != "Budi" {
			t.Fatalf("unexpected merged options: %+v", merged)
		}
	})

	invalidCases := []string{
		`.sa start=bad`,
		`.sa dur=0.5`,
		`.sa vol=0.4`,
		`.sa vol=5.5`,
		`.sa kb=7`,
		`.sa kb=65`,
		`.sa speed=0.4`,
		`.sa speed=2.5`,
		`.sa fx=reverb`,
		`.sa unknown=1`,
	}
	for _, in := range invalidCases {
		if res := ParseSoundStickerCommand(in); res.Valid {
			t.Fatalf("expected %q to be rejected, got %+v", in, res)
		}
	}
}
