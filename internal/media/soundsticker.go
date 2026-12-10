package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	SoundStickerAudioMimetype = "audio/ogg; codecs=opus"
	DefaultSoundStickerEmoji  = "\U0001F50A"
	SoundStickerWaveformBars  = 64
	soundAudioTimeout         = 45 * time.Second
	ffprobeTimeout            = 15 * time.Second
)

var (
	ErrNoAudioTrack = errors.New("media has no audio stream")
)

type MediaProbeResult struct {
	HasVideo    bool
	HasAudio    bool
	DurationSec float64
}

type SoundStickerAssets struct {
	WebPBytes        []byte
	AudioBytes       []byte
	AudioWaveform    []byte
	Width            uint32
	Height           uint32
	AudioSeconds     uint32
	AudioDurationSec float64
	SoundSHA256      string
	Emojis           []string
	Metadata         StickerMetadata
}

func ValidateOggOpus(data []byte, maxBytes int64) error {
	if len(data) < 36 {
		return errors.New("OGG/Opus output too short")
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return fmt.Errorf("OGG/Opus size (%d bytes) exceeds limit (%d bytes)", len(data), maxBytes)
	}
	if !bytes.HasPrefix(data, []byte("OggS")) {
		return errors.New("audio output missing OggS container signature")
	}
	headerWin := data[:min(len(data), 512)]
	headIdx := bytes.Index(headerWin, []byte("OpusHead"))
	if headIdx < 0 || headIdx+19 > len(headerWin) {
		return errors.New("audio output missing OpusHead header")
	}
	if headerWin[headIdx+8] != 1 {
		return fmt.Errorf("unsupported OpusHead version: %d", headerWin[headIdx+8])
	}
	if headerWin[headIdx+9] < 1 {
		return errors.New("invalid OpusHead channel count")
	}
	if !bytes.Contains(headerWin, []byte("OpusTags")) {
		return errors.New("audio output missing OpusTags header")
	}
	return nil
}

func ValidateSoundStickerAssets(assets *SoundStickerAssets, maxWebPBytes, maxAudioBytes int64) error {
	if assets == nil {
		return errors.New("sound sticker assets are nil")
	}
	if err := ValidateOggOpus(assets.AudioBytes, maxAudioBytes); err != nil {
		return fmt.Errorf("invalid audio component: %w", err)
	}
	if len(assets.WebPBytes) == 0 {
		return errors.New("empty visual WebP component")
	}
	if maxWebPBytes > 0 && int64(len(assets.WebPBytes)) > maxWebPBytes {
		return fmt.Errorf("visual WebP size (%d bytes) exceeds limit (%d bytes)", len(assets.WebPBytes), maxWebPBytes)
	}

	info, err := InspectWebP(assets.WebPBytes)
	if err != nil {
		return fmt.Errorf("invalid visual WebP: %w", err)
	}
	if !info.IsAnimated {
		return errors.New("sound sticker WebP must be animated (ANIM + ANMF)")
	}
	if !info.HasExif || info.Metadata == nil {
		return errors.New("sound sticker WebP missing EXIF metadata")
	}

	expectedHash := ComputeSoundSHA256(assets.AudioBytes)
	if info.Metadata.SoundSHA256 != expectedHash {
		return errors.New("WebP EXIF sound-sha256 does not match OGG/Opus SHA-256")
	}
	if assets.SoundSHA256 != expectedHash {
		return errors.New("asset SoundSHA256 does not match OGG/Opus SHA-256")
	}
	if assets.AudioSeconds == 0 {
		return errors.New("audio duration seconds must be >= 1")
	}
	return nil
}

