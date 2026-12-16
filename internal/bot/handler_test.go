package bot

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"
	"rsc.io/qr"

	"whatsapp-sticker-bot/internal/config"
	"whatsapp-sticker-bot/internal/hygiene"
	"whatsapp-sticker-bot/internal/media"
	"whatsapp-sticker-bot/internal/ratelimit"
)

type sentTextRecord struct {
	text   string
	quoted bool
}

type sentStickerRecord struct {
	animated bool
	quoted   bool
	size     int
}

type mockMessenger struct {
	mu            sync.Mutex
	texts         []sentTextRecord
	stickers      []sentStickerRecord
	soundStickers []*media.SoundStickerAssets
	dlImgErr      error
	dlVidErr      error
	dlAudErr      error
	sendSoundErr  error
}

func (m *mockMessenger) MarkRead(ctx context.Context, chat, sender types.JID, msgID types.MessageID) {
}
func (m *mockMessenger) SetPresence(ctx context.Context, chat types.JID, state types.ChatPresence) {}
func (m *mockMessenger) SendReaction(ctx context.Context, chat, sender types.JID, msgID types.MessageID, reaction string) {
}

func (m *mockMessenger) SendText(ctx context.Context, chat types.JID, text string, quoted *events.Message) (*hygiene.MessageRef, error) {
	m.mu.Lock()
	m.texts = append(m.texts, sentTextRecord{text: text, quoted: quoted != nil})
	m.mu.Unlock()
	return &hygiene.MessageRef{
		Key:              hygiene.MessageKeyRef{RemoteJID: chat.String(), ID: "OUT1", FromMe: true},
		MessageTimestamp: time.Now().Unix(),
	}, nil
}

func (m *mockMessenger) SendSticker(ctx context.Context, chat types.JID, webpBytes []byte, isAnimated bool, quoted *events.Message) (*hygiene.MessageRef, error) {
	m.mu.Lock()
	m.stickers = append(m.stickers, sentStickerRecord{animated: isAnimated, quoted: quoted != nil, size: len(webpBytes)})
	m.mu.Unlock()
	return &hygiene.MessageRef{
		Key:              hygiene.MessageKeyRef{RemoteJID: chat.String(), ID: "STK1", FromMe: true},
		MessageTimestamp: time.Now().Unix(),
	}, nil
}

func (m *mockMessenger) SendSoundSticker(ctx context.Context, chat types.JID, assets *media.SoundStickerAssets, quoted *events.Message) (*hygiene.MessageRef, error) {
	if m.sendSoundErr != nil {
		return nil, m.sendSoundErr
	}
	m.mu.Lock()
	m.soundStickers = append(m.soundStickers, assets)
	m.mu.Unlock()
	return &hygiene.MessageRef{
		Key:              hygiene.MessageKeyRef{RemoteJID: chat.String(), ID: "SSTK1", FromMe: true},
		MessageTimestamp: time.Now().Unix(),
	}, nil
}

func (m *mockMessenger) DownloadImage(ctx context.Context, img *waE2E.ImageMessage) ([]byte, error) {
	if m.dlImgErr != nil {
		return nil, m.dlImgErr
	}
	return []byte("fake-image"), nil
}

func (m *mockMessenger) DownloadImageToFile(ctx context.Context, img *waE2E.ImageMessage, targetPath string, maxBytes int64) error {
	if m.dlImgErr != nil {
		return m.dlImgErr
	}
	return os.WriteFile(targetPath, []byte("fake-image"), 0o600)
}

func (m *mockMessenger) DownloadAudioToFile(ctx context.Context, aud *waE2E.AudioMessage, targetPath string, maxBytes int64) error {
	if m.dlAudErr != nil {
		return m.dlAudErr
	}
	return os.WriteFile(targetPath, []byte("fake-audio"), 0o600)
}

func (m *mockMessenger) DownloadVideoToFile(ctx context.Context, vid *waE2E.VideoMessage, targetPath string, maxBytes int64) error {
	if m.dlVidErr != nil {
		return m.dlVidErr
	}
	return os.WriteFile(targetPath, []byte("fake-video"), 0o600)
}

