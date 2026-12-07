package bot

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"whatsapp-sticker-bot/internal/config"
	"whatsapp-sticker-bot/internal/hygiene"
	"whatsapp-sticker-bot/internal/media"
	"whatsapp-sticker-bot/internal/monitor"
	"whatsapp-sticker-bot/internal/outbox"
	"whatsapp-sticker-bot/internal/ratelimit"
	"whatsapp-sticker-bot/internal/scheduler"
)

func makeDMMessageForChat(chatUser, id string, msg *waE2E.Message) *events.Message {
	jid := types.NewJID(chatUser, types.DefaultUserServer)
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     jid,
				Sender:   jid,
				IsFromMe: false,
				IsGroup:  false,
			},
			ID:        id,
			Timestamp: time.Now(),
		},
		Message: msg,
	}
}

func TestAppStartupCleansStaleTmpAndGracefulShutdown(t *testing.T) {
	tmpRoot := t.TempDir()
	cfg := config.Load(tmpRoot)
	cfg.ResourceMonitorEnabled = true
	cfg.ResourceLogInterval = 50 * time.Millisecond

	// Create a stale temporary file simulating a prior crash
	if err := config.EnsureDir(cfg.TmpDir); err != nil {
		t.Fatal(err)
	}
	staleFile := filepath.Join(cfg.TmpDir, "vsticker_in_stale.mp4")
	if err := os.WriteFile(staleFile, []byte("leftover"), 0o600); err != nil {
		t.Fatal(err)
	}

	app, err := NewApp(context.Background(), cfg, false)
	if err != nil {
		t.Fatalf("NewApp failed: %v", err)
	}
	if _, err := os.Stat(staleFile); !os.IsNotExist(err) {
		t.Fatal("expected stale tmp file to be removed on startup")
	}

	app.monitor.Start(app.ctx)
	time.Sleep(80 * time.Millisecond)
	snap := app.monitor.Capture()
	t.Logf("[Bench][IdleApp] %s", monitor.FormatSnapshot(snap))

	app.Shutdown()
}

func TestMediaProcessingDoesNotBlockUnrelatedChats(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(tmp)
	cfg.MediaWorkers = 1
	cfg.MaxConcurrentChats = 4

	blockMedia := make(chan struct{})
	mediaStarted := make(chan struct{}, 1)

	mm := &mockMessenger{}
	mc := &slowMockConverter{
		mockConverter: mockConverter{dir: tmp},
		started:       mediaStarted,
		release:       blockMedia,
	}
	h := NewHandler(cfg, mm, mc, nil, ratelimit.New(100, time.Minute))
	defer h.Close()

	sched := scheduler.NewBounded[*events.Message](cfg.MaxConcurrentChats, 64, func(_ string, evt *events.Message) {
		h.HandleMessage(context.Background(), evt)
	})

	// Chat A starts a slow video sticker conversion
	sched.Enqueue("628000000001@s.whatsapp.net", makeDMMessageForChat("628000000001", "V1", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String("/vsticker 5")},
	}))
	<-mediaStarted

	// Chat B sends /status while Chat A's media job is still blocked
	bDone := make(chan struct{})
	go func() {
		sched.Enqueue("628000000002@s.whatsapp.net", makeDMMessageForChat("628000000002", "S1", &waE2E.Message{
			Conversation: proto.String("/status"),
		}))
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			mm.mu.Lock()
			got := len(mm.texts)
			mm.mu.Unlock()
			if got > 0 {
				close(bDone)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	select {
	case <-bDone:
	case <-time.After(500 * time.Millisecond):
		close(blockMedia)
		t.Fatal("Chat B /status was blocked by Chat A media processing")
	}

	close(blockMedia)
	sched.Wait()
}

func TestHandlerRejectsOverDurationMediaBeforeDownload(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(tmp)
	cfg.MaxMediaDurationSec = 180

	mm := &mockMessenger{}
	mc := &mockConverter{dir: tmp}
	h := NewHandler(cfg, mm, mc, nil, ratelimit.New(100, time.Minute))
	defer h.Close()

	h.HandleMessage(context.Background(), makeDMMessage("DUR1", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{
			Caption: proto.String("/vsticker 5"),
			Seconds: proto.Uint32(300),
		},
	}))

	if len(mm.texts) != 1 || !strings.Contains(mm.texts[0].text, "maks 180 detik") {
		t.Fatalf("expected duration limit rejection before download, got %+v", mm.texts)
	}
	if len(mm.stickers) != 0 {
		t.Fatalf("expected no sticker produced for over-duration video")
	}
}

type slowMockConverter struct {
	mockConverter
	started chan struct{}
	release chan struct{}
}