func (p *Processor) ProbeMedia(ctx context.Context, filePath string) (MediaProbeResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, ffprobeTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, p.cfg.FFprobePath,
		"-v", "error",
		"-show_entries", "stream=codec_type:format=duration",
		"-of", "json",
		filePath,
	)
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) || os.IsNotExist(err) {
			return MediaProbeResult{}, NewUserError("FFprobe tidak ditemukan di sistem. Install ffmpeg/ffprobe atau atur FFPROBE_PATH.")
		}
		return MediaProbeResult{}, fmt.Errorf("ffprobe failed: %w", err)
	}

	var parsed struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return MediaProbeResult{}, fmt.Errorf("parse ffprobe json: %w", err)
	}

	var res MediaProbeResult
	for _, s := range parsed.Streams {
		switch s.CodecType {
		case "video":
			res.HasVideo = true
		case "audio":
			res.HasAudio = true
		}
	}
	if parsed.Format.Duration != "" {
		if d, parseErr := strconv.ParseFloat(strings.TrimSpace(parsed.Format.Duration), 64); parseErr == nil && !math.IsNaN(d) && d > 0 {
			res.DurationSec = d
		}
	}
	return res, nil
}

func buildAudioFilter(targetDur float64, knownDuration bool, opts SoundStickerOptions) string {
	const fadeSec = 0.008
	filters := []string{"aresample=48000:first_pts=0"}

	switch opts.FX {
	case "bass":
		filters = append(filters, "bass=g=12:f=110:w=0.6")
	case "echo":
		filters = append(filters, "aecho=0.8:0.88:120:0.45")
	case "chipmunk":
		filters = append(filters, "asetrate=48000*1.45,atempo=0.6897,aresample=48000")
	case "robot":
		filters = append(filters, "afftfilt=real='hypot(re,im)*sin(0)':imag='hypot(re,im)*cos(0)'")
	}

	if opts.Speed > 0 && opts.Speed != 1.0 {
		filters = append(filters, fmt.Sprintf("atempo=%.4f", opts.Speed))
	}
	if opts.Volume > 0 && opts.Volume != 1.0 {
		filters = append(filters, fmt.Sprintf("volume=%.4f", opts.Volume))
	}
	if opts.Volume > 1.0 || opts.FX == "bass" {
		filters = append(filters, "alimiter=limit=0.95")
	}

	if targetDur > fadeSec*3 {
		filters = append(filters, fmt.Sprintf("afade=t=in:st=0:d=%.4f", fadeSec))
		if knownDuration {
			fadeOutStart := math.Max(0, targetDur-fadeSec)
			filters = append(filters, fmt.Sprintf("afade=t=out:st=%.4f:d=%.4f", fadeOutStart, fadeSec))
		}
	}
	return strings.Join(filters, ",")
}

func normalizeSoundOptions(opts SoundStickerOptions) SoundStickerOptions {
	if opts.Start < 0 {
		opts.Start = 0
	}
	if opts.Duration <= 0 {
		opts.Duration = 5
	}
	if opts.Volume <= 0 {
		opts.Volume = 1
	}
	if opts.BitrateKbps < 8 || opts.BitrateKbps > 64 {
		opts.BitrateKbps = 24
	}
	if opts.Speed <= 0 {
		opts.Speed = 1
	}
	return opts
}

func findWAVDataRange(f *os.File) (int64, int64, error) {
	var riffHdr [12]byte
	if _, err := io.ReadFull(f, riffHdr[:]); err != nil {
		return 0, 0, err
	}
	if string(riffHdr[0:4]) != "RIFF" || string(riffHdr[8:12]) != "WAVE" {
		return 0, 0, errors.New("not a RIFF WAVE file")
	}

	var offset int64 = 12
	var chunkHdr [8]byte
	for {
		if _, err := io.ReadFull(f, chunkHdr[:]); err != nil {
			return 0, 0, err
		}
		id := string(chunkHdr[0:4])
		size := int64(binary.LittleEndian.Uint32(chunkHdr[4:8]))
		dataOffset := offset + 8
		if id == "data" {
			return dataOffset, size, nil
		}
		next := dataOffset + size
		if size%2 == 1 {
			next++
		}
		if _, err := f.Seek(next, io.SeekStart); err != nil {
			return 0, 0, err
		}
		offset = next
	}
}

