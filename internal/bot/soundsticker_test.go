package bot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"whatsapp-sticker-bot/internal/config"
	"whatsapp-sticker-bot/internal/media"
	"whatsapp-sticker-bot/internal/ratelimit"
)

func TestSoundStickerBuilderProtobufStructureAndSerialization(t *testing.T) {
	visualPlain := []byte("webp-visual-bytes")
	audioPlain := []byte("ogg-opus-audio-bytes")
	vSHA := sha256.Sum256(visualPlain)
	aSHA := sha256.Sum256(audioPlain)
	vEncSHA := sha256.Sum256([]byte("enc-webp"))
	aEncSHA := sha256.Sum256([]byte("enc-ogg"))
	mediaKey := bytes.Repeat([]byte{0x11}, 32)
	audioKey := bytes.Repeat([]byte{0x22}, 32)

	wf := bytes.Repeat([]byte{50}, media.SoundStickerWaveformBars)

	builder := NewSoundStickerBuilder()
	msg, err := builder.Build(SoundStickerBuildInput{
		VisualUpload: whatsmeow.UploadResponse{
			URL:           "https://mmg.whatsapp.net/v/sticker",
			DirectPath:    "/v/sticker",
			MediaKey:      mediaKey,
			FileSHA256:    vSHA[:],
			FileEncSHA256: vEncSHA[:],
			FileLength:    uint64(len(visualPlain)),
		},
		AudioUpload: whatsmeow.UploadResponse{
			URL:           "https://mmg.whatsapp.net/v/audio",
			DirectPath:    "/v/audio",
			MediaKey:      audioKey,
			FileSHA256:    aSHA[:],
			FileEncSHA256: aEncSHA[:],
			FileLength:    uint64(len(audioPlain)),
		},
		Width:         512,
		Height:        512,
		AudioSeconds:  3,
		AudioWaveform: wf,
		Emojis:        []string{media.DefaultSoundStickerEmoji},
		SoundSHA256:   base64.StdEncoding.EncodeToString(aSHA[:]),
		Now:           time.Unix(1750000000, 0),
	})
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	// Marshal and unmarshal to verify wire serialization
	wireBytes, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("proto.Marshal failed: %v", err)
	}
	var decoded waE2E.Message
	if err := proto.Unmarshal(wireBytes, &decoded); err != nil {
		t.Fatalf("proto.Unmarshal failed: %v", err)
	}

	// Outer field 134 must wrap FutureProofMessage -> StickerMessage -> AudioMessage
	if decoded.GetAudioStickerMessage() == nil {
		t.Fatal("expected AudioStickerMessage (field 134) to be set")
	}
	if decoded.GetStickerMessage() != nil {
		t.Fatal("expected top-level StickerMessage to be nil (must be wrapped in AudioStickerMessage)")
	}

	unwrapped := events.UnwrapMessage(&decoded)
	stk := unwrapped.GetStickerMessage()
	if stk == nil {
		t.Fatal("events.UnwrapMessage did not yield StickerMessage")
	}
	if !stk.GetIsAnimated() || stk.GetMimetype() != "image/webp" || stk.GetWidth() != 512 || stk.GetHeight() != 512 {
		t.Fatalf("unexpected StickerMessage visual fields: anim=%v mime=%q %dx%d", stk.GetIsAnimated(), stk.GetMimetype(), stk.GetWidth(), stk.GetHeight())
	}
	if stk.GetPremium() != 0 || stk.GetEmojis() != media.DefaultSoundStickerEmoji {
		t.Fatalf("unexpected premium/emojis: %d %q", stk.GetPremium(), stk.GetEmojis())
	}
	if stk.IsAvatar == nil || stk.GetIsAvatar() || stk.IsAiSticker == nil || stk.GetIsAiSticker() || stk.IsLottie == nil || stk.GetIsLottie() {
		t.Fatalf("expected explicit false flags for IsAvatar/IsAiSticker/IsLottie")
	}
	aud := stk.GetAudioMessage()
	if aud == nil {
		t.Fatal("expected embedded StickerMessage.AudioMessage (field 26)")
	}
	if aud.PTT != nil {
		t.Fatalf("expected AudioMessage.PTT to be omitted (nil), got %v", *aud.PTT)
	}
	if aud.GetMimetype() != "audio/ogg; codecs=opus" || aud.GetSeconds() != 3 {
		t.Fatalf("unexpected AudioMessage fields: mime=%q sec=%d", aud.GetMimetype(), aud.GetSeconds())
	}
	if !bytes.Equal(aud.GetWaveform(), wf) {
		t.Fatalf("expected 64-byte waveform, got %d bytes", len(aud.GetWaveform()))
	}
	if !bytes.Equal(aud.GetFileSHA256(), aSHA[:]) || !bytes.Equal(aud.GetFileEncSHA256(), aEncSHA[:]) {
		t.Fatal("AudioMessage SHA-256 hashes mismatch")
	}

	// Verify mismatched sound-sha256 is rejected
	_, err = builder.Build(SoundStickerBuildInput{
		VisualUpload: whatsmeow.UploadResponse{
			URL: "https://mmg.whatsapp.net/v/s", DirectPath: "/v/s",
			MediaKey: mediaKey, FileSHA256: vSHA[:], FileEncSHA256: vEncSHA[:], FileLength: 10,
		},
		AudioUpload: whatsmeow.UploadResponse{
			URL: "https://mmg.whatsapp.net/v/a", DirectPath: "/v/a",
			MediaKey: audioKey, FileSHA256: aSHA[:], FileEncSHA256: aEncSHA[:], FileLength: 10,
		},
		SoundSHA256: "wrong-hash",
	})
	if err == nil {
		t.Fatal("expected error on mismatched SoundSHA256")
	}
}