type mockConverter struct {
	dir           string
	videoSoundErr error
	photoSoundErr error
	lastImgOpts   media.ImageStickerOptions
	lastVidOpts   media.VideoStickerOptions
	lastSoundOpts media.SoundStickerOptions
}

func (c *mockConverter) TempFilePath(prefix, ext string) string {
	return filepath.Join(c.dir, prefix+ext)
}

func (c *mockConverter) ConvertImageFileToStickerWithOptions(ctx context.Context, inputPath string, opts media.ImageStickerOptions) ([]byte, error) {
	c.lastImgOpts = opts
	return []byte("webp-static"), nil
}

func (c *mockConverter) ConvertToVideoStickerWithOptions(ctx context.Context, inputPath, outputPath string, opts media.VideoStickerOptions) error {
	c.lastVidOpts = opts
	return os.WriteFile(outputPath, []byte("webp-anim"), 0o600)
}

func (c *mockConverter) ConvertToStaticStickerWithOptions(ctx context.Context, inputPath, outputPath string, opts media.ImageStickerOptions) error {
	c.lastImgOpts = opts
	return os.WriteFile(outputPath, []byte("webp-vid-static"), 0o600)
}

func (c *mockConverter) ProcessVideoToSoundStickerWithOptions(ctx context.Context, videoPath string, opts media.SoundStickerOptions) (*media.SoundStickerAssets, error) {
	c.lastSoundOpts = opts
	if c.videoSoundErr != nil {
		return nil, c.videoSoundErr
	}
	return &media.SoundStickerAssets{
		WebPBytes:    []byte("anim-webp"),
		AudioBytes:   []byte("ogg-opus"),
		Width:        512,
		Height:       512,
		AudioSeconds: 2,
		SoundSHA256:  media.ComputeSoundSHA256([]byte("ogg-opus")),
		Emojis:       []string{media.DefaultSoundStickerEmoji},
	}, nil
}

func (c *mockConverter) ProcessPhotoAudioToSoundStickerWithOptions(ctx context.Context, imagePath, audioPath string, opts media.SoundStickerOptions) (*media.SoundStickerAssets, error) {
	c.lastSoundOpts = opts
	if c.photoSoundErr != nil {
		return nil, c.photoSoundErr
	}
	return &media.SoundStickerAssets{
		WebPBytes:    []byte("anim-webp-1f"),
		AudioBytes:   []byte("ogg-opus"),
		Width:        512,
		Height:       512,
		AudioSeconds: 2,
		SoundSHA256:  media.ComputeSoundSHA256([]byte("ogg-opus")),
		Emojis:       []string{media.DefaultSoundStickerEmoji},
	}, nil
}

