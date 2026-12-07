package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

var vstickerRegex = regexp.MustCompile(`^/vsticker(?:\s+(\d+(?:\.\d+)?))?$`)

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

type VStickerParseResult struct {
	Valid    bool
	Duration float64
	Warning  string
	Error    string
}

func ParseVStickerCommand(body string) VStickerParseResult {
	const formatErr = "Format salah. Gunakan: /vsticker atau /vsticker [detik]"
	trimmed := strings.ToLower(strings.TrimSpace(body))
	parts := strings.Fields(trimmed)
	if len(parts) == 0 || parts[0] != "/vsticker" {
		return VStickerParseResult{Valid: false, Error: formatErr}
	}
	if len(parts) == 1 {
		return VStickerParseResult{Valid: true, Duration: 10}
	}
	if len(parts) > 2 || !vstickerRegex.MatchString(trimmed) {
		return VStickerParseResult{Valid: false, Error: formatErr}
	}

	duration, err := strconv.ParseFloat(parts[1], 64)
	if err != nil || math.IsNaN(duration) || math.IsInf(duration, 0) {
		return VStickerParseResult{Valid: false, Error: formatErr}
	}
	if duration < 1 {
		return VStickerParseResult{Valid: false, Error: "Durasi minimal 1 detik."}
	}
	if duration > 10 {
		return VStickerParseResult{
			Valid:    true,
			Duration: 10,
			Warning:  "Durasi maksimal 10 detik. Menggunakan 10 detik pertama.",
		}
	}
	return VStickerParseResult{Valid: true, Duration: duration}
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

// ConvertImageFileToSticker converts an image on disk directly into a 512x512 WebP sticker
// with EXIF metadata without loading the full source image into memory.
func (p *Processor) ConvertImageFileToSticker(ctx context.Context, inputPath string) ([]byte, error) {
	if err := config.EnsureDir(p.cfg.TmpDir); err != nil {
		return nil, err
	}
	var result []byte
	err := p.submitJob(ctx, "image_sticker", fileSizeBytes(inputPath), func(runCtx context.Context) (int64, error) {
		outPath := p.TempFilePath("img_out", ".webp")
		defer SafeRemove(outPath)

		size := p.cfg.StickerSize
		vf := fmt.Sprintf("scale=%d:%d", size, size)
		if p.cfg.StickerFit == "contain" {
			vf = fmt.Sprintf(
				"scale=%d:%d:force_original_aspect_ratio=decrease,format=rgba,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=0x00000000",
				size, size, size, size,
			)
		}

		args := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
		args = append(args,
			"-i", inputPath,
			"-vf", vf,
			"-c:v", "libwebp",
			"-lossless", "0",
			"-q:v", strconv.Itoa(p.cfg.StickerQuality),
			"-frames:v", "1",
			outPath,
		)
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
		result = AddStickerMetadata(raw, p.cfg.PackName, p.cfg.PackPublisher)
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

func (p *Processor) ConvertToVideoSticker(ctx context.Context, inputPath, outputPath string, duration float64) error {
	return p.submitJob(ctx, "video_sticker", fileSizeBytes(inputPath), func(runCtx context.Context) (int64, error) {
		if probe, err := p.ProbeMedia(runCtx, inputPath); err == nil {
			if durErr := p.validateInputDuration(probe.DurationSec); durErr != nil {
				return 0, durErr
			}
		}

		const failMsg = "Gagal membuat stiker video. Coba video lain."
		if err := p.encodeAnimatedWebP(runCtx, inputPath, outputPath, duration, 15, 60); err != nil {
			return 0, err
		}
		size, err := assertValidOutput(outputPath, failMsg)
		if err != nil {
			return 0, err
		}

		if size > p.cfg.MaxStickerBytes {
			if err := p.encodeAnimatedWebP(runCtx, inputPath, outputPath, duration, 10, 45); err != nil {
				return 0, err
			}
			size, err = assertValidOutput(outputPath, failMsg)
			if err != nil {
				return 0, err
			}
			if size > p.cfg.MaxStickerBytes {
				return 0, NewUserError("Video terlalu besar untuk dijadikan stiker. Coba video yang lebih pendek.")
			}
		}
		return size, nil
	})
}

func (p *Processor) ConvertToStaticSticker(ctx context.Context, inputPath, outputPath string) error {
	return p.submitJob(ctx, "video_static_sticker", fileSizeBytes(inputPath), func(runCtx context.Context) (int64, error) {
		if probe, err := p.ProbeMedia(runCtx, inputPath); err == nil {
			if durErr := p.validateInputDuration(probe.DurationSec); durErr != nil {
				return 0, durErr
			}
		}

		size := p.cfg.StickerSize
		args := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
		args = append(args,
			"-i", inputPath,
			"-vframes", "1",
			"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d", size, size, size, size),
			outputPath,
		)
		if err := p.runFFmpeg(runCtx, args, staticFFmpegTimeout); err != nil {
			return 0, err
		}
		return assertValidOutput(outputPath, "Gagal membuat stiker. Coba video lain.")
	})
}

func (p *Processor) encodeAnimatedWebP(ctx context.Context, inputPath, outputPath string, duration float64, fps, qv int) error {
	size := p.cfg.StickerSize
	scaleFilter := fmt.Sprintf(
		"scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,fps=%d",
		size, size, size, size, fps,
	)
	durStr := strconv.FormatFloat(duration, 'f', -1, 64)

	primaryArgs := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
	primaryArgs = append(primaryArgs,
		"-i", inputPath,
		"-t", durStr,
		"-vf", scaleFilter,
		"-c:v", "libwebp_anim",
		"-lossless", "0",
		"-compression_level", "3",
		"-q:v", strconv.Itoa(qv),
		"-loop", "0",
		"-an",
		"-map_metadata", "-1",
		outputPath,
	)

	err := p.runFFmpeg(ctx, primaryArgs, animatedFFmpegTimeout)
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

	fallbackArgs := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
	fallbackArgs = append(fallbackArgs,
		"-i", inputPath,
		"-t", durStr,
		"-vf", scaleFilter,
		"-c:v", "libwebp",
		"-lossless", "0",
		"-compression_level", "3",
		"-q:v", strconv.Itoa(qv),
		"-loop", "0",
		"-an",
		"-map_metadata", "-1",
		outputPath,
	)
	return p.runFFmpeg(ctx, fallbackArgs, animatedFFmpegTimeout)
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
