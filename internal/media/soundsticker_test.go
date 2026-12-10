package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"whatsapp-sticker-bot/internal/config"
)

func TestParseSoundStickerCommand(t *testing.T) {
	cases := []struct {
		input   string
		valid   bool
		dur     float64
		warning bool
	}{
		{".sa", true, 5, false},
		{".sa 4", true, 4, false},
		{".SA 2.5", true, 2.5, false},
		{".sa 15", true, 15, false},
		{".sa dur=120 kb=16 vol=2 speed=1.25 fx=bass", true, 120, false},
		{".sa 0.5", false, 0, false},
		{".sa abc", false, 0, false},
		{".sv 5", false, 0, false},
		{"/ssticker 5", false, 0, false},
	}

	for _, tc := range cases {
		res := ParseSoundStickerCommand(tc.input)
		if res.Valid != tc.valid {
			t.Fatalf("input %q: got valid=%v want %v (%+v)", tc.input, res.Valid, tc.valid, res)
		}
		if tc.valid && res.Duration != tc.dur {
			t.Fatalf("input %q: got dur=%v want %v", tc.input, res.Duration, tc.dur)
		}
		if tc.warning != (res.Warning != "") {
			t.Fatalf("input %q: warning mismatch: %q", tc.input, res.Warning)
		}
	}
}