func makeDMMessage(id string, msg *waE2E.Message) *events.Message {
	jid := types.NewJID("628123456789", types.DefaultUserServer)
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

func TestHandlerCommandsAndFiltering(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(tmp)
	mm := &mockMessenger{}
	mc := &mockConverter{dir: tmp}
	hStore := hygiene.NewStore(tmp, filepath.Join(tmp, "seen_jids.json"))
	hMgr := hygiene.NewManager(hStore, nil, 24*time.Hour, 30*time.Minute)
	h := NewHandler(cfg, mm, mc, hMgr, ratelimit.New(50, time.Minute))

	ctx := context.Background()

	// Group messages must be ignored
	grp := makeDMMessage("G1", &waE2E.Message{Conversation: proto.String("/status")})
	grp.Info.IsGroup = true
	grp.Info.Chat = types.NewJID("12345", types.GroupServer)
	h.HandleMessage(ctx, grp)
	if len(mm.texts) != 0 {
		t.Fatal("expected group message to be ignored")
	}

	// Self messages must be ignored
	self := makeDMMessage("S1", &waE2E.Message{Conversation: proto.String("/status")})
	self.Info.IsFromMe = true
	h.HandleMessage(ctx, self)
	if len(mm.texts) != 0 {
		t.Fatal("expected fromMe message to be ignored")
	}

	// /status
	h.HandleMessage(ctx, makeDMMessage("M1", &waE2E.Message{Conversation: proto.String("/status")}))
	if len(mm.texts) != 1 || mm.texts[0].text != "ready" || !mm.texts[0].quoted {
		t.Fatalf("unexpected /status reply: %+v", mm.texts)
	}

	// /help
	h.HandleMessage(ctx, makeDMMessage("M2", &waE2E.Message{Conversation: proto.String("/help")}))
	if mm.texts[1].text != HelpMessage {
		t.Fatalf("unexpected /help reply")
	}

	// Uncaptioned image hint
	h.HandleMessage(ctx, makeDMMessage("M3", &waE2E.Message{ImageMessage: &waE2E.ImageMessage{}}))
	if mm.texts[2].text != UncaptionedImageHint {
		t.Fatalf("unexpected image hint: %q", mm.texts[2].text)
	}

	// Fallback text
	h.HandleMessage(ctx, makeDMMessage("M4", &waE2E.Message{Conversation: proto.String("halo")}))
	if mm.texts[3].text != FallbackMessage {
		t.Fatalf("unexpected fallback: %q", mm.texts[3].text)
	}

	// .s on image -> unquoted static sticker
	h.HandleMessage(ctx, makeDMMessage("M5", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String(".s")},
	}))
	if len(mm.stickers) != 1 || mm.stickers[0].animated || mm.stickers[0].quoted {
		t.Fatalf("unexpected static image sticker record: %+v", mm.stickers)
	}

	// .sv 20 on video -> warning (>15s) + animated quoted sticker
	beforeTexts := len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("M6", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String(".sv 20")},
	}))
	if len(mm.stickers) != 2 || !mm.stickers[1].animated || !mm.stickers[1].quoted {
		t.Fatalf("unexpected animated sticker record: %+v", mm.stickers)
	}
	if len(mm.texts) != beforeTexts+1 || mm.texts[beforeTexts].text != "Durasi maksimal 15 detik. Menggunakan 15 detik pertama." {
		t.Fatalf("expected duration warning, got %+v", mm.texts[beforeTexts:])
	}

	// .s on quoted video -> static quoted sticker + info text
	beforeTexts = len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("M7", &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String(".s"),
			ContextInfo: &waE2E.ContextInfo{
				QuotedMessage: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}},
			},
		},
	}))
	if len(mm.stickers) != 3 || mm.stickers[2].animated || !mm.stickers[2].quoted {
		t.Fatalf("unexpected static video sticker record: %+v", mm.stickers)
	}
	if mm.texts[beforeTexts].text != "Stiker statis dibuat dari frame pertama video. Gunakan .sv untuk stiker bergerak." {
		t.Fatalf("expected static video tip, got %q", mm.texts[beforeTexts].text)
	}

	// .sv on image -> user error
	beforeTexts = len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("M8", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String(".sv")},
	}))
	if mm.texts[beforeTexts].text != ".sv hanya untuk video. Untuk gambar, gunakan .s." {
		t.Fatalf("unexpected .sv on image reply: %q", mm.texts[beforeTexts].text)
	}

	// Legacy /sticker falls back to unknown command message
	beforeTexts = len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("M9", &waE2E.Message{
		Conversation: proto.String("/sticker"),
	}))
	if mm.texts[beforeTexts].text != FallbackMessage {
		t.Fatalf("expected fallback for legacy /sticker, got %q", mm.texts[beforeTexts].text)
	}

	// .s with full arguments forwards parsed options intact (including quoted pack/author)
	h.HandleMessage(ctx, makeDMMessage("M10", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String(`.s fit=circle bg=#112233 nobg=1 flip=h rot=90 q=80 pack="Meme Indo" author=Budi`)},
	}))
	if mc.lastImgOpts.Fit != "circle" || mc.lastImgOpts.BG != "0x112233" || !mc.lastImgOpts.NoBG || mc.lastImgOpts.Flip != "h" || mc.lastImgOpts.Rot != 90 || mc.lastImgOpts.Quality != 80 || mc.lastImgOpts.Pack != "Meme Indo" || mc.lastImgOpts.Author != "Budi" {
		t.Fatalf("unexpected forwarded .s options: %+v", mc.lastImgOpts)
	}

	// .sv with full arguments forwards parsed options intact
	h.HandleMessage(ctx, makeDMMessage("M11", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String(`.sv start=01:15 dur=7 fps=10 fit=full speed=1.5 q=35 pack="Clip Pack" author=Dewa`)},
	}))
	if mc.lastVidOpts.Start != 75 || mc.lastVidOpts.Duration != 7 || mc.lastVidOpts.FPS != 10 || mc.lastVidOpts.Fit != "full" || mc.lastVidOpts.Speed != 1.5 || mc.lastVidOpts.Quality != 35 || mc.lastVidOpts.Pack != "Clip Pack" || mc.lastVidOpts.Author != "Dewa" {
		t.Fatalf("unexpected forwarded .sv options: %+v", mc.lastVidOpts)
	}

	// Invalid argument on .s returns descriptive error
	beforeTexts = len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("M12", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String(`.s rot=45`)},
	}))
	if len(mm.texts) != beforeTexts+1 || mm.texts[beforeTexts].text == "" {
		t.Fatalf("expected error reply for invalid .s rot=45, got %+v", mm.texts[beforeTexts:])
	}
}