// computeWaveformFromWAV streams 16-bit PCM samples directly from a WAV file using a fixed
// 32 KB buffer so the full WAV file is never loaded into RAM.
func computeWaveformFromWAV(wavPath string, bars int) []byte {
	if bars <= 0 {
		bars = SoundStickerWaveformBars
	}
	f, err := os.Open(wavPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	dataOffset, dataSize, err := findWAVDataRange(f)
	if err != nil || dataSize < 2 {
		return nil
	}
	if st, statErr := f.Stat(); statErr == nil && dataOffset+dataSize > st.Size() {
		dataSize = st.Size() - dataOffset
	}
	totalSamples := dataSize / 2
	if totalSamples <= 0 {
		return nil
	}

	perBar := totalSamples / int64(bars)
	if perBar < 1 {
		perBar = 1
	}

	sums := make([]float64, bars)
	counts := make([]int64, bars)
	buf := make([]byte, 32*1024)
	var sampleIdx int64
	remaining := totalSamples * 2
	var carry byte
	hasCarry := false

	for remaining > 0 {
		toRead := int64(len(buf))
		if toRead > remaining {
			toRead = remaining
		}
		n, readErr := f.Read(buf[:toRead])
		if n > 0 {
			remaining -= int64(n)
			pos := 0
			if hasCarry {
				sample := int16(binary.LittleEndian.Uint16([]byte{carry, buf[0]}))
				bar := int(sampleIdx / perBar)
				if bar >= bars {
					bar = bars - 1
				}
				if sample < 0 {
					sums[bar] += float64(-int32(sample))
				} else {
					sums[bar] += float64(sample)
				}
				counts[bar]++
				sampleIdx++
				pos = 1
				hasCarry = false
			}
			for pos+1 < n {
				sample := int16(binary.LittleEndian.Uint16(buf[pos : pos+2]))
				bar := int(sampleIdx / perBar)
				if bar >= bars {
					bar = bars - 1
				}
				if sample < 0 {
					sums[bar] += float64(-int32(sample))
				} else {
					sums[bar] += float64(sample)
				}
				counts[bar]++
				sampleIdx++
				pos += 2
			}
			if pos < n {
				carry = buf[pos]
				hasCarry = true
			}
		}
		if readErr != nil {
			break
		}
	}

	out := make([]byte, bars)
	levels := make([]float64, bars)
	var peak float64
	for i := 0; i < bars; i++ {
		if counts[i] > 0 {
			avg := sums[i] / float64(counts[i])
			levels[i] = avg
			if avg > peak {
				peak = avg
			}
		}
	}
	if peak <= 0 {
		return out
	}
	for i, lvl := range levels {
		val := int(math.Round((lvl / peak) * 100))
		if val < 0 {
			val = 0
		}
		if val > 100 {
			val = 100
		}
		out[i] = byte(val)
	}
	return out
}

// ProcessVideoToSoundSticker converts a video with audio using default sound sticker options.
func (p *Processor) ProcessVideoToSoundSticker(ctx context.Context, videoPath string, maxDuration float64) (*SoundStickerAssets, error) {
	opts := DefaultSoundStickerOptions()
	if maxDuration > 0 {
		opts.Duration = maxDuration
	}
	return p.ProcessVideoToSoundStickerWithOptions(ctx, videoPath, opts)
}

// ProcessVideoToSoundStickerWithOptions decodes a video with audio in a single FFmpeg pass
// to generate visual.webp and normalized 48 kHz mono PCM audio, then encodes OGG/Opus + waveform,
// embeds sound-sha256 EXIF, and validates both attachments.
// Returns ErrNoAudioTrack when the video has no audio stream so the caller can fall back to
// a standard animated sticker.
func (p *Processor) ProcessVideoToSoundStickerWithOptions(ctx context.Context, videoPath string, opts SoundStickerOptions) (*SoundStickerAssets, error) {
	opts = normalizeSoundOptions(opts)
	var assets *SoundStickerAssets
	err := p.submitJob(ctx, "sound_sticker_video", fileSizeBytes(videoPath), func(runCtx context.Context) (int64, error) {
		probe, err := p.ProbeMedia(runCtx, videoPath)
		if err != nil {
			return 0, err
		}
		if err := p.validateInputDuration(probe.DurationSec); err != nil {
			return 0, err
		}
		if opts.Start > 0 && probe.DurationSec > 0 && opts.Start >= probe.DurationSec {
			return 0, NewUserError("Titik start melebihi durasi video.")
		}
		if !probe.HasAudio {
			return 0, ErrNoAudioTrack
		}
		if !probe.HasVideo {
			return 0, NewUserError("Video tidak memiliki stream visual yang valid.")
		}

		targetDur := opts.Duration
		if probe.DurationSec > 0 {
			remaining := (probe.DurationSec - opts.Start) / opts.Speed
			if remaining > 0 && remaining < targetDur {
				targetDur = remaining
			}
		}
		if targetDur < 0.2 {
			targetDur = 0.2
		}

		// Keep animated visual loop <= 10s so long audio sound stickers (>10s) stay within 500 KB visual budget.
		visDur := targetDur
		if visDur > 10 {
			visDur = 10
		}

		webpOut := p.TempFilePath("ss_vid_vis", ".webp")
		wavOut := p.TempFilePath("ss_vid_pcm", ".wav")
		defer SafeRemove(webpOut)
		defer SafeRemove(wavOut)

		audDurStr := strconv.FormatFloat(targetDur, 'f', 3, 64)
		visDurStr := strconv.FormatFloat(visDur, 'f', 3, 64)
		size := p.cfg.StickerSize
		var vfParts []string
		if opts.Speed != 1.0 {
			vfParts = append(vfParts, fmt.Sprintf("setpts=PTS/%.4f", opts.Speed))
		}
		vfParts = append(vfParts, fmt.Sprintf(
			"scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,fps=15,format=rgba",
			size, size, size, size,
		))
		scaleFilter := strings.Join(vfParts, ",")
		audioFilter := buildAudioFilter(targetDur, probe.DurationSec > 0, opts)

		// Single decode pass producing animated WebP and normalized 48 kHz mono PCM WAV.
		dualArgs := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
		if opts.Start > 0 {
			dualArgs = append(dualArgs, "-ss", formatFFmpegSec(opts.Start))
		}
		dualArgs = append(dualArgs,
			"-i", videoPath,
			// Visual output
			"-map", "0:v:0",
			"-t", visDurStr,
			"-vf", scaleFilter,
			"-c:v", "libwebp_anim",
			"-lossless", "0",
			"-compression_level", "3",
			"-q:v", "55",
			"-loop", "0",
			"-an",
			"-map_metadata", "-1",
			webpOut,
			// Normalized PCM audio output (eliminates MP4 edit-list / negative start_pts quirks)
			"-map", "0:a:0",
			"-t", audDurStr,
			"-vn",
			"-af", audioFilter,
			"-ar", "48000",
			"-ac", "1",
			"-c:a", "pcm_s16le",
			"-map_metadata", "-1",
			"-f", "wav",
			wavOut,
		)

		if err := p.runFFmpeg(runCtx, dualArgs, animatedFFmpegTimeout); err != nil {
			return 0, err
		}

		waveform := computeWaveformFromWAV(wavOut, SoundStickerWaveformBars)
		audioBytes, actualAudDur, err := p.encodeWAVToOpus(runCtx, wavOut, targetDur, opts.BitrateKbps)
		if err != nil {
			return 0, err
		}
		// Release intermediate WAV as soon as Opus encoding finishes.
		SafeRemove(wavOut)

		emojis := []string{DefaultSoundStickerEmoji}
		packName, packPub := p.resolvePackMeta(opts.Pack, opts.Author)
		meta := BuildSoundStickerMetadata(packName, packPub, emojis, audioBytes)

		rawWebP, err := os.ReadFile(webpOut)
		if err != nil {
			return 0, err
		}
		SafeRemove(webpOut)

		finalWebP, err := p.finalizeVideoWebPUnderLimit(runCtx, videoPath, rawWebP, opts.Start, opts.Speed, visDur, meta)
		if err != nil {
			return 0, err
		}

		info, err := InspectWebP(finalWebP)
		if err != nil {
			return 0, err
		}
		seconds := uint32(math.Max(1, math.Round(actualAudDur)))
		built := &SoundStickerAssets{
			WebPBytes:        finalWebP,
			AudioBytes:       audioBytes,
			AudioWaveform:    waveform,
			Width:            info.Width,
			Height:           info.Height,
			AudioSeconds:     seconds,
			AudioDurationSec: actualAudDur,
			SoundSHA256:      meta.SoundSHA256,
			Emojis:           emojis,
			Metadata:         meta,
		}
		if err := ValidateSoundStickerAssets(built, p.cfg.MaxSoundStickerWebPBytes, p.cfg.MaxSoundStickerAudioSize); err != nil {
			return 0, err
		}
		assets = built
		return int64(len(built.WebPBytes) + len(built.AudioBytes)), nil
	})
	if err != nil {
		return nil, err
	}
	return assets, nil
}

// ProcessPhotoAudioToSoundSticker converts a static photo and audio file using default options.
func (p *Processor) ProcessPhotoAudioToSoundSticker(ctx context.Context, imagePath, audioPath string, maxDuration float64) (*SoundStickerAssets, error) {
	opts := DefaultSoundStickerOptions()
	if maxDuration > 0 {
		opts.Duration = maxDuration
	}
	return p.ProcessPhotoAudioToSoundStickerWithOptions(ctx, imagePath, audioPath, opts)
}

// ProcessPhotoAudioToSoundStickerWithOptions converts a static photo (2-frame animated WebP when within
// budget, contain with transparent background) and an audio file (PCM-normalized mono 48 kHz
// OGG/Opus with start/dur/vol/kb/speed/fx), embeds sound-sha256 EXIF, and validates the combined assets.
// Runs FFmpeg stages sequentially when MediaWorkers <= 1 to respect the 1-process memory limit.
func (p *Processor) ProcessPhotoAudioToSoundStickerWithOptions(ctx context.Context, imagePath, audioPath string, opts SoundStickerOptions) (*SoundStickerAssets, error) {
	opts = normalizeSoundOptions(opts)
	inBytes := fileSizeBytes(imagePath) + fileSizeBytes(audioPath)
	var assets *SoundStickerAssets
	err := p.submitJob(ctx, "sound_sticker_photo_audio", inBytes, func(runCtx context.Context) (int64, error) {
		audProbe, err := p.ProbeMedia(runCtx, audioPath)
		if err != nil {
			return 0, NewUserError("File audio tidak valid atau rusak.")
		}
		if err := p.validateInputDuration(audProbe.DurationSec); err != nil {
			return 0, err
		}
		if opts.Start > 0 && audProbe.DurationSec > 0 && opts.Start >= audProbe.DurationSec {
			return 0, NewUserError("Titik start melebihi durasi audio.")
		}
		if !audProbe.HasAudio {
			return 0, NewUserError("File audio tidak memiliki track suara.")
		}

		targetDur := opts.Duration
		if audProbe.DurationSec > 0 {
			remaining := (audProbe.DurationSec - opts.Start) / opts.Speed
			if remaining > 0 && remaining < targetDur {
				targetDur = remaining
			}
		}
		if targetDur < 0.2 {
			targetDur = 0.2
		}

		var (
			rawWebP    []byte
			imgErr     error
			audioBytes []byte
			waveform   []byte
			audDur     float64
			audErr     error
		)

		if p.cfg.MediaWorkers > 1 {
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				rawWebP, imgErr = p.encodePhotoForSoundSticker(runCtx, imagePath)
			}()
			go func() {
				defer wg.Done()
				audioBytes, waveform, audDur, audErr = p.encodeAudioToOpus(runCtx, audioPath, targetDur, audProbe.DurationSec > 0, opts)
			}()
			wg.Wait()
		} else {
			audioBytes, waveform, audDur, audErr = p.encodeAudioToOpus(runCtx, audioPath, targetDur, audProbe.DurationSec > 0, opts)
			if audErr == nil {
				rawWebP, imgErr = p.encodePhotoForSoundSticker(runCtx, imagePath)
			}
		}

		if audErr != nil {
			return 0, audErr
		}
		if imgErr != nil {
			return 0, imgErr
		}

		emojis := []string{DefaultSoundStickerEmoji}
		packName, packPub := p.resolvePackMeta(opts.Pack, opts.Author)
		meta := BuildSoundStickerMetadata(packName, packPub, emojis, audioBytes)

		animDurMs := int(math.Round(audDur * 1000))
		if animDurMs < 500 {
			animDurMs = 500
		}
		if animDurMs > 10_000 {
			animDurMs = 10_000
		}

		finalWebP, err := InjectSoundStickerExifWithBudget(rawWebP, meta, animDurMs, p.cfg.MaxSoundStickerWebPBytes)
		if err != nil {
			return 0, err
		}
		if int64(len(finalWebP)) > p.cfg.MaxSoundStickerWebPBytes {
			finalWebP, err = p.encodePhotoWithExifUnderLimit(runCtx, imagePath, meta, animDurMs)
			if err != nil {
				return 0, err
			}
		}

		info, err := InspectWebP(finalWebP)
		if err != nil {
			return 0, err
		}
		seconds := uint32(math.Max(1, math.Round(audDur)))
		built := &SoundStickerAssets{
			WebPBytes:        finalWebP,
			AudioBytes:       audioBytes,
			AudioWaveform:    waveform,
			Width:            info.Width,
			Height:           info.Height,
			AudioSeconds:     seconds,
			AudioDurationSec: audDur,
			SoundSHA256:      meta.SoundSHA256,
			Emojis:           emojis,
			Metadata:         meta,
		}
		if err := ValidateSoundStickerAssets(built, p.cfg.MaxSoundStickerWebPBytes, p.cfg.MaxSoundStickerAudioSize); err != nil {
			return 0, err
		}
		assets = built
		return int64(len(built.WebPBytes) + len(built.AudioBytes)), nil
	})
	if err != nil {
		return nil, err
	}
	return assets, nil
}