func TestPendingMediaStoreIsolationExpirationAndCleanup(t *testing.T) {
	tmp := t.TempDir()
	now := time.Unix(1750000000, 0)
	store := NewPendingMediaStore(2 * time.Minute)
	store.nowFn = func() time.Time { return now }

	p1 := filepath.Join(tmp, "u1.img")
	p2 := filepath.Join(tmp, "u2.img")
	_ = os.WriteFile(p1, []byte("a"), 0o600)
	_ = os.WriteFile(p2, []byte("b"), 0o600)

	store.Set("chat1@lid", "user1@lid", PendingMedia{Kind: pendingKindPhoto, TempPath: p1, Options: media.DefaultSoundStickerOptions()})
	store.Set("chat2@lid", "user2@lid", PendingMedia{Kind: pendingKindPhoto, TempPath: p2, Options: media.DefaultSoundStickerOptions()})

	// User 1 cannot access User 2's pending media
	if _, ok := store.Take("chat1@lid", "user2@lid"); ok {
		t.Fatal("expected cross-sender isolation")
	}
	if got := store.PeekKind("chat1@lid", "user1@lid"); got != pendingKindPhoto {
		t.Fatalf("expected pendingKindPhoto, got %q", got)
	}

	// Advance past TTL -> Prune deletes expired entry and temp files
	now = now.Add(3 * time.Minute)
	if pruned := store.Prune(); pruned != 2 {
		t.Fatalf("expected 2 pruned entries, got %d", pruned)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Fatal("expected expired temp file p1 to be removed")
	}
	if _, err := os.Stat(p2); !os.IsNotExist(err) {
		t.Fatal("expected expired temp file p2 to be removed")
	}
}