func TestPhoneNormalizationAndFormatting(t *testing.T) {
	if got := NormalizePhoneNumber("0812-3456-789"); got != "628123456789" {
		t.Fatalf("got %q", got)
	}
	if got := NormalizePhoneNumber("+62 812 345"); got != "62812345" {
		t.Fatalf("got %q", got)
	}
	if got := FormatPairingCode("ABCD1234"); got != "ABCD-1234" {
		t.Fatalf("got %q", got)
	}
}

func TestSQLiteContainerUpgradeWithModernc(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "auth_info", "whatsmeow.db")
	container, err := NewSQLiteContainer(context.Background(), dbPath, "SILENT")
	if err != nil {
		t.Fatalf("NewSQLiteContainer failed: %v", err)
	}
	defer container.Close()

	dev, err := container.GetFirstDevice(context.Background())
	if err != nil {
		t.Fatalf("GetFirstDevice failed: %v", err)
	}
	if dev == nil {
		t.Fatal("expected non-nil device store")
	}
	// Ensure media.UserError check works across packages
	if msg, ok := media.IsUserError(media.NewUserError("err")); !ok || msg != "err" {
		t.Fatal("unexpected IsUserError result")
	}

	// Re-open DB to verify persistence across restarts
	if err := container.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	reopened, err := NewSQLiteContainer(context.Background(), dbPath, "SILENT")
	if err != nil {
		t.Fatalf("Reopen NewSQLiteContainer failed: %v", err)
	}
	defer reopened.Close()
	dev2, err := reopened.GetFirstDevice(context.Background())
	if err != nil || dev2 == nil {
		t.Fatalf("Reopen GetFirstDevice failed: %v", err)
	}
}