func (p *Processor) encodePhotoForSoundSticker(ctx context.Context, imagePath string) ([]byte, error) {
	outPath := p.TempFilePath("ss_img_vis", ".webp")
	defer SafeRemove(outPath)

	size := p.cfg.StickerSize
	// Preserve original aspect ratio with transparent padding (contain).
	vf := fmt.Sprintf(
		"scale=%d:%d:force_original_aspect_ratio=decrease,format=rgba,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=0x00000000",
		size, size, size, size,
	)
	args := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
	args = append(args,
		"-i", imagePath,
		"-vf", vf,
		"-c:v", "libwebp",
		"-lossless", "0",
		"-q:v", "82",
		"-frames:v", "1",
		"-map_metadata", "-1",
		outPath,
	)
	if err := p.runFFmpeg(ctx, args, staticFFmpegTimeout); err != nil {
		return nil, err
	}
	if _, err := assertValidOutput(outPath, "Gagal memproses gambar untuk Sound Sticker."); err != nil {
		return nil, err
	}
	return os.ReadFile(outPath)
}

func (p *Processor) encodePhotoWithExifUnderLimit(ctx context.Context, imagePath string, meta StickerMetadata, animDurMs int) ([]byte, error) {
	outPath := p.TempFilePath("ss_img_vis_q", ".webp")
	defer SafeRemove(outPath)

	size := p.cfg.StickerSize
	vf := fmt.Sprintf(
		"scale=%d:%d:force_original_aspect_ratio=decrease,format=rgba,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=0x00000000",
		size, size, size, size,
	)
	for _, q := range []int{65, 50, 35, 20, 12} {
		args := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
		args = append(args,
			"-i", imagePath,
			"-vf", vf,
			"-c:v", "libwebp",
			"-lossless", "0",
			"-q:v", strconv.Itoa(q),
			"-frames:v", "1",
			"-map_metadata", "-1",
			outPath,
		)
		if err := p.runFFmpeg(ctx, args, staticFFmpegTimeout); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			return nil, err
		}
		withExif, err := InjectSoundStickerExifWithBudget(raw, meta, animDurMs, p.cfg.MaxSoundStickerWebPBytes)
		if err != nil {
			return nil, err
		}
		if int64(len(withExif)) <= p.cfg.MaxSoundStickerWebPBytes {
			return withExif, nil
		}
	}
	return nil, NewUserError("Gambar terlalu besar untuk dijadikan Sound Sticker.")
}