func TestInjectSoundStickerExifWrapsStaticAsAnimated(t *testing.T) {
	rawStatic := makeMinimalVP8(512, 512)
	fakeOgg := append([]byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x01\x13OpusHead\x01\x01\x38\x01\x80\xbb\x00\x00\x00\x00\x00OpusTags"), make([]byte, 20)...)

	meta := BuildSoundStickerMetadata("sm1", "@imagoodppl", nil, fakeOgg)
	if meta.SoundSHA256 != ComputeSoundSHA256(fakeOgg) {
		t.Fatalf("unexpected SoundSHA256: %q", meta.SoundSHA256)
	}
	if meta.PackID == "" || len(meta.Emojis) == 0 {
		t.Fatalf("expected populated PackID and Emojis: %+v", meta)
	}

	// Default 500 KB budget emits 2 ANMF frames for maximum cross-client compatibility
	wrapped, err := InjectSoundStickerExif(rawStatic, meta, 3000)
	if err != nil {
		t.Fatalf("InjectSoundStickerExif failed: %v", err)
	}

	info, err := InspectWebP(wrapped)
	if err != nil {
		t.Fatalf("InspectWebP failed: %v", err)
	}
	if !info.IsAnimated || info.FrameCount != 2 || !info.HasExif || info.Width != 512 || info.Height != 512 {
		t.Fatalf("unexpected wrapped WebP info: %+v", info)
	}
	if info.Metadata == nil || info.Metadata.SoundSHA256 != meta.SoundSHA256 || info.Metadata.PackName != "sm1" {
		t.Fatalf("unexpected round-tripped metadata: %+v", info.Metadata)
	}

	// Tight budget falls back to 1 ANMF frame
	singleFrame, err := InjectSoundStickerExifWithBudget(rawStatic, meta, 3000, 100)
	if err != nil {
		t.Fatalf("InjectSoundStickerExifWithBudget failed: %v", err)
	}
	singleInfo, err := InspectWebP(singleFrame)
	if err != nil {
		t.Fatalf("InspectWebP failed: %v", err)
	}
	if !singleInfo.IsAnimated || singleInfo.FrameCount != 1 {
		t.Fatalf("expected 1-frame fallback under tight budget, got %+v", singleInfo)
	}
}

func TestSoundStickerMediaPipelineWithRealFFmpeg(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found in PATH")
	}
	ffprobePath, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not found in PATH")
	}

	tmpDir := t.TempDir()
	cfg := config.Load(tmpDir)
	cfg.TmpDir = tmpDir
	cfg.FFmpegPath = ffmpegPath
	cfg.FFprobePath = ffprobePath
	proc := NewProcessor(cfg)
	ctx := context.Background()

	// 1. Video WITH audio + non-zero start timestamp offset -> Sound Sticker (Scenario A)
	vidWithAudio := filepath.Join(tmpDir, "with_audio.mp4")
	cmd := exec.CommandContext(ctx, ffmpegPath,
		"-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=400x300:rate=15",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2:sample_rate=44100",
		"-output_ts_offset", "5.5",
		"-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-shortest",
		vidWithAudio,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate video with audio failed: %v\n%s", err, string(out))
	}

	assets, err := proc.ProcessVideoToSoundSticker(ctx, vidWithAudio, 2)
	if err != nil {
		t.Fatalf("ProcessVideoToSoundSticker failed: %v", err)
	}
	if err := ValidateSoundStickerAssets(assets, cfg.MaxSoundStickerWebPBytes, cfg.MaxSoundStickerAudioSize); err != nil {
		t.Fatalf("ValidateSoundStickerAssets failed: %v", err)
	}
	if int64(len(assets.WebPBytes)) > config.DefaultMaxSoundWebPBytes {
		t.Fatalf("expected WebP <= %d bytes, got %d", config.DefaultMaxSoundWebPBytes, len(assets.WebPBytes))
	}
	if assets.Width != 512 || assets.Height != 512 {
		t.Fatalf("expected 512x512, got %dx%d", assets.Width, assets.Height)
	}
	if assets.AudioSeconds < 1 || assets.AudioSeconds > 3 {
		t.Fatalf("unexpected audio seconds: %d", assets.AudioSeconds)
	}
	if len(assets.AudioWaveform) != SoundStickerWaveformBars {
		t.Fatalf("expected %d waveform bars, got %d", SoundStickerWaveformBars, len(assets.AudioWaveform))
	}
	hasSignal := false
	for _, bar := range assets.AudioWaveform {
		if bar > 100 {
			t.Fatalf("waveform bar out of 0..100 range: %d", bar)
		}
		if bar > 0 {
			hasSignal = true
		}
	}
	if !hasSignal {
		t.Fatal("expected non-zero waveform signal for sine wave audio")
	}

	// Verify OGG/Opus audio properties via ffprobe (mono, 48000 Hz, opus codec, normalized start_time ~ 0)
	audProbePath := filepath.Join(tmpDir, "check_audio.ogg")
	if err := os.WriteFile(audProbePath, assets.AudioBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	probeOut, err := exec.CommandContext(ctx, ffprobePath,
		"-v", "error", "-show_streams", "-show_format", "-of", "json", audProbePath,
	).Output()
	if err != nil {
		t.Fatalf("ffprobe on generated ogg failed: %v", err)
	}
	var audStreams struct {
		Streams []struct {
			CodecType  string `json:"codec_type"`
			CodecName  string `json:"codec_name"`
			SampleRate string `json:"sample_rate"`
			Channels   int    `json:"channels"`
			StartTime  string `json:"start_time"`
		} `json:"streams"`
		Format struct {
			StartTime string `json:"start_time"`
		} `json:"format"`
	}
	if err := json.Unmarshal(probeOut, &audStreams); err != nil {
		t.Fatalf("parse audio ffprobe json: %v", err)
	}
	if len(audStreams.Streams) != 1 || audStreams.Streams[0].CodecName != "opus" ||
		audStreams.Streams[0].SampleRate != "48000" || audStreams.Streams[0].Channels != 1 {
		t.Fatalf("unexpected OGG/Opus stream properties: %+v", audStreams.Streams)
	}
	if st, parseErr := strconv.ParseFloat(audStreams.Format.StartTime, 64); parseErr == nil && (st < -0.05 || st > 0.05) {
		t.Fatalf("expected normalized OGG start_time near 0, got %.4f", st)
	}

	// 2. Video WITHOUT audio -> returns ErrNoAudioTrack (Scenario C)
	vidNoAudio := filepath.Join(tmpDir, "silent.mp4")
	cmdSilent := exec.CommandContext(ctx, ffmpegPath,
		"-y",
		"-f", "lavfi", "-i", "testsrc=duration=1:size=320x240:rate=15",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-an",
		vidNoAudio,
	)
	if out, err := cmdSilent.CombinedOutput(); err != nil {
		t.Fatalf("generate silent video failed: %v\n%s", err, string(out))
	}
	if _, err := proc.ProcessVideoToSoundSticker(ctx, vidNoAudio, 2); !errors.Is(err, ErrNoAudioTrack) {
		t.Fatalf("expected ErrNoAudioTrack for silent video, got %v", err)
	}

	// 3. Photo + Audio -> 1-frame Animated WebP + 48kHz Mono OGG/Opus (Scenario B)
	photoPath := filepath.Join(tmpDir, "photo.png")
	img := image.NewRGBA(image.Rect(0, 0, 320, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 320; x++ {
			img.Set(x, y, color.RGBA{R: 50, G: uint8(x % 255), B: 200, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(photoPath, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	wavPath := filepath.Join(tmpDir, "clip.wav")
	cmdWav := exec.CommandContext(ctx, ffmpegPath,
		"-y", "-f", "lavfi", "-i", "sine=frequency=523:duration=1.5:sample_rate=44100",
		"-ac", "2", wavPath,
	)
	if out, err := cmdWav.CombinedOutput(); err != nil {
		t.Fatalf("generate wav failed: %v\n%s", err, string(out))
	}

	photoAssets, err := proc.ProcessPhotoAudioToSoundSticker(ctx, photoPath, wavPath, 10)
	if err != nil {
		t.Fatalf("ProcessPhotoAudioToSoundSticker failed: %v", err)
	}
	if err := ValidateSoundStickerAssets(photoAssets, cfg.MaxSoundStickerWebPBytes, cfg.MaxSoundStickerAudioSize); err != nil {
		t.Fatalf("photo+audio validation failed: %v", err)
	}
	if len(photoAssets.AudioWaveform) != SoundStickerWaveformBars {
		t.Fatalf("expected %d waveform bars for photo+audio, got %d", SoundStickerWaveformBars, len(photoAssets.AudioWaveform))
	}
	photoInfo, err := InspectWebP(photoAssets.WebPBytes)
	if err != nil || photoInfo.FrameCount != 2 {
		t.Fatalf("expected 2-frame animated WebP for photo+audio, got err=%v info=%+v", err, photoInfo)
	}

	// Confirm generated 2-frame animated WebP decodes cleanly via ffprobe
	photoWebpPath := filepath.Join(tmpDir, "photo_ss.webp")
	if err := os.WriteFile(photoWebpPath, photoAssets.WebPBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, ffprobePath,
		"-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height", "-of", "csv=p=0", photoWebpPath,
	).CombinedOutput(); err != nil || string(bytes.TrimSpace(out)) != "512,512" {
		t.Fatalf("ffprobe on 2-frame animated webp failed: err=%v out=%q", err, string(out))
	}

	// 4. Test .sa options: start=, dur > 10s (12s), vol=, kb=, speed=, all fx presets, custom pack/author
	longWav := filepath.Join(tmpDir, "long_clip.wav")
	cmdLongWav := exec.CommandContext(ctx, ffmpegPath,
		"-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=16:sample_rate=44100",
		"-ac", "1", longWav,
	)
	if out, err := cmdLongWav.CombinedOutput(); err != nil {
		t.Fatalf("generate long wav failed: %v\n%s", err, string(out))
	}

	parsedLong := ParseSoundStickerCommand(`.sa start=1 dur=12 vol=2 kb=16 speed=1.25 fx=bass pack="Sound Pack" author=Budi`)
	if !parsedLong.Valid {
		t.Fatalf("ParseSoundStickerCommand failed: %+v", parsedLong)
	}
	longAssets, err := proc.ProcessPhotoAudioToSoundStickerWithOptions(ctx, photoPath, longWav, parsedLong.Options)
	if err != nil {
		t.Fatalf("ProcessPhotoAudioToSoundStickerWithOptions (12s) failed: %v", err)
	}
	if err := ValidateSoundStickerAssets(longAssets, cfg.MaxSoundStickerWebPBytes, cfg.MaxSoundStickerAudioSize); err != nil {
		t.Fatalf("long sound sticker validation failed: %v", err)
	}
	if longAssets.AudioSeconds < 11 {
		t.Fatalf("expected long sound sticker duration >= 11s (supporting >10s), got %ds", longAssets.AudioSeconds)
	}
	if longAssets.Metadata.PackName != "Sound Pack" || longAssets.Metadata.PackPublisher != "Budi" {
		t.Fatalf("expected custom sound sticker pack/author metadata, got %+v", longAssets.Metadata)
	}

	for _, fxName := range []string{"echo", "chipmunk", "robot"} {
		fxOpts := DefaultSoundStickerOptions()
		fxOpts.Duration = 1.5
		fxOpts.FX = fxName
		fxAssets, err := proc.ProcessPhotoAudioToSoundStickerWithOptions(ctx, photoPath, wavPath, fxOpts)
		if err != nil {
			t.Fatalf("sound sticker fx=%s failed: %v", fxName, err)
		}
		if err := ValidateSoundStickerAssets(fxAssets, cfg.MaxSoundStickerWebPBytes, cfg.MaxSoundStickerAudioSize); err != nil {
			t.Fatalf("sound sticker fx=%s validation failed: %v", fxName, err)
		}
	}

	// 5. Corrupted audio -> returns UserError
	badAudio := filepath.Join(tmpDir, "corrupt.ogg")
	if err := os.WriteFile(badAudio, []byte("not-valid-audio-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := proc.ProcessPhotoAudioToSoundSticker(ctx, photoPath, badAudio, 10); err == nil {
		t.Fatal("expected error for corrupted audio")
	}

	// 6. Verify temporary files created during processing were cleaned up (only our test fixture files remain)
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if len(name) >= 3 && name[:3] == "ss_" {
			t.Fatalf("found leaked temporary file: %s", name)
		}
	}
}
