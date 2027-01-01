package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"whatsapp-sticker-bot/internal/config"
)

const (
	animatedFFmpegTimeout = 90 * time.Second
	staticFFmpegTimeout   = 30 * time.Second
	maxFFmpegOutputBytes  = 256 * 1024
)

type UserError struct {
	Message string
}

func (e *UserError) Error() string {
	return e.Message
}

func NewUserError(msg string) error {
	return &UserError{Message: msg}
}

func IsUserError(err error) (string, bool) {
	var ue *UserError
	if errors.As(err, &ue) {
		return ue.Message, true
	}
	return "", false
}

type OpMetrics struct {
	Operation          string
	Duration           time.Duration
	InBytes            int64
	OutBytes           int64
	FFmpegCPUTime      time.Duration
	FFmpegPeakRSSBytes uint64
	Err                error
}

type jobPerf struct {
	cpuNs   atomic.Int64
	peakRSS atomic.Uint64
}

type jobPerfKey struct{}

func withJobPerf(ctx context.Context) (context.Context, *jobPerf) {
	jp := &jobPerf{}
	return context.WithValue(ctx, jobPerfKey{}, jp), jp
}

func recordChildPerf(ctx context.Context, ps *os.ProcessState) {
	if ps == nil {
		return
	}
	jp, ok := ctx.Value(jobPerfKey{}).(*jobPerf)
	if !ok || jp == nil {
		return
	}
	cpu := ps.UserTime() + ps.SystemTime()
	if cpu > 0 {
		jp.cpuNs.Add(int64(cpu))
	}
	if rss := childPeakRSSBytes(ps); rss > 0 {
		for {
			prev := jp.peakRSS.Load()
			if rss <= prev || jp.peakRSS.CompareAndSwap(prev, rss) {
				break
			}
		}
	}
}

type Processor struct {
	cfg      config.Config
	pool     *WorkerPool
	onOpDone func(OpMetrics)
}

func NewProcessor(cfg config.Config) *Processor {
	_ = config.EnsureDir(cfg.TmpDir)
	workers := cfg.MediaWorkers
	if workers <= 0 {
		workers = cfg.MaxConcurrentFFmpeg
	}
	if workers <= 0 {
		workers = config.DefaultMediaWorkers
	}
	maxQueue := cfg.MediaQueueMaxSize
	if maxQueue <= 0 {
		maxQueue = config.DefaultMediaQueueMaxSize
	}
	return &Processor{
		cfg:  cfg,
		pool: NewWorkerPool(workers, maxQueue),
	}
}

func (p *Processor) SetMetricsHook(fn func(OpMetrics)) {
	p.onOpDone = fn
}

func (p *Processor) Stats() PoolStats {
	if p.pool == nil {
		return PoolStats{}
	}
	return p.pool.Stats()
}

func (p *Processor) Close(ctx context.Context) error {
	if p.pool == nil {
		return nil
	}
	return p.pool.Shutdown(ctx)
}

func (p *Processor) submitJob(ctx context.Context, op string, inBytes int64, fn func(context.Context) (int64, error)) error {
	start := time.Now()
	var outBytes int64
	var jp *jobPerf
	err := p.pool.Submit(ctx, func(runCtx context.Context) error {
		perfCtx, perf := withJobPerf(runCtx)
		jp = perf
		var runErr error
		outBytes, runErr = fn(perfCtx)
		return runErr
	})
	if p.onOpDone != nil {
		var cpuTime time.Duration
		var childRSS uint64
		if jp != nil {
			cpuTime = time.Duration(jp.cpuNs.Load())
			childRSS = jp.peakRSS.Load()
		}
		p.onOpDone(OpMetrics{
			Operation:          op,
			Duration:           time.Since(start),
			InBytes:            inBytes,
			OutBytes:           outBytes,
			FFmpegCPUTime:      cpuTime,
			FFmpegPeakRSSBytes: childRSS,
			Err:                err,
		})
	}
	return err
}