func (p *Processor) encodeAudioToOpus(ctx context.Context, inputPath string, targetDur float64, knownDuration bool, opts SoundStickerOptions) ([]byte, []byte, float64, error) {
	wavOut := p.TempFilePath("ss_aud_pcm", ".wav")
	defer SafeRemove(wavOut)

	durStr := strconv.FormatFloat(targetDur, 'f', 3, 64)
	audioFilter := buildAudioFilter(targetDur, knownDuration, opts)
	wavArgs := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
	if opts.Start > 0 {
		wavArgs = append(wavArgs, "-ss", formatFFmpegSec(opts.Start))
	}
	wavArgs = append(wavArgs,
		"-i", inputPath,
		"-t", durStr,
		"-vn", "-map", "0:a:0",
		"-af", audioFilter,
		"-ar", "48000", "-ac", "1",
		"-c:a", "pcm_s16le",
		"-map_metadata", "-1",
		"-f", "wav",
		wavOut,
	)
	if err := p.runFFmpeg(ctx, wavArgs, soundAudioTimeout); err != nil {
		return nil, nil, 0, err
	}

	waveform := computeWaveformFromWAV(wavOut, SoundStickerWaveformBars)
	oggBytes, actualDur, err := p.encodeWAVToOpus(ctx, wavOut, targetDur, opts.BitrateKbps)
	if err != nil {
		return nil, nil, 0, err
	}
	return oggBytes, waveform, actualDur, nil
}