func (s *slowMockConverter) ConvertToVideoSticker(ctx context.Context, inputPath, outputPath string, duration float64) error {
	select {
	case s.started <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return s.mockConverter.ConvertToVideoSticker(ctx, inputPath, outputPath, duration)
}

type queuedTestMessenger struct {
	outbox   *outbox.Queue
	mu       sync.Mutex
	sent     map[string][]string
	imgSrc   string
	vidSrc   string
	audSrc   string
	sentSeq  []string
	sentCnt  atomic.Int64
	failOnce atomic.Bool
}

func (m *queuedTestMessenger) MarkRead(ctx context.Context, chat, sender types.JID, msgID types.MessageID) {
}
func (m *queuedTestMessenger) SetPresence(ctx context.Context, chat types.JID, state types.ChatPresence) {
}
func (m *queuedTestMessenger) SendReaction(ctx context.Context, chat, sender types.JID, msgID types.MessageID, reaction string) {
	_ = m.outbox.EnqueueAsync(chat.String(), "reaction", func(sendCtx context.Context, outID types.MessageID) (whatsmeow.SendResponse, error) {
		return whatsmeow.SendResponse{ID: outID}, nil
	})
}
func (m *queuedTestMessenger) SendText(ctx context.Context, chat types.JID, text string, quoted *events.Message) (*hygiene.MessageRef, error) {
	resp, err := m.outbox.Enqueue(ctx, chat.String(), "text", func(sendCtx context.Context, outID types.MessageID) (whatsmeow.SendResponse, error) {
		if m.failOnce.CompareAndSwap(true, false) {
			return whatsmeow.SendResponse{}, whatsmeow.ErrMessageTimedOut
		}
		m.mu.Lock()
		m.sent[chat.String()] = append(m.sent[chat.String()], "text:"+text)
		m.sentSeq = append(m.sentSeq, chat.String()+"|text")
		m.mu.Unlock()
		m.sentCnt.Add(1)
		return whatsmeow.SendResponse{ID: outID, Timestamp: time.Now()}, nil
	})
	if err != nil {
		return nil, err
	}
	return sentRespToRef(chat, resp), nil
}
func (m *queuedTestMessenger) SendSticker(ctx context.Context, chat types.JID, webpBytes []byte, isAnimated bool, quoted *events.Message) (*hygiene.MessageRef, error) {
	resp, err := m.outbox.Enqueue(ctx, chat.String(), "sticker", func(sendCtx context.Context, outID types.MessageID) (whatsmeow.SendResponse, error) {
		m.mu.Lock()
		m.sent[chat.String()] = append(m.sent[chat.String()], fmt.Sprintf("sticker:%t:%d", isAnimated, len(webpBytes)))
		m.sentSeq = append(m.sentSeq, chat.String()+"|sticker")
		m.mu.Unlock()
		m.sentCnt.Add(1)
		return whatsmeow.SendResponse{ID: outID, Timestamp: time.Now()}, nil
	})
	if err != nil {
		return nil, err
	}
	return sentRespToRef(chat, resp), nil
}
func (m *queuedTestMessenger) SendSoundSticker(ctx context.Context, chat types.JID, assets *media.SoundStickerAssets, quoted *events.Message) (*hygiene.MessageRef, error) {
	resp, err := m.outbox.Enqueue(ctx, chat.String(), "sound_sticker", func(sendCtx context.Context, outID types.MessageID) (whatsmeow.SendResponse, error) {
		m.mu.Lock()
		m.sent[chat.String()] = append(m.sent[chat.String()], fmt.Sprintf("ssticker:%d+%d", len(assets.WebPBytes), len(assets.AudioBytes)))
		m.sentSeq = append(m.sentSeq, chat.String()+"|ssticker")
		m.mu.Unlock()
		m.sentCnt.Add(1)
		return whatsmeow.SendResponse{ID: outID, Timestamp: time.Now()}, nil
	})
	if err != nil {
		return nil, err
	}
	return sentRespToRef(chat, resp), nil
}
func (m *queuedTestMessenger) DownloadImage(ctx context.Context, img *waE2E.ImageMessage) ([]byte, error) {
	return os.ReadFile(m.imgSrc)
}
func (m *queuedTestMessenger) DownloadImageToFile(ctx context.Context, img *waE2E.ImageMessage, targetPath string, maxBytes int64) error {
	return copyFile(m.imgSrc, targetPath)
}
func (m *queuedTestMessenger) DownloadAudioToFile(ctx context.Context, aud *waE2E.AudioMessage, targetPath string, maxBytes int64) error {
	return copyFile(m.audSrc, targetPath)
}
func (m *queuedTestMessenger) DownloadVideoToFile(ctx context.Context, vid *waE2E.VideoMessage, targetPath string, maxBytes int64) error {
	return copyFile(m.vidSrc, targetPath)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// TestOptimizationRealisticWorkloadsAndMetrics executes realistic workloads across
// image, video, sound sticker, concurrent media bursts, message throttling, failure recovery,
// and graceful shutdown, logging real measured RAM/RSS/Heap/CPU metrics.
func TestOptimizationRealisticWorkloadsAndMetrics(t *testing.T) {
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
	cfg.TmpDir = filepath.Join(tmpDir, "work_tmp")
	cfg.FFmpegPath = ffmpegPath
	cfg.FFprobePath = ffprobePath
	cfg.MediaWorkers = 1
	cfg.MediaQueueMaxSize = 16
	cfg.FFmpegThreads = 2
	cfg.MaxChatsPerMinute = 200
	cfg.MaxConcurrentChats = 4
	cfg.MessageSendDelay = 20 * time.Millisecond
	cfg.MessageQueueMaxSize = 100
	cfg.MessageSendWorkers = 1
	cfg.ResourceMonitorEnabled = true
	_ = config.EnsureDir(cfg.TmpDir)

	// Prepare realistic media fixtures (1920x1080 PNG, 5s 720p MP4 with audio, 4s WAV audio)
	fixturesDir := filepath.Join(tmpDir, "fixtures")
	_ = config.EnsureDir(fixturesDir)

	imgPath := filepath.Join(fixturesDir, "photo_1080p.png")
	img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	for y := 0; y < 1080; y += 2 {
		for x := 0; x < 1920; x += 2 {
			img.Set(x, y, color.RGBA{R: uint8((x * 3) % 255), G: uint8((y * 5) % 255), B: 140, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(imgPath, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	vidPath := filepath.Join(fixturesDir, "clip_720p_5s.mp4")
	if out, err := exec.Command(ffmpegPath,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=duration=5:size=1280x720:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=5:sample_rate=44100",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-b:a", "128k", "-shortest",
		vidPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("create fixture video failed: %v\n%s", err, string(out))
	}

	audPath := filepath.Join(fixturesDir, "audio_4s.wav")
	if out, err := exec.Command(ffmpegPath,
		"-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "sine=frequency=523:duration=4:sample_rate=44100",
		"-ac", "2", audPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("create fixture audio failed: %v\n%s", err, string(out))
	}

	proc := media.NewProcessor(cfg)
	q := outbox.New(outbox.Config{
		Workers:      cfg.MessageSendWorkers,
		MaxQueueSize: cfg.MessageQueueMaxSize,
		SendDelay:    cfg.MessageSendDelay,
		MaxRetries:   2,
		BaseBackoff:  10 * time.Millisecond,
		MaxBackoff:   50 * time.Millisecond,
	})
	messenger := &queuedTestMessenger{
		outbox: q,
		sent:   make(map[string][]string),
		imgSrc: imgPath,
		vidSrc: vidPath,
		audSrc: audPath,
	}
	handler := NewHandler(cfg, messenger, proc, nil, ratelimit.New(cfg.MaxChatsPerMinute, time.Minute))
	sched := scheduler.NewBounded[*events.Message](cfg.MaxConcurrentChats, cfg.IncomingQueueMaxSize, func(_ string, evt *events.Message) {
		handler.HandleMessage(context.Background(), evt)
	})
	mon := monitor.New(true, time.Minute, monitor.Sources{
		MediaStats:    proc.Stats,
		OutboxStats:   q.Stats,
		IncomingStats: sched.Stats,
	})
	proc.SetMetricsHook(mon.LogMediaOp)

	// 1. Idle measurement
	runtime.GC()
	idleSnap := mon.Capture()
	t.Logf("[Bench][1-Idle] %s", monitor.FormatSnapshot(idleSnap))

	// 2. Normal incoming/outgoing message workload (36 messages across 6 chats, with 1 simulated transient send failure)
	messenger.failOnce.Store(true)
	for c := 1; c <= 6; c++ {
		chatNum := fmt.Sprintf("62811111000%d", c)
		for m := 1; m <= 6; m++ {
			cmdText := "/status"
			if m%2 == 0 {
				cmdText = "/help"
			}
			sched.Enqueue(chatNum+"@s.whatsapp.net", makeDMMessageForChat(chatNum, fmt.Sprintf("MSG_%d_%d", c, m), &waE2E.Message{
				Conversation: proto.String(cmdText),
			}))
		}
	}
	sched.Wait()
	msgSnap := mon.Capture()
	t.Logf("[Bench][2-MessageWorkload-36msgs] %s", monitor.FormatSnapshot(msgSnap))
	if got := messenger.sentCnt.Load(); got != 36 {
		t.Fatalf("expected 36 delivered messages, got %d", got)
	}
	if q.Stats().Retries < 1 {
		t.Fatalf("expected >= 1 transient send retry, got %+v", q.Stats())
	}

	// 3. Image-to-sticker conversion (1920x1080 PNG -> 512x512 WebP, file-backed)
	sched.Enqueue("628222220001@s.whatsapp.net", makeDMMessageForChat("628222220001", "IMG1", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String("/sticker")},
	}))
	sched.Wait()
	imgSnap := mon.Capture()
	t.Logf("[Bench][3-ImageSticker-1080p] %s", monitor.FormatSnapshot(imgSnap))

	// 4. Video-to-animated-sticker conversion (5s 720p MP4 -> 512x512 animated WebP)
	sched.Enqueue("628222220002@s.whatsapp.net", makeDMMessageForChat("628222220002", "VID1", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String("/vsticker 5")},
	}))
	sched.Wait()
	vidSnap := mon.Capture()
	t.Logf("[Bench][4-VideoSticker-720p-5s] %s", monitor.FormatSnapshot(vidSnap))
	if proc.Stats().Failed != 0 {
		t.Fatalf("expected 0 media failures through video sticker, got %+v", proc.Stats())
	}

	// 5. Audio Sticker (Sound Sticker) generation (video+audio AND photo+audio)
	sched.Enqueue("628222220003@s.whatsapp.net", makeDMMessageForChat("628222220003", "SS1", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String("/ssticker 4")},
	}))
	sched.Enqueue("628222220004@s.whatsapp.net", makeDMMessageForChat("628222220004", "SS2", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{
			Caption: proto.String("/ssticker 4"),
			ContextInfo: &waE2E.ContextInfo{
				QuotedMessage: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}},
			},
		},
	}))
	sched.Wait()
	ssSnap := mon.Capture()
	t.Logf("[Bench][5-SoundSticker-Vid+PhotoAud] %s", monitor.FormatSnapshot(ssSnap))
	if proc.Stats().Failed != 0 {
		t.Fatalf("expected 0 media failures through sound stickers, got %+v", proc.Stats())
	}

	// 6. Concurrent media jobs burst (4 simultaneous chats -> strictly capped at MEDIA_WORKERS=1)
	for i := 1; i <= 4; i++ {
		chatNum := fmt.Sprintf("62833333000%d", i)
		sched.Enqueue(chatNum+"@s.whatsapp.net", makeDMMessageForChat(chatNum, fmt.Sprintf("CONC_%d", i), &waE2E.Message{
			VideoMessage: &waE2E.VideoMessage{Caption: proto.String("/vsticker 3")},
		}))
	}
	sched.Wait()
	concSnap := mon.Capture()
	t.Logf("[Bench][6-ConcurrentMediaBurst-4jobs-1worker] %s", monitor.FormatSnapshot(concSnap))
	if proc.Stats().PeakActive != 1 {
		t.Fatalf("expected PeakActive == 1 under MEDIA_WORKERS=1, got %d", proc.Stats().PeakActive)
	}
	if proc.Stats().Failed != 0 || proc.Stats().Completed != 8 {
		t.Fatalf("expected 8 completed media jobs and 0 failures before corruption test, got %+v", proc.Stats())
	}

	// 7. Temporary media failure recovery (corrupted file -> clean error + temp cleanup + next job succeeds)
	badFile := filepath.Join(fixturesDir, "bad.mp4")
	_ = os.WriteFile(badFile, []byte("corrupted-video-data"), 0o600)
	if _, err := proc.ProcessVideoToSoundSticker(context.Background(), badFile, 3); err == nil {
		t.Fatal("expected corrupted video to fail")
	}
	if _, err := proc.ConvertImageFileToSticker(context.Background(), imgPath); err != nil {
		t.Fatalf("expected recovery after media failure, got %v", err)
	}

	// 8. Verify zero leftover temp files in cfg.TmpDir
	entries, err := os.ReadDir(cfg.TmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("leaked temporary files in %s: %v", cfg.TmpDir, names)
	}

	// 9. Graceful shutdown during active FFmpeg processing
	activeCtx, activeCancel := context.WithCancel(context.Background())
	defer activeCancel()
	activeDone := make(chan error, 1)
	go func() {
		outTmp := proc.TempFilePath("shutdown_vid", ".webp")
		defer media.SafeRemove(outTmp)
		activeDone <- proc.ConvertToVideoSticker(activeCtx, vidPath, outTmp, 5)
	}()
	time.Sleep(30 * time.Millisecond)

	sched.Close()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := proc.Close(shutdownCtx); err != nil {
		t.Fatalf("media pool shutdown failed: %v", err)
	}
	<-activeDone
	if err := q.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("outbox shutdown failed: %v", err)
	}
	handler.Close()

	// Verify zero leaked temp files even after interrupted shutdown
	entriesAfter, err := os.ReadDir(cfg.TmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entriesAfter) != 0 {
		t.Fatalf("leaked temporary files after interrupted shutdown: %d", len(entriesAfter))
	}

	finalSnap := mon.Capture()
	t.Logf("[Bench][Final] %s", monitor.FormatSnapshot(finalSnap))
}