func (p *Processor) ffmpegThreadArgs() []string {
	threads := p.cfg.FFmpegThreads
	if threads <= 0 {
		threads = config.DefaultFFmpegThreads
	}
	t := strconv.Itoa(threads)
	return []string{"-threads", t, "-filter_threads", t}
}

func (p *Processor) validateInputDuration(durSec float64) error {
	if p.cfg.MaxMediaDurationSec > 0 && durSec > float64(p.cfg.MaxMediaDurationSec) {
		return NewUserError(fmt.Sprintf("Durasi media terlalu panjang (maks %d detik).", p.cfg.MaxMediaDurationSec))
	}
	return nil
}

func fileSizeBytes(path string) int64 {
	if info, err := os.Stat(path); err == nil {
		return info.Size()
	}
	return 0
}

func (p *Processor) TempFilePath(prefix, ext string) string {
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	name := fmt.Sprintf("%s_%d_%s%s", prefix, time.Now().UnixMilli(), hex.EncodeToString(rnd[:]), ext)
	return filepath.Join(p.cfg.TmpDir, name)
}

func (p *Processor) resolvePackMeta(pack, author string) (string, string) {
	packName := strings.TrimSpace(pack)
	if packName == "" {
		packName = p.cfg.PackName
	}
	packPub := strings.TrimSpace(author)
	if packPub == "" {
		packPub = p.cfg.PackPublisher
	}
	return packName, packPub
}

func (p *Processor) buildImageStickerFFmpegArgs(inputPath, outPath string, opts ImageStickerOptions) []string {
	size := p.cfg.StickerSize
	if size <= 0 {
		size = config.DefaultStickerSize
	}
	q := opts.Quality
	if q < 1 || q > 100 {
		q = p.cfg.StickerQuality
		if q < 1 || q > 100 {
			q = config.DefaultStickerQuality
		}
	}
	fit := strings.ToLower(strings.TrimSpace(opts.Fit))
	if fit == "" {
		fit = strings.ToLower(strings.TrimSpace(p.cfg.StickerFit))
	}
	if fit == "" {
		fit = "crop"
	}

	var pre []string
	switch opts.Rot {
	case 90:
		pre = append(pre, "transpose=1")
	case 180:
		pre = append(pre, "hflip", "vflip")
	case 270:
		pre = append(pre, "transpose=2")
	}
	switch opts.Flip {
	case "h":
		pre = append(pre, "hflip")
	case "v":
		pre = append(pre, "vflip")
	}

	var fitChain string
	switch fit {
	case "full", "contain":
		fitChain = fmt.Sprintf(
			"scale=%d:%d:force_original_aspect_ratio=decrease,format=rgba,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=0x00000000",
			size, size, size, size,
		)
	case "fill":
		fitChain = fmt.Sprintf("scale=%d:%d,format=rgba", size, size)
	default: // crop, circle
		fitChain = fmt.Sprintf(
			"scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,format=rgba",
			size, size, size, size,
		)
	}
	pre = append(pre, fitChain)
	fgChain := strings.Join(pre, ",")

	const circleFilter = "geq=r='r(X,Y)':g='g(X,Y)':b='b(X,Y)':a='alpha(X,Y)*clip(min(W,H)/2-hypot(X-W/2+0.5,Y-H/2+0.5),0,1)'"

	args := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
	args = append(args, "-i", inputPath)

	if opts.BG != "" {
		post := "overlay=shortest=1:format=auto,format=rgba"
		if fit == "circle" {
			post += "," + circleFilter
		}
		fc := fmt.Sprintf(
			"[0:v]%s[fg];color=c=%s:s=%dx%d:d=1,format=rgba[bg];[bg][fg]%s[out]",
			fgChain, opts.BG, size, size, post,
		)
		args = append(args, "-filter_complex", fc, "-map", "[out]")
	} else {
		vf := fgChain
		if fit == "circle" {
			vf += "," + circleFilter
		}
		args = append(args, "-vf", vf)
	}

	args = append(args,
		"-c:v", "libwebp",
		"-lossless", "0",
		"-q:v", strconv.Itoa(q),
		"-frames:v", "1",
		"-map_metadata", "-1",
		outPath,
	)
	return args
}