func TestHandlerErrorsLockAndRateLimit(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(tmp)
	mm := &mockMessenger{dlImgErr: os.ErrInvalid}
	mc := &mockConverter{dir: tmp}
	h := NewHandler(cfg, mm, mc, nil, ratelimit.New(2, time.Minute))
	ctx := context.Background()

	// Image download error -> replies "failed"
	h.HandleMessage(ctx, makeDMMessage("E1", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String(".s")},
	}))
	if len(mm.texts) != 1 || mm.texts[0].text != "failed" {
		t.Fatalf("expected 'failed' reply, got %+v", mm.texts)
	}

	// Video > 16MB user error
	mm.dlVidErr = media.NewUserError("Video terlalu besar (maks 16MB).")
	h.HandleMessage(ctx, makeDMMessage("E2", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String(".sv 3")},
	}))
	if len(mm.texts) != 2 || mm.texts[1].text != "Video terlalu besar (maks 16MB)." {
		t.Fatalf("expected size user error, got %+v", mm.texts)
	}

	// 3rd message within window silently dropped by rate limit (limit=2)
	h.HandleMessage(ctx, makeDMMessage("E3", &waE2E.Message{Conversation: proto.String("/status")}))
	if len(mm.texts) != 2 {
		t.Fatalf("expected 3rd message to be rate-limited, got %+v", mm.texts)
	}

	// Active video lock blocks concurrent video task on same JID
	h2 := NewHandler(cfg, mm, mc, nil, ratelimit.New(10, time.Minute))
	jidStr := types.NewJID("628123456789", types.DefaultUserServer).String()
	h2.tryLockVideo(jidStr)
	before := len(mm.texts)
	h2.HandleMessage(ctx, makeDMMessage("E4", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String(".sv")},
	}))
	h2.unlockVideo(jidStr)
	if len(mm.texts) != before+1 || mm.texts[before].text != "Tunggu, stiker sebelumnya sedang diproses." {
		t.Fatalf("expected busy lock reply, got %+v", mm.texts[before:])
	}

	// Uppercase & newline-delimited commands (.S, .sv\n5, .sa\n4)
	mm3 := &mockMessenger{}
	h3 := NewHandler(cfg, mm3, mc, nil, ratelimit.New(50, time.Minute))
	defer h3.Close()
	h3.HandleMessage(ctx, makeDMMessage("U1", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String("  .S  ")},
	}))
	h3.HandleMessage(ctx, makeDMMessage("U2", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String(".sv\n5")},
	}))
	h3.HandleMessage(ctx, makeDMMessage("U3", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String(".SA\t4")},
	}))
	if len(mm3.stickers) != 2 || len(mm3.soundStickers) != 1 {
		t.Fatalf("expected 2 stickers and 1 sound sticker for case/whitespace variants, got stickers=%d sound=%d texts=%+v", len(mm3.stickers), len(mm3.soundStickers), mm3.texts)
	}
}

func TestAppOnEventTracksIsFromMeForExistingChatsAndSkipsOwnChat(t *testing.T) {
	tmpRoot := t.TempDir()
	cfg := config.Load(tmpRoot)
	app, err := NewApp(context.Background(), cfg, false)
	if err != nil {
		t.Fatalf("NewApp failed: %v", err)
	}
	defer app.Shutdown()

	ownPN := types.NewJID("628000000000", types.DefaultUserServer)
	ownLID := types.NewJID("999000000000", types.HiddenUserServer)
	app.client.Store.ID = &ownPN
	app.client.Store.LID = ownLID

	userJID := types.NewJID("628123456789", types.DefaultUserServer)
	app.hygiene.Store().RecordIncoming(userJID.String(), &hygiene.MessageRef{
		Key:              hygiene.MessageKeyRef{RemoteJID: userJID.String(), ID: "IN_1", FromMe: false},
		MessageTimestamp: 1700000000,
	})

	// Manual reply from primary phone updates LastMessage in hygiene store without queueing
	app.onEvent(&events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     userJID,
				Sender:   ownPN,
				IsFromMe: true,
			},
			ID:        "FROM_PHONE_1",
			Timestamp: time.Unix(1700000050, 0),
		},
		Message: &waE2E.Message{Conversation: proto.String("manual reply")},
	})

	snap := app.hygiene.Store().Snapshot()
	if snap[userJID.String()].LastMessage == nil || snap[userJID.String()].LastMessage.Key.ID != "FROM_PHONE_1" {
		t.Fatalf("expected LastMessage updated to FROM_PHONE_1, got %+v", snap[userJID.String()].LastMessage)
	}

	// Self-chat ("Note to Self") must never be tracked for auto-deletion
	app.onEvent(&events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{
				Chat:     ownPN,
				Sender:   ownPN,
				IsFromMe: true,
			},
			ID:        "SELF_1",
			Timestamp: time.Unix(1700000060, 0),
		},
		Message: &waE2E.Message{Conversation: proto.String("note to self")},
	})
	if _, exists := app.hygiene.Store().Snapshot()[ownPN.String()]; exists {
		t.Fatal("expected self-chat not to be tracked in hygiene store")
	}

	// Zero-timestamp incoming event falls back to non-zero timestamp instead of 0
	zeroEvt := makeDMMessage("ZERO_TS", &waE2E.Message{Conversation: proto.String("hi")})
	zeroEvt.Info.Timestamp = time.Time{}
	ref := incomingEventToRef(zeroEvt)
	if ref == nil || ref.MessageTimestamp <= 0 {
		t.Fatalf("expected positive fallback timestamp for zero event timestamp, got %+v", ref)
	}
}