func (p *Processor) encodeWAVToOpus(ctx context.Context, wavPath string, targetDur float64, initialBitrateKbps int) ([]byte, float64, error) {
	audioOut := p.TempFilePath("ss_aud", ".ogg")
	defer SafeRemove(audioOut)

	if initialBitrateKbps < 8 || initialBitrateKbps > 64 {
		initialBitrateKbps = 24
	}
	bitrates := []int{initialBitrateKbps}
	for _, fallback := range []int{32, 24, 16, 12, 8} {
		if fallback < bitrates[len(bitrates)-1] {
			bitrates = append(bitrates, fallback)
		}
	}

	for _, kbps := range bitrates {
		app := "audio"
		if kbps < 20 {
			app = "voip"
		}
		args := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
		args = append(args,
			"-i", wavPath,
			"-vn",
			"-ar", "48000", "-ac", "1",
			"-c:a", "libopus",
			"-b:a", fmt.Sprintf("%dk", kbps),
			"-vbr", "on",
			"-application", app,
			"-map_metadata", "-1",
			"-f", "ogg",
			audioOut,
		)
		if err := p.runFFmpeg(ctx, args, soundAudioTimeout); err != nil {
			return nil, 0, err
		}
		data, err := os.ReadFile(audioOut)
		if err != nil {
			return nil, 0, err
		}
		if err := ValidateOggOpus(data, p.cfg.MaxSoundStickerAudioSize); err == nil {
			actualDur := targetDur
			if pr, prErr := p.ProbeMedia(ctx, audioOut); prErr == nil && pr.DurationSec > 0 {
				actualDur = pr.DurationSec
			}
			return data, actualDur, nil
		}
	}
	return nil, 0, NewUserError("Audio terlalu besar untuk dijadikan Sound Sticker (maks 950 KB). Coba turunkan dur= atau kb=.")
}