// ConvertImageFileToSticker converts an image on disk directly into a 512x512 WebP sticker
// using default configuration options.
func (p *Processor) ConvertImageFileToSticker(ctx context.Context, inputPath string) ([]byte, error) {
	opts := DefaultImageStickerOptions()
	if p.cfg.StickerFit != "" {
		opts.Fit = p.cfg.StickerFit
	}
	if p.cfg.StickerQuality > 0 {
		opts.Quality = p.cfg.StickerQuality
	}
	return p.ConvertImageFileToStickerWithOptions(ctx, inputPath, opts)
}

// ConvertImageFileToStickerWithOptions converts an image on disk into a 512x512 WebP sticker
// honoring fit, bg, nobg, flip, rot, q, pack, and author options.
func (p *Processor) ConvertImageFileToStickerWithOptions(ctx context.Context, inputPath string, opts ImageStickerOptions) ([]byte, error) {
	if err := config.EnsureDir(p.cfg.TmpDir); err != nil {
		return nil, err
	}
	var result []byte
	err := p.submitJob(ctx, "image_sticker", fileSizeBytes(inputPath), func(runCtx context.Context) (int64, error) {
		workInput := inputPath
		if opts.NoBG {
			nobgPath := p.TempFilePath("nobg_out", ".png")
			defer SafeRemove(nobgPath)
			if err := p.removeBackground(runCtx, inputPath, nobgPath); err != nil {
				return 0, err
			}
			workInput = nobgPath
		}

		outPath := p.TempFilePath("img_out", ".webp")
		defer SafeRemove(outPath)

		args := p.buildImageStickerFFmpegArgs(workInput, outPath, opts)
		if err := p.runFFmpeg(runCtx, args, staticFFmpegTimeout); err != nil {
			return 0, err
		}
		if _, err := assertValidOutput(outPath, "failed"); err != nil {
			return 0, err
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			return 0, err
		}
		packName, packPub := p.resolvePackMeta(opts.Pack, opts.Author)
		result = AddStickerMetadata(raw, packName, packPub)
		return int64(len(result)), nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (p *Processor) ConvertImageToSticker(ctx context.Context, imgBytes []byte) ([]byte, error) {
	if err := config.EnsureDir(p.cfg.TmpDir); err != nil {
		return nil, err
	}
	inPath := p.TempFilePath("img_in", ".img")
	defer SafeRemove(inPath)

	if err := os.WriteFile(inPath, imgBytes, 0o600); err != nil {
		return nil, err
	}
	return p.ConvertImageFileToSticker(ctx, inPath)
}

func (p *Processor) ConvertImageToStickerWithOptions(ctx context.Context, imgBytes []byte, opts ImageStickerOptions) ([]byte, error) {
	if err := config.EnsureDir(p.cfg.TmpDir); err != nil {
		return nil, err
	}
	inPath := p.TempFilePath("img_in", ".img")
	defer SafeRemove(inPath)

	if err := os.WriteFile(inPath, imgBytes, 0o600); err != nil {
		return nil, err
	}
	return p.ConvertImageFileToStickerWithOptions(ctx, inPath, opts)
}

func (p *Processor) ConvertToVideoSticker(ctx context.Context, inputPath, outputPath string, duration float64) error {
	opts := DefaultVideoStickerOptions()
	if duration > 0 {
		opts.Duration = duration
	}
	return p.ConvertToVideoStickerWithOptions(ctx, inputPath, outputPath, opts)
}

func (p *Processor) ConvertToVideoStickerWithOptions(ctx context.Context, inputPath, outputPath string, opts VideoStickerOptions) error {
	if opts.Duration <= 0 {
		opts.Duration = 5
	}
	if opts.FPS < 5 || opts.FPS > 24 {
		opts.FPS = 15
	}
	if opts.Fit == "" {
		opts.Fit = "crop"
	}
	if opts.Speed <= 0 {
		opts.Speed = 1
	}
	if opts.Quality < 1 || opts.Quality > 100 {
		opts.Quality = 72
	}

	maxBytes := p.cfg.MaxAnimatedStickerBytes
	if maxBytes <= 0 {
		maxBytes = config.DefaultMaxAnimatedStickerBytes
	}

	return p.submitJob(ctx, "video_sticker", fileSizeBytes(inputPath), func(runCtx context.Context) (int64, error) {
		if probe, err := p.ProbeMedia(runCtx, inputPath); err == nil {
			if durErr := p.validateInputDuration(probe.DurationSec); durErr != nil {
				return 0, durErr
			}
			if opts.Start > 0 && probe.DurationSec > 0 && opts.Start >= probe.DurationSec {
				return 0, NewUserError("Titik start melebihi durasi video.")
			}
		}

		const failMsg = "Gagal membuat stiker video. Coba video lain."
		startFPS, startQ := opts.FPS, opts.Quality
		if opts.Duration > 6 {
			startFPS = min(startFPS, 12)
			startQ = min(startQ, 60)
		}
		attempts := buildVideoQualityLadder(startFPS, startQ)

		var size int64
		for _, att := range attempts {
			if err := p.encodeAnimatedWebP(runCtx, inputPath, outputPath, opts, att.fps, att.qv); err != nil {
				return 0, err
			}
			var err error
			size, err = assertValidOutput(outputPath, failMsg)
			if err != nil {
				return 0, err
			}
			if size <= maxBytes {
				return size, nil
			}
		}
		return 0, NewUserError("Video terlalu besar (>500 KB) untuk dijadikan stiker. Coba turunkan dur=, fps=, atau q=.")
	})
}

func (p *Processor) ConvertToStaticSticker(ctx context.Context, inputPath, outputPath string) error {
	return p.ConvertToStaticStickerWithOptions(ctx, inputPath, outputPath, DefaultImageStickerOptions())
}

func (p *Processor) ConvertToStaticStickerWithOptions(ctx context.Context, inputPath, outputPath string, opts ImageStickerOptions) error {
	return p.submitJob(ctx, "video_static_sticker", fileSizeBytes(inputPath), func(runCtx context.Context) (int64, error) {
		if probe, err := p.ProbeMedia(runCtx, inputPath); err == nil {
			if durErr := p.validateInputDuration(probe.DurationSec); durErr != nil {
				return 0, durErr
			}
		}

		framePath := p.TempFilePath("vsticker_frame", ".png")
		defer SafeRemove(framePath)

		frameArgs := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
		frameArgs = append(frameArgs, "-i", inputPath, "-frames:v", "1", framePath)
		if err := p.runFFmpeg(runCtx, frameArgs, staticFFmpegTimeout); err != nil {
			return 0, err
		}
		if _, err := assertValidOutput(framePath, "Gagal membuat stiker. Coba video lain."); err != nil {
			return 0, err
		}

		workInput := framePath
		if opts.NoBG {
			nobgPath := p.TempFilePath("vsticker_nobg", ".png")
			defer SafeRemove(nobgPath)
			if err := p.removeBackground(runCtx, framePath, nobgPath); err != nil {
				return 0, err
			}
			workInput = nobgPath
		}

		args := p.buildImageStickerFFmpegArgs(workInput, outputPath, opts)
		if err := p.runFFmpeg(runCtx, args, staticFFmpegTimeout); err != nil {
			return 0, err
		}
		return assertValidOutput(outputPath, "Gagal membuat stiker. Coba video lain.")
	})
}

func formatFFmpegSec(sec float64) string {
	return strconv.FormatFloat(sec, 'f', -1, 64)
}

type videoPassCfg struct {
	fps int
	qv  int
}

// buildVideoQualityLadder steps down in 3-4 measured passes to avoid slow 7-pass retries
// while never exceeding the user-specified fps or q ceilings.
func buildVideoQualityLadder(userFPS, userQ int) []videoPassCfg {
	attempts := []videoPassCfg{{fps: userFPS, qv: userQ}}
	candidates := []videoPassCfg{
		{fps: min(userFPS, 12), qv: min(userQ, 55)},
		{fps: min(userFPS, 10), qv: min(userQ, 38)},
		{fps: min(userFPS, 8), qv: min(userQ, 28)},
	}
	for _, cand := range candidates {
		prev := attempts[len(attempts)-1]
		if cand.fps < prev.fps || cand.qv < prev.qv {
			attempts = append(attempts, cand)
		}
	}
	return attempts
}

func videoScaleFilter(size, fps int, fit string, speed float64) string {
	var vfParts []string
	if speed > 0 && speed != 1.0 {
		vfParts = append(vfParts, fmt.Sprintf("setpts=PTS/%.4f", speed))
	}
	if fit == "full" || fit == "contain" {
		vfParts = append(vfParts, fmt.Sprintf(
			"scale=%d:%d:force_original_aspect_ratio=decrease:flags=lanczos+accurate_rnd+full_chroma_int,format=yuva420p,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=0x00000000,fps=%d",
			size, size, size, size, fps,
		))
	} else {
		vfParts = append(vfParts, fmt.Sprintf(
			"scale=%d:%d:force_original_aspect_ratio=increase:flags=lanczos+accurate_rnd+full_chroma_int,crop=%d:%d,fps=%d,format=yuv420p",
			size, size, size, size, fps,
		))
	}
	return strings.Join(vfParts, ",")
}

func (p *Processor) encodeAnimatedWebP(ctx context.Context, inputPath, outputPath string, opts VideoStickerOptions, fps, qv int) error {
	size := p.cfg.StickerSize
	if size <= 0 {
		size = config.DefaultStickerSize
	}

	scaleFilter := videoScaleFilter(size, fps, opts.Fit, opts.Speed)
	durStr := formatFFmpegSec(opts.Duration)

	buildArgs := func(encoder string) []string {
		args := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
		if opts.Start > 0 {
			args = append(args, "-ss", formatFFmpegSec(opts.Start))
		}
		args = append(args,
			"-i", inputPath,
			"-t", durStr,
			"-vf", scaleFilter,
			"-c:v", encoder,
			"-lossless", "0",
			"-compression_level", "2",
			"-preset", "default",
			"-q:v", strconv.Itoa(qv),
			"-loop", "0",
			"-an",
			"-map_metadata", "-1",
			outputPath,
		)
		return args
	}

	err := p.runFFmpeg(ctx, buildArgs("libwebp_anim"), animatedFFmpegTimeout)
	if err == nil {
		return nil
	}
	if _, isUser := IsUserError(err); isUser {
		return err
	}
	errText := err.Error()
	if !strings.Contains(errText, "Unknown encoder") &&
		!strings.Contains(errText, "Encoder not found") &&
		!strings.Contains(errText, "libwebp") {
		return err
	}

	return p.runFFmpeg(ctx, buildArgs("libwebp"), animatedFFmpegTimeout)
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (lb *limitedBuffer) Write(p []byte) (int, error) {
	rem := lb.max - lb.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			lb.buf.Write(p[:rem])
		} else {
			lb.buf.Write(p)
		}
	}
	return len(p), nil
}

func (p *Processor) runFFmpeg(ctx context.Context, args []string, timeout time.Duration) error {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, p.cfg.FFmpegPath, args...)
	var stderr limitedBuffer
	stderr.max = maxFFmpegOutputBytes
	cmd.Stderr = &stderr

	err := cmd.Run()
	recordChildPerf(ctx, cmd.ProcessState)
	if err == nil {
		return nil
	}
	if errors.Is(err, exec.ErrNotFound) || os.IsNotExist(err) {
		return NewUserError("FFmpeg tidak ditemukan di sistem. Install ffmpeg atau atur FFMPEG_PATH.")
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return NewUserError("Konversi timeout. Coba video yang lebih pendek.")
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	return fmt.Errorf("ffmpeg failed: %w: %s", err, strings.TrimSpace(stderr.buf.String()))
}

func assertValidOutput(outputPath, failureMessage string) (int64, error) {
	info, err := os.Stat(outputPath)
	if err != nil || info.Size() == 0 {
		return 0, NewUserError(failureMessage)
	}
	return info.Size(), nil
}

func SafeRemove(path string) {
	if path == "" {
		return
	}
	_ = os.Remove(path)
}