func TestResetSessionRemovesSQLiteSidecarsAndPreservesHygiene(t *testing.T) {
	tmpRoot := t.TempDir()
	cfg := config.Load(tmpRoot)

	container, err := NewSQLiteContainer(context.Background(), cfg.SessionDBPath, "SILENT")
	if err != nil {
		t.Fatalf("NewSQLiteContainer failed: %v", err)
	}
	if _, err := container.GetFirstDevice(context.Background()); err != nil {
		t.Fatalf("GetFirstDevice failed: %v", err)
	}
	if err := container.Close(); err != nil {
		t.Fatalf("Close container failed: %v", err)
	}

	sidecars := []string{
		cfg.SessionDBPath + "-wal",
		cfg.SessionDBPath + "-shm",
		cfg.SessionDBPath + "-journal",
		filepath.Join(cfg.SessionDir, "creds.json"),
	}
	for _, p := range sidecars {
		if err := os.WriteFile(p, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gitkeep := filepath.Join(cfg.SessionDir, ".gitkeep")
	if err := os.WriteFile(gitkeep, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := config.EnsureDir(cfg.DataDir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg.SeenJIDsFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ResetSession(context.Background(), cfg); err != nil {
		t.Fatalf("ResetSession failed: %v", err)
	}

	for _, p := range append([]string{cfg.SessionDBPath}, sidecars...) {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be deleted, stat err=%v", p, err)
		}
	}
	if _, err := os.Stat(gitkeep); err != nil {
		t.Fatalf("expected .gitkeep to be preserved: %v", err)
	}
	if _, err := os.Stat(cfg.SeenJIDsFile); err != nil {
		t.Fatalf("expected seen_jids.json to be preserved: %v", err)
	}
}

func TestPromptLineCtxHonorsCancellation(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	defer pr.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	if _, err := promptLineCtx(ctx, pr, &out, "Prompt: "); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func decodeANSIFullBlockLine(t *testing.T, line string) []bool {
	t.Helper()
	if !strings.HasSuffix(line, ansiQRReset) {
		t.Fatalf("line missing ANSI reset suffix: %q", line)
	}
	bgBlack := false
	var cols []bool
	for i := 0; i < len(line); {
		if line[i] == '\x1b' && i+1 < len(line) && line[i+1] == '[' {
			end := strings.IndexByte(line[i:], 'm')
			if end < 0 {
				t.Fatalf("unterminated ANSI escape in line: %q", line)
			}
			seq := line[i : i+end+1]
			switch seq {
			case ansiQRBlackBG:
				bgBlack = true
			case ansiQRWhiteBG:
				bgBlack = false
			case ansiQRReset:
				bgBlack = false
			default:
				t.Fatalf("unexpected ANSI sequence %q", seq)
			}
			i += end + 1
			continue
		}

		// Every colored QR module must be pure ASCII space pairs (no Unicode half-block glyphs).
		if i+1 >= len(line) || line[i] != ' ' || line[i+1] != ' ' {
			t.Fatalf("expected pure ASCII double-space module at offset %d in %q", i, line)
		}
		cols = append(cols, bgBlack)
		i += 2
	}
	return cols
}

func TestRenderQRCodeFullBlockPixelAccurateAndPNG(t *testing.T) {
	payload := "2@abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+/==,AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=,BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB=,CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC=,1"
	expected, err := qr.Encode(payload, qr.L)
	if err != nil {
		t.Fatalf("qr.Encode failed: %v", err)
	}

	var colored bytes.Buffer
	cols, rows, err := renderQRCode(&colored, payload, defaultQRQuietZone, true)
	if err != nil {
		t.Fatalf("renderQRCode colored failed: %v", err)
	}
	wantModules := expected.Size + 2*defaultQRQuietZone
	if cols != wantModules*2 || rows != wantModules {
		t.Fatalf("expected %dx%d, got %dx%d", wantModules*2, wantModules, cols, rows)
	}
	if strings.ContainsAny(colored.String(), "▀▄█") {
		t.Fatal("colored full-block QR must not contain Unicode block glyphs")
	}

	lines := strings.Split(strings.TrimSuffix(colored.String(), "\n"), "\n")
	if len(lines) != rows {
		t.Fatalf("expected %d lines, got %d", rows, len(lines))
	}

	for py, line := range lines {
		modules := decodeANSIFullBlockLine(t, line)
		if len(modules) != wantModules {
			t.Fatalf("row %d: expected %d modules, got %d", py, wantModules, len(modules))
		}
		qy := py - defaultQRQuietZone
		for px, isBlack := range modules {
			qx := px - defaultQRQuietZone
			want := expected.Black(qx, qy)
			if isBlack != want {
				t.Fatalf("pixel mismatch at qr(%d,%d) rendered(%d,%d): got black=%t, want %t", qx, qy, px, py, isBlack, want)
			}
		}
	}

	// Verify quiet zone adapts to 1 module when terminal width fits qz=1 but not qz=2.
	if got := chooseQRQuietZone(57, 118); got != 1 {
		t.Fatalf("expected quietZone=1 for 118-col terminal on 57-module QR, got %d", got)
	}
	if got := chooseQRQuietZone(57, 130); got != defaultQRQuietZone {
		t.Fatalf("expected quietZone=%d for 130-col terminal, got %d", defaultQRQuietZone, got)
	}

	// Verify PNG fallback output is a valid square PNG with 4-module quiet zone.
	pngPath := filepath.Join(t.TempDir(), "qr.png")
	if err := saveEncodedQRPNG(pngPath, expected); err != nil {
		t.Fatalf("saveEncodedQRPNG failed: %v", err)
	}
	f, err := os.Open(pngPath)
	if err != nil {
		t.Fatalf("open qr.png failed: %v", err)
	}
	defer f.Close()
	imgCfg, err := png.DecodeConfig(f)
	if err != nil {
		t.Fatalf("png.DecodeConfig failed: %v", err)
	}
	wantPx := (expected.Size + 8) * expected.Scale
	if imgCfg.Width != wantPx || imgCfg.Height != wantPx {
		t.Fatalf("expected %dx%d PNG, got %dx%d", wantPx, wantPx, imgCfg.Width, imgCfg.Height)
	}

	// Verify NO_COLOR mode disables ANSI sequences and preserves clean borders.
	t.Setenv("NO_COLOR", "1")
	var plain bytes.Buffer
	pCols, pRows, err := RenderQRCode(&plain, payload)
	if err != nil {
		t.Fatalf("RenderQRCode with NO_COLOR failed: %v", err)
	}
	if pCols != cols || pRows != rows {
		t.Fatalf("plain dimensions (%dx%d) != colored (%dx%d)", pCols, pRows, cols, rows)
	}
	if strings.Contains(plain.String(), "\x1b[") {
		t.Fatal("expected NO_COLOR=1 to disable ANSI codes")
	}
	plainLines := strings.Split(strings.TrimSuffix(plain.String(), "\n"), "\n")
	if plainLines[0] != strings.Repeat("██", wantModules) || plainLines[len(plainLines)-1] != strings.Repeat("██", wantModules) {
		t.Fatal("plain QR top and bottom quiet zones must be solid white blocks")
	}

	// Verify empty payload fails gracefully.
	if _, _, err := RenderQRCode(&plain, ""); err == nil {
		t.Fatal("expected error for empty QR payload")
	}

	// Verify header formatting.
	if h := formatQRHeader(1, 60*time.Second); !strings.Contains(h, "~60s") {
		t.Fatalf("unexpected initial header: %q", h)
	}
	if h := formatQRHeader(2, 20*time.Second); !strings.Contains(h, "#2") || !strings.Contains(h, "~20s") {
		t.Fatalf("unexpected refresh header: %q", h)
	}
}