func TestHandlerSoundStickerScenarios(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(tmp)
	mm := &mockMessenger{}
	mc := &mockConverter{dir: tmp}
	h := NewHandler(cfg, mm, mc, nil, ratelimit.New(100, time.Minute))
	defer h.Close()
	ctx := context.Background()

	// Scenario A: Video with audio -> single Sound Sticker sent
	h.HandleMessage(ctx, makeDMMessage("SS1", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String(".sa 5")},
	}))
	if len(mm.soundStickers) != 1 || len(mm.stickers) != 0 {
		t.Fatalf("Scenario A failed: soundStickers=%d stickers=%d texts=%+v", len(mm.soundStickers), len(mm.stickers), mm.texts)
	}

	// Scenario C: Video without audio -> falls back to regular animated sticker (no Sound Sticker)
	mc.videoSoundErr = media.ErrNoAudioTrack
	h.HandleMessage(ctx, makeDMMessage("SS2", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String(".sa 5")},
	}))
	mc.videoSoundErr = nil
	if len(mm.soundStickers) != 1 || len(mm.stickers) != 1 || !mm.stickers[0].animated {
		t.Fatalf("Scenario C failed: soundStickers=%d stickers=%+v", len(mm.soundStickers), mm.stickers)
	}

	// Scenario B (2-step): Photo with .sa options -> prompt, then audio -> single Sound Sticker preserving step-1 options
	beforeTexts := len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("SS3A", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String(`.sa start=00:45 dur=15 vol=2 kb=16 speed=1.25 fx=bass pack="Audio Pack" author=Budi`)},
	}))
	if len(mm.texts) != beforeTexts+1 {
		t.Fatalf("expected pending photo prompt, got %+v", mm.texts[beforeTexts:])
	}
	h.HandleMessage(ctx, makeDMMessage("SS3B", &waE2E.Message{
		AudioMessage: &waE2E.AudioMessage{},
	}))
	if len(mm.soundStickers) != 2 {
		t.Fatalf("Scenario B (2-step) failed: expected 2 sound stickers, got %d (texts=%+v)", len(mm.soundStickers), mm.texts[beforeTexts:])
	}
	if mc.lastSoundOpts.Start != 45 || mc.lastSoundOpts.Duration != 15 || mc.lastSoundOpts.Volume != 2 || mc.lastSoundOpts.BitrateKbps != 16 || mc.lastSoundOpts.Speed != 1.25 || mc.lastSoundOpts.FX != "bass" || mc.lastSoundOpts.Pack != "Audio Pack" || mc.lastSoundOpts.Author != "Budi" {
		t.Fatalf("expected 2-step .sa options preserved, got %+v", mc.lastSoundOpts)
	}

	// Scenario B (1-step): Photo with .sa replying to audio -> single Sound Sticker
	h.HandleMessage(ctx, makeDMMessage("SS4", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{
			Caption: proto.String(".sa 4"),
			ContextInfo: &waE2E.ContextInfo{
				QuotedMessage: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}},
			},
		},
	}))
	if len(mm.soundStickers) != 3 {
		t.Fatalf("Scenario B (1-step) failed: expected 3 sound stickers, got %d", len(mm.soundStickers))
	}

	// Scenario B: Invalid audio error -> meaningful error reply
	mc.photoSoundErr = media.NewUserError("File audio tidak valid atau rusak.")
	beforeTexts = len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("SS5", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{
			Caption: proto.String(".sa"),
			ContextInfo: &waE2E.ContextInfo{
				QuotedMessage: &waE2E.Message{AudioMessage: &waE2E.AudioMessage{}},
			},
		},
	}))
	mc.photoSoundErr = nil
	if len(mm.texts) != beforeTexts+1 || mm.texts[beforeTexts].text != "File audio tidak valid atau rusak." {
		t.Fatalf("expected invalid audio error reply, got %+v", mm.texts[beforeTexts:])
	}

	// Upload failure -> handled cleanly with error reply
	mm.sendSoundErr = errors.New("upload timeout")
	beforeTexts = len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("SS6", &waE2E.Message{
		VideoMessage: &waE2E.VideoMessage{Caption: proto.String(".sa")},
	}))
	mm.sendSoundErr = nil
	if len(mm.texts) != beforeTexts+1 || mm.texts[beforeTexts].text != "Gagal membuat Sound Sticker. Coba media lain." {
		t.Fatalf("expected upload failure reply, got %+v", mm.texts[beforeTexts:])
	}

	// /cancel clears pending association
	h.HandleMessage(ctx, makeDMMessage("SS7A", &waE2E.Message{
		ImageMessage: &waE2E.ImageMessage{Caption: proto.String(".sa")},
	}))
	beforeTexts = len(mm.texts)
	h.HandleMessage(ctx, makeDMMessage("SS7B", &waE2E.Message{
		Conversation: proto.String("/cancel"),
	}))
	if len(mm.texts) != beforeTexts+1 || mm.texts[beforeTexts].text != "Pembuatan Sound Sticker dibatalkan." {
		t.Fatalf("expected cancel confirmation, got %+v", mm.texts[beforeTexts:])
	}
	if got := h.pending.PeekKind(types.NewJID("628123456789", types.DefaultUserServer).String(), types.NewJID("628123456789", types.DefaultUserServer).String()); got != "" {
		t.Fatalf("expected pending state to be empty after /cancel, got %q", got)
	}
}
