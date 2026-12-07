package bot

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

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
}

func (c *mockConverter) TempFilePath(prefix, ext string) string {
	return filepath.Join(c.dir, prefix+ext)
}

func (c *mockConverter) ConvertImageToSticker(ctx context.Context, imgBytes []byte) ([]byte, error) {
	return []byte("webp-static"), nil
}

func (c *mockConverter) ConvertImageFileToSticker(ctx context.Context, inputPath string) ([]byte, error) {
	return []byte("webp-static"), nil
}

func (c *mockConverter) ConvertToVideoSticker(ctx context.Context, inputPath, outputPath string, duration float64) error {
	return os.WriteFile(outputPath, []byte("webp-anim"), 0o600)
}

func (c *mockConverter) ConvertToStaticSticker(ctx context.Context, inputPath, outputPath string) error {
	return os.WriteFile(outputPath, []byte("webp-vid-static"), 0o600)
}

func (c *mockConverter) ProcessVideoToSoundSticker(ctx context.Context, videoPath string, maxDuration float64) (*media.SoundStickerAssets, error) {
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

func (c *mockConverter) ProcessPhotoAudioToSoundSticker(ctx context.Context, imagePath, audioPath string, maxDuration float64) (*media.SoundStickerAssets, error) {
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

	// /stiker alias on image -> unquoted static sticker
	h.HandleMessage(ctx, makeDMMessage("M5", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String("/stiker")},
	}))
	if len(mm.stickers) != 1 || mm.stickers[0].animated || mm.stickers[0].quoted {
		t.Fatalf("unexpected static image sticker record: %+v", mm.stickers)
	}

	// /vsticker 15 on video -> warning + animated quoted sticker
	beforeTexts := len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("M6", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String("/vsticker 15")},
	}))
	if len(mm.stickers) != 2 || !mm.stickers[1].animated || !mm.stickers[1].quoted {
		t.Fatalf("unexpected animated sticker record: %+v", mm.stickers)
	}
	if len(mm.texts) != beforeTexts+1 || mm.texts[beforeTexts].text != "Durasi maksimal 10 detik. Menggunakan 10 detik pertama." {
		t.Fatalf("expected duration warning, got %+v", mm.texts[beforeTexts:])
	}

	// /sticker on quoted video -> static quoted sticker + info text
	beforeTexts = len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("M7", &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("/sticker"),
			ContextInfo: &waE2E.ContextInfo{
				QuotedMessage: &waE2E.Message{VideoMessage: &waE2E.VideoMessage{}},
			},
		},
	}))
	if len(mm.stickers) != 3 || mm.stickers[2].animated || !mm.stickers[2].quoted {
		t.Fatalf("unexpected static video sticker record: %+v", mm.stickers)
	}
	if mm.texts[beforeTexts].text != "Stiker statis dibuat dari frame pertama video. Gunakan /vsticker untuk stiker bergerak." {
		t.Fatalf("expected static video tip, got %q", mm.texts[beforeTexts].text)
	}

	// /vsticker on image -> user error
	beforeTexts = len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("M8", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String("/vsticker")},
	}))
	if mm.texts[beforeTexts].text != "/vsticker hanya untuk video. Untuk gambar, gunakan /sticker." {
		t.Fatalf("unexpected /vsticker on image reply: %q", mm.texts[beforeTexts].text)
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
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String("/sticker")},
	}))
	if len(mm.texts) != 1 || mm.texts[0].text != "failed" {
		t.Fatalf("expected 'failed' reply, got %+v", mm.texts)
	}

	// Video > 16MB user error
	mm.dlVidErr = media.NewUserError("Video terlalu besar (maks 16MB).")
	h.HandleMessage(ctx, makeDMMessage("E2", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String("/vsticker 3")},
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
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String("/vsticker")},
	}))
	h2.unlockVideo(jidStr)
	if len(mm.texts) != before+1 || mm.texts[before].text != "Tunggu, stiker sebelumnya sedang diproses." {
		t.Fatalf("expected busy lock reply, got %+v", mm.texts[before:])
	}
}