func (p *Processor) finalizeVideoWebPUnderLimit(ctx context.Context, videoPath string, initialWebP []byte, startSec, speed, targetDur float64, meta StickerMetadata) ([]byte, error) {
	animDurMs := int(math.Round(targetDur * 1000))
	if animDurMs < 500 {
		animDurMs = 500
	}
	if animDurMs > 10_000 {
		animDurMs = 10_000
	}
	if withExif, err := InjectSoundStickerExifWithBudget(initialWebP, meta, animDurMs, p.cfg.MaxSoundStickerWebPBytes); err == nil &&
		int64(len(withExif)) <= p.cfg.MaxSoundStickerWebPBytes {
		return withExif, nil
	}

	tmpOut := p.TempFilePath("ss_vid_step", ".webp")
	defer SafeRemove(tmpOut)

	durStr := strconv.FormatFloat(targetDur, 'f', 3, 64)
	presets := [][3]int{
		{512, 12, 45},
		{512, 10, 35},
		{512, 8, 25},
		{512, 6, 18},
		{384, 8, 25},
		{256, 8, 20},
	}

	for _, pr := range presets {
		side, fps, q := pr[0], pr[1], pr[2]
		var vfParts []string
		if speed > 0 && speed != 1.0 {
			vfParts = append(vfParts, fmt.Sprintf("setpts=PTS/%.4f", speed))
		}
		vfParts = append(vfParts, fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,fps=%d,format=rgba", side, side, side, side, fps))
		vf := strings.Join(vfParts, ",")
		args := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
		if startSec > 0 {
			args = append(args, "-ss", formatFFmpegSec(startSec))
		}
		args = append(args,
			"-i", videoPath,
			"-t", durStr,
			"-an",
			"-vf", vf,
			"-c:v", "libwebp_anim",
			"-lossless", "0",
			"-compression_level", "3",
			"-q:v", strconv.Itoa(q),
			"-loop", "0",
			"-map_metadata", "-1",
			tmpOut,
		)
		if err := p.runFFmpeg(ctx, args, animatedFFmpegTimeout); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(tmpOut)
		if err != nil {
			return nil, err
		}
		withExif, err := InjectSoundStickerExifWithBudget(raw, meta, animDurMs, p.cfg.MaxSoundStickerWebPBytes)
		if err != nil {
			return nil, err
		}
		if int64(len(withExif)) <= p.cfg.MaxSoundStickerWebPBytes {
			return withExif, nil
		}
	}

	// Final fallback: extract a single crisp thumbnail frame at startSec wrapped as animated WebP.
	thumbOut := p.TempFilePath("ss_vid_thumb", ".webp")
	defer SafeRemove(thumbOut)
	size := p.cfg.StickerSize
	thumbArgs := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
	if startSec > 0 {
		thumbArgs = append(thumbArgs, "-ss", formatFFmpegSec(startSec))
	}
	thumbArgs = append(thumbArgs,
		"-i", videoPath,
		"-frames:v", "1",
		"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,format=rgba", size, size, size, size),
		"-c:v", "libwebp",
		"-lossless", "0",
		"-q:v", "75",
		"-map_metadata", "-1",
		thumbOut,
	)
	if err := p.runFFmpeg(ctx, thumbArgs, staticFFmpegTimeout); err == nil {
		if rawThumb, readErr := os.ReadFile(thumbOut); readErr == nil {
			if withExif, exifErr := InjectSoundStickerExifWithBudget(rawThumb, meta, animDurMs, p.cfg.MaxSoundStickerWebPBytes); exifErr == nil &&
				int64(len(withExif)) <= p.cfg.MaxSoundStickerWebPBytes {
				return withExif, nil
			}
		}
	}

	return nil, NewUserError("Video terlalu besar untuk dijadikan Sound Sticker. Coba durasi lebih pendek.")
}
