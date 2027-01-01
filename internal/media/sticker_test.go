package media

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"whatsapp-sticker-bot/internal/config"
)

func TestParseVStickerCommand(t *testing.T) {
	cases := []struct {
		input   string
		valid   bool
		dur     float64
		warning bool
		errSub  string
	}{
		{".sv", true, 5, false, ""},
		{"  .SV  ", true, 5, false, ""},
		{".sv 7", true, 7, false, ""},
		{".sv 2.5", true, 2.5, false, ""},
		{".sv 20", true, 15, true, ""},
		{".sv 0.5", false, 0, false, "minimal 1 detik"},
		{".sv 0", false, 0, false, "minimal 1 detik"},
		{".sv abc", false, 0, false, "Format salah"},
		{".sv 5 extra", false, 0, false, "Format salah"},
		{".sv -2", false, 0, false, "Format salah"},
		{".s", false, 0, false, "Format salah"},
		{"/vsticker", false, 0, false, "Format salah"},
	}

	for _, tc := range cases {
		res := ParseVStickerCommand(tc.input)
		if res.Valid != tc.valid {
			t.Fatalf("input %q: got valid=%v, want %v (res=%+v)", tc.input, res.Valid, tc.valid, res)
		}
		if tc.valid && res.Duration != tc.dur {
			t.Fatalf("input %q: got dur=%v, want %v", tc.input, res.Duration, tc.dur)
		}
		if tc.warning && res.Warning == "" {
			t.Fatalf("input %q: expected warning", tc.input)
		}
		if !tc.warning && res.Warning != "" {
			t.Fatalf("input %q: unexpected warning %q", tc.input, res.Warning)
		}
	}
}

func TestConvertImageAndVideoWithRealFFmpeg(t *testing.T) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found in PATH")
	}

	tmpDir := t.TempDir()
	cfg := config.Load(tmpDir)
	cfg.TmpDir = tmpDir
	cfg.FFmpegPath = ffmpegPath

	proc := NewProcessor(cfg)
	ctx := context.Background()

	// 1. Test static image -> WebP sticker + EXIF round-trip
	img := image.NewRGBA(image.Rect(0, 0, 320, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 320; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 255), G: uint8(y % 255), B: 120, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}

	stickerBytes, err := proc.ConvertImageToSticker(ctx, pngBuf.Bytes())
	if err != nil {
		t.Fatalf("ConvertImageToSticker failed: %v", err)
	}
	meta, err := ExtractStickerMetadata(stickerBytes)
	if err != nil {
		t.Fatalf("ExtractStickerMetadata on static image sticker failed: %v", err)
	}
	if meta.PackName != "sm1" || meta.PackPublisher != "@imagoodppl" {
		t.Fatalf("unexpected static sticker metadata: %+v", meta)
	}

	// 2. Generate a synthetic 2-second MP4 with FFmpeg
	sampleMP4 := filepath.Join(tmpDir, "sample.mp4")
	genCmd := exec.CommandContext(ctx, ffmpegPath,
		"-y", "-f", "lavfi", "-i", "testsrc=duration=2:size=320x240:rate=15",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", sampleMP4,
	)
	if out, err := genCmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to generate sample mp4: %v\n%s", err, string(out))
	}

	// 3. Test animated video sticker + EXIF round-trip
	animOut := filepath.Join(tmpDir, "anim.webp")
	if err := proc.ConvertToVideoSticker(ctx, sampleMP4, animOut, 2); err != nil {
		t.Fatalf("ConvertToVideoSticker failed: %v", err)
	}
	rawAnim, err := os.ReadFile(animOut)
	if err != nil {
		t.Fatalf("read anim webp: %v", err)
	}
	withMeta := AddStickerMetadata(rawAnim, cfg.PackName, cfg.PackPublisher)
	animMeta, err := ExtractStickerMetadata(withMeta)
	if err != nil {
		t.Fatalf("ExtractStickerMetadata on animated sticker failed: %v", err)
	}
	if animMeta.PackName != "sm1" || animMeta.PackPublisher != "@imagoodppl" {
		t.Fatalf("unexpected animated sticker metadata: %+v", animMeta)
	}

	// 4. Test static first-frame video sticker
	staticOut := filepath.Join(tmpDir, "static_vid.webp")
	if err := proc.ConvertToStaticSticker(ctx, sampleMP4, staticOut); err != nil {
		t.Fatalf("ConvertToStaticSticker failed: %v", err)
	}
	rawStatic, err := os.ReadFile(staticOut)
	if err != nil {
		t.Fatalf("read static video webp: %v", err)
	}
	staticWithMeta := AddStickerMetadata(rawStatic, cfg.PackName, cfg.PackPublisher)
	staticMeta, err := ExtractStickerMetadata(staticWithMeta)
	if err != nil {
		t.Fatalf("ExtractStickerMetadata on static video sticker failed: %v", err)
	}
	if staticMeta.PackName != "sm1" {
		t.Fatalf("unexpected static video sticker metadata: %+v", staticMeta)
	}

	// 5. Verify ffprobe decodes the EXIF-injected static and animated WebP cleanly as 512x512
	if ffprobePath, err := exec.LookPath("ffprobe"); err == nil {
		checks := []struct {
			name string
			data []byte
			want []string
		}{
			{"static_exif.webp", stickerBytes, []string{"webp,512,512"}},
			{"anim_exif.webp", withMeta, []string{"webp,512,512", "webp_anim,512,512"}},
		}
		for _, chk := range checks {
			p := filepath.Join(tmpDir, chk.name)
			if err := os.WriteFile(p, chk.data, 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.CommandContext(ctx, ffprobePath,
				"-v", "error", "-select_streams", "v:0",
				"-show_entries", "stream=codec_name,width,height",
				"-of", "csv=p=0", p,
			).CombinedOutput()
			if err != nil {
				t.Fatalf("ffprobe failed on %s: %v (%s)", chk.name, err, string(out))
			}
			got := string(bytes.TrimSpace(out))
			matched := false
			for _, w := range chk.want {
				if got == w {
					matched = true
					break
				}
			}
			if !matched {
				t.Fatalf("ffprobe on %s: got %q, want one of %v", chk.name, got, chk.want)
			}
		}
	}

	// 6. Test contain fit mode (transparent padding)
	cfgContain := cfg
	cfgContain.StickerFit = "contain"
	procContain := NewProcessor(cfgContain)
	containBytes, err := procContain.ConvertImageToSticker(ctx, pngBuf.Bytes())
	if err != nil {
		t.Fatalf("ConvertImageToSticker (contain) failed: %v", err)
	}
	containMeta, err := ExtractStickerMetadata(containBytes)
	if err != nil || containMeta.PackName != "sm1" {
		t.Fatalf("contain sticker metadata invalid: %+v err=%v", containMeta, err)
	}

	// 7. Test .s full argument pipeline: fit=circle, bg=white, nobg=1, flip=h, rot=90, q=80, custom pack/author
	imgParsed := ParseImageStickerCommand(`.s fit=circle bg=white nobg=1 flip=h rot=90 q=80 pack="Meme Indo" author=Budi`)
	if !imgParsed.Valid {
		t.Fatalf("ParseImageStickerCommand failed: %+v", imgParsed)
	}
	circleBytes, err := proc.ConvertImageToStickerWithOptions(ctx, pngBuf.Bytes(), imgParsed.Options)
	if err != nil {
		t.Fatalf("ConvertImageToStickerWithOptions failed: %v", err)
	}
	circleInfo, err := InspectWebP(circleBytes)
	if err != nil || circleInfo.Width != 512 || circleInfo.Height != 512 || circleInfo.Metadata == nil {
		t.Fatalf("unexpected circle WebP info: %+v err=%v", circleInfo, err)
	}
	if circleInfo.Metadata.PackName != "Meme Indo" || circleInfo.Metadata.PackPublisher != "Budi" {
		t.Fatalf("expected custom pack/author metadata, got %+v", circleInfo.Metadata)
	}

	// 8. Test .sv full argument pipeline: start=0.5 dur=1.2 fps=10 fit=full speed=1.5 q=35 under 500 KB
	vidParsed := ParseVStickerCommand(`.sv start=0.5 dur=1.2 fps=10 fit=full speed=1.5 q=35`)
	if !vidParsed.Valid {
		t.Fatalf("ParseVStickerCommand failed: %+v", vidParsed)
	}
	advAnimOut := filepath.Join(tmpDir, "anim_args.webp")
	if err := proc.ConvertToVideoStickerWithOptions(ctx, sampleMP4, advAnimOut, vidParsed.Options); err != nil {
		t.Fatalf("ConvertToVideoStickerWithOptions failed: %v", err)
	}
	advStat, err := os.Stat(advAnimOut)
	if err != nil || advStat.Size() == 0 || advStat.Size() > config.DefaultMaxAnimatedStickerBytes {
		t.Fatalf("expected animated sticker in (0, %d] bytes, got size=%d err=%v", config.DefaultMaxAnimatedStickerBytes, advStat.Size(), err)
	}
}

func TestVideoScaleFilterAndQualityLadder(t *testing.T) {
	crop := videoScaleFilter(512, 15, "crop", 1)
	if !bytes.Contains([]byte(crop), []byte("flags=lanczos+accurate_rnd+full_chroma_int")) || !bytes.Contains([]byte(crop), []byte("format=yuv420p")) {
		t.Fatalf("unexpected crop filter: %s", crop)
	}
	full := videoScaleFilter(512, 12, "full", 1.5)
	if !bytes.Contains([]byte(full), []byte("flags=lanczos+accurate_rnd+full_chroma_int")) || !bytes.Contains([]byte(full), []byte("format=yuva420p")) || !bytes.Contains([]byte(full), []byte("setpts=PTS/1.5000")) {
		t.Fatalf("unexpected full filter: %s", full)
	}

	ladder := buildVideoQualityLadder(15, 72)
	if len(ladder) < 5 || ladder[0].fps != 15 || ladder[0].qv != 72 || ladder[1].fps != 15 || ladder[1].qv != 64 {
		t.Fatalf("expected gradual q step-down before fps drop, got %+v", ladder)
	}

	capped := buildVideoQualityLadder(10, 40)
	for _, step := range capped {
		if step.fps > 10 || step.qv > 40 {
			t.Fatalf("ladder exceeded user cap (fps=10, q=40): %+v", capped)
		}
	}
}
