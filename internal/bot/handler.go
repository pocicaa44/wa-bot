package bot

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"whatsapp-sticker-bot/internal/config"
	"whatsapp-sticker-bot/internal/hygiene"
	"whatsapp-sticker-bot/internal/media"
	"whatsapp-sticker-bot/internal/ratelimit"
)

const HelpMessage = "*WHATSAPP STICKER BOT*\n" +
	"─────────────────────\n" +
	"Ubah gambar, video, dan audio menjadi stiker WhatsApp secara otomatis.\n\n" +
	"*PERINTAH UTAMA*\n" +
	"• *.s* `[argumen]`\n" +
	"  Stiker statis dari gambar atau frame pertama video.\n" +
	"  _Argumen:_ `fit=crop|full|circle`, `bg=none|white|black|#hex`, `nobg=1`, `flip=h|v`, `rot=90|180|270`, `q=1-100` (default: fit=crop q=90).\n\n" +
	"• *.sv* `[argumen]`\n" +
	"  Stiker bergerak dari video/GIF (maks 500 KB).\n" +
	"  _Argumen:_ `start=detik|mm:ss`, `dur=1-15` (default 5), `fps=5-24` (default 15), `fit=crop|full`, `speed=0.5-3`, `q=1-100` (default 50).\n\n" +
	"• *.sa* `[argumen]`\n" +
	"  Sound Sticker dari video bersuara atau foto + audio/voice note (< 1 MB).\n" +
	"  _Argumen:_ `start=detik|mm:ss`, `dur=1-120+` (default 5), `vol=0.5-5`, `kb=8-64` (default 24), `speed=0.5-2`, `fx=bass|echo|chipmunk|robot`.\n\n" +
	"*ARGUMEN UNIVERSAL (.s, .sv, .sa)*\n" +
	"• `pack=\"Nama Pack\"` — Kustomisasi nama paket stiker.\n" +
	"• `author=\"Nama Pembuat\"` — Kustomisasi nama pembuat.\n\n" +
	"*UTILITAS*\n" +
	"• */cancel* — Batalkan pasangan foto/audio yang sedang menunggu.\n" +
	"• */help* — Tampilkan menu bantuan ini.\n" +
	"• */status* — Cek status kesiapan bot."

type Messenger interface {
	MarkRead(ctx context.Context, chat, sender types.JID, msgID types.MessageID)
	SetPresence(ctx context.Context, chat types.JID, state types.ChatPresence)
	SendReaction(ctx context.Context, chat, sender types.JID, msgID types.MessageID, reaction string)
	SendText(ctx context.Context, chat types.JID, text string, quoted *events.Message) (*hygiene.MessageRef, error)
	SendSticker(ctx context.Context, chat types.JID, webpBytes []byte, isAnimated bool, quoted *events.Message) (*hygiene.MessageRef, error)
	SendSoundSticker(ctx context.Context, chat types.JID, assets *media.SoundStickerAssets, quoted *events.Message) (*hygiene.MessageRef, error)
	DownloadImage(ctx context.Context, img *waE2E.ImageMessage) ([]byte, error)
	DownloadImageToFile(ctx context.Context, img *waE2E.ImageMessage, targetPath string, maxBytes int64) error
	DownloadAudioToFile(ctx context.Context, aud *waE2E.AudioMessage, targetPath string, maxBytes int64) error
	DownloadVideoToFile(ctx context.Context, vid *waE2E.VideoMessage, targetPath string, maxBytes int64) error
}

type MediaConverter interface {
	TempFilePath(prefix, ext string) string
	ConvertImageFileToStickerWithOptions(ctx context.Context, inputPath string, opts media.ImageStickerOptions) ([]byte, error)
	ConvertToVideoStickerWithOptions(ctx context.Context, inputPath, outputPath string, opts media.VideoStickerOptions) error
	ConvertToStaticStickerWithOptions(ctx context.Context, inputPath, outputPath string, opts media.ImageStickerOptions) error
	ProcessVideoToSoundStickerWithOptions(ctx context.Context, videoPath string, opts media.SoundStickerOptions) (*media.SoundStickerAssets, error)
	ProcessPhotoAudioToSoundStickerWithOptions(ctx context.Context, imagePath, audioPath string, opts media.SoundStickerOptions) (*media.SoundStickerAssets, error)
}

type Handler struct {
	cfg     config.Config
	msg     Messenger
	media   MediaConverter
	hygiene *hygiene.Manager
	limiter *ratelimit.Limiter
	pending *PendingMediaStore

	videoLockMu      sync.Mutex
	activeVideoLocks map[string]struct{}

	stopPrune chan struct{}
	closeOnce sync.Once
}

func NewHandler(
	cfg config.Config,
	msg Messenger,
	mediaConv MediaConverter,
	hygieneMgr *hygiene.Manager,
	limiter *ratelimit.Limiter,
) *Handler {
	h := &Handler{
		cfg:              cfg,
		msg:              msg,
		media:            mediaConv,
		hygiene:          hygieneMgr,
		limiter:          limiter,
		pending:          NewPendingMediaStore(cfg.PendingMediaTTL),
		activeVideoLocks: make(map[string]struct{}),
		stopPrune:        make(chan struct{}),
	}

	go func() {
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-h.stopPrune:
				return
			case <-ticker.C:
				h.pending.Prune()
			}
		}
	}()

	return h
}

func (h *Handler) Close() {
	h.closeOnce.Do(func() {
		close(h.stopPrune)
		h.pending.Close()
	})
}

func (h *Handler) HandleMessage(ctx context.Context, evt *events.Message) {
	if evt == nil || evt.Message == nil || evt.Info.IsFromMe {
		return
	}

	chat := evt.Info.Chat
	if chat.IsEmpty() || evt.Info.IsGroup || chat.Server == types.BroadcastServer || chat.IsBroadcastList() {
		return
	}
	jidStr := chat.ToNonAD().String()
	if hygiene.IsExcludedJID(jidStr) {
		return
	}
	senderStr := evt.Info.Sender.ToNonAD().String()

	inRef := incomingEventToRef(evt)
	if h.hygiene != nil {
		needsArchive := h.hygiene.Store().RecordIncoming(jidStr, inRef)
		if needsArchive {
			go h.hygiene.ArchiveChat(ctx, jidStr, inRef)
		}
	}

	content := events.UnwrapMessage(evt.Message)
	if content == nil {
		return
	}

	if h.limiter != nil && !h.limiter.Allow() {
		log.Printf("[RateLimit] Batas %d chat/menit tercapai. Pesan %s diabaikan.", h.cfg.MaxChatsPerMinute, evt.Info.ID)
		return
	}

	go func() {
		if sleepJitter(ctx, 150*time.Millisecond, 400*time.Millisecond) {
			h.msg.MarkRead(ctx, chat, evt.Info.Sender, evt.Info.ID)
		}
	}()

	rawText := extractText(content)
	text := strings.ToLower(strings.TrimSpace(rawText))
	firstToken := firstCommandToken(text)

	isSoundSticker := firstToken == ".sa"
	isVSticker := firstToken == ".sv"
	isSticker := firstToken == ".s"
	isCancel := text == "/cancel"
	isHelp := text == "/help"
	isStatus := text == "/status"
	isCommand := isSoundSticker || isVSticker || isSticker || isCancel || isHelp || isStatus

	quoted := extractQuotedMessage(content)

	// Check if an incoming non-command audio or image completes a pending photo+audio association.
	pendingKind := h.pending.PeekKind(jidStr, senderStr)
	isPendingAudioFollowUp := !isCommand && content.GetAudioMessage() != nil && pendingKind == pendingKindPhoto
	isPendingPhotoFollowUp := !isCommand && content.GetImageMessage() != nil && rawText == "" && pendingKind == pendingKindAudio

	if isCommand || isPendingAudioFollowUp || isPendingPhotoFollowUp {
		go h.msg.SetPresence(ctx, chat, types.ChatPresenceComposing)
		sleepJitter(ctx, 150*time.Millisecond, 350*time.Millisecond)
		defer func() {
			go h.msg.SetPresence(ctx, chat, types.ChatPresencePaused)
		}()
	}

	switch {
	case isSoundSticker:
		h.handleSoundStickerCommand(ctx, evt, rawText, content, quoted)
	case isPendingAudioFollowUp:
		h.completePendingPhotoWithAudio(ctx, evt, content.GetAudioMessage(), media.DefaultSoundStickerOptions(), nil)
	case isPendingPhotoFollowUp:
		h.completePendingAudioWithPhoto(ctx, evt, content.GetImageMessage(), media.DefaultSoundStickerOptions(), nil)
	case isCancel:
		if h.pending.Cancel(jidStr, senderStr) {
			h.sendTrackedText(ctx, chat, "Pembuatan Sound Sticker dibatalkan.", evt)
		} else {
			h.sendTrackedText(ctx, chat, "Tidak ada proses Sound Sticker yang sedang menunggu.", evt)
		}
	case isVSticker:
		h.handleVStickerCommand(ctx, evt, rawText, content, quoted)
	case isSticker:
		h.handleStickerCommand(ctx, evt, rawText, content, quoted)
	case isHelp:
		h.sendTrackedText(ctx, chat, HelpMessage, evt)
	case isStatus:
		h.sendTrackedText(ctx, chat, "ready", evt)
	}
}

func sleepJitter(ctx context.Context, minD, maxD time.Duration) bool {
	if maxD <= 0 {
		return ctx.Err() == nil
	}
	d := minD
	if maxD > minD {
		if n, err := rand.Int(rand.Reader, big.NewInt(int64(maxD-minD)+1)); err == nil {
			d += time.Duration(n.Int64())
		}
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func firstCommandToken(text string) string {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func (h *Handler) sendTrackedText(ctx context.Context, chat types.JID, text string, quoted *events.Message) *hygiene.MessageRef {
	ref, err := h.msg.SendText(ctx, chat, text, quoted)
	if err != nil {
		log.Printf("Failed to send text reply to %s: %v", chat.String(), err)
		return nil
	}
	if ref != nil && h.hygiene != nil {
		h.hygiene.Store().RecordOutgoing(chat.ToNonAD().String(), ref)
	}
	return ref
}

func (h *Handler) sendTrackedSticker(ctx context.Context, chat types.JID, webpBytes []byte, isAnimated bool, quoted *events.Message) (*hygiene.MessageRef, error) {
	ref, err := h.msg.SendSticker(ctx, chat, webpBytes, isAnimated, quoted)
	if err != nil {
		return nil, err
	}
	if ref != nil && h.hygiene != nil {
		h.hygiene.Store().RecordOutgoing(chat.ToNonAD().String(), ref)
	}
	return ref, nil
}

func (h *Handler) sendTrackedSoundSticker(ctx context.Context, chat types.JID, assets *media.SoundStickerAssets, quoted *events.Message) (*hygiene.MessageRef, error) {
	ref, err := h.msg.SendSoundSticker(ctx, chat, assets, quoted)
	if err != nil {
		return nil, err
	}
	if ref != nil && h.hygiene != nil {
		h.hygiene.Store().RecordOutgoing(chat.ToNonAD().String(), ref)
	}
	return ref, nil
}

func (h *Handler) resolvePackMeta(pack, author string) (string, string) {
	packName := strings.TrimSpace(pack)
	if packName == "" {
		packName = h.cfg.PackName
	}
	packPub := strings.TrimSpace(author)
	if packPub == "" {
		packPub = h.cfg.PackPublisher
	}
	return packName, packPub
}

func (h *Handler) handleSoundStickerCommand(ctx context.Context, evt *events.Message, rawText string, content, quoted *waE2E.Message) {
	chat := evt.Info.Chat
	jidStr := chat.ToNonAD().String()
	senderStr := evt.Info.Sender.ToNonAD().String()

	parsed := media.ParseSoundStickerCommand(rawText)
	if !parsed.Valid {
		h.sendTrackedText(ctx, chat, parsed.Error, evt)
		return
	}

	// Direct 1-step pairing: photo caption .sa replying to an audio message.
	if content.GetImageMessage() != nil && quoted.GetAudioMessage() != nil {
		h.processDirectPhotoAudioSoundSticker(ctx, evt, content.GetImageMessage(), quoted.GetAudioMessage(), parsed.Options, parsed.Warning)
		return
	}

	// Scenario A & C: Video (direct caption or quoted).
	targetVideo := quoted.GetVideoMessage()
	if targetVideo == nil {
		targetVideo = content.GetVideoMessage()
	}
	if targetVideo != nil {
		h.processVideoSoundSticker(ctx, evt, targetVideo, parsed.Options, parsed.Warning)
		return
	}

	// Scenario B (Photo): direct image caption or quoted image.
	targetImg := content.GetImageMessage()
	if targetImg == nil {
		targetImg = quoted.GetImageMessage()
	}
	if targetImg != nil {
		if h.pending.PeekKind(jidStr, senderStr) == pendingKindAudio {
			h.completePendingAudioWithPhoto(ctx, evt, targetImg, parsed.Options, parsed.Explicit)
			return
		}
		h.savePendingPhoto(ctx, evt, targetImg, parsed.Options, parsed.Warning)
		return
	}

	// Scenario B (Audio): quoted audio message.
	targetAud := quoted.GetAudioMessage()
	if targetAud == nil {
		targetAud = content.GetAudioMessage()
	}
	if targetAud != nil {
		if h.pending.PeekKind(jidStr, senderStr) == pendingKindPhoto {
			h.completePendingPhotoWithAudio(ctx, evt, targetAud, parsed.Options, parsed.Explicit)
			return
		}
		h.savePendingAudio(ctx, evt, targetAud, parsed.Options, parsed.Warning)
		return
	}

	h.sendTrackedText(ctx, chat, "Kirim atau balas video, gambar, atau audio dengan perintah .sa.", evt)
}

func (h *Handler) processVideoSoundSticker(ctx context.Context, evt *events.Message, videoMsg *waE2E.VideoMessage, opts media.SoundStickerOptions, warning string) {
	chat := evt.Info.Chat
	jidStr := chat.ToNonAD().String()

	if !h.tryLockVideo(jidStr) {
		h.sendTrackedText(ctx, chat, "Tunggu, stiker sebelumnya sedang diproses.", evt)
		return
	}
	defer h.unlockVideo(jidStr)

	if err := h.validateReportedDuration(videoMsg.GetSeconds()); err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	inputPath := h.media.TempFilePath("ssticker_in", ".mp4")
	fallbackOutPath := h.media.TempFilePath("ssticker_fallback", ".webp")
	defer media.SafeRemove(inputPath)
	defer media.SafeRemove(fallbackOutPath)

	h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, "\u23F3")
	defer h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, whatsmeow.RemoveReactionText)

	if warning != "" {
		h.sendTrackedText(ctx, chat, warning, evt)
	}

	if err := h.msg.DownloadVideoToFile(ctx, videoMsg, inputPath, h.cfg.MaxVideoBytes); err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	assets, err := h.media.ProcessVideoToSoundStickerWithOptions(ctx, inputPath, opts)
	if errors.Is(err, media.ErrNoAudioTrack) {
		// Scenario C: video has no audio track -> preserve standard animated sticker behavior.
		vidOpts := media.DefaultVideoStickerOptions()
		vidOpts.Start = opts.Start
		vidOpts.Duration = opts.Duration
		if vidOpts.Duration > 15 {
			vidOpts.Duration = 15
		}
		if opts.Speed >= 0.5 && opts.Speed <= 3.0 {
			vidOpts.Speed = opts.Speed
		}
		vidOpts.Pack = opts.Pack
		vidOpts.Author = opts.Author

		if convErr := h.media.ConvertToVideoStickerWithOptions(ctx, inputPath, fallbackOutPath, vidOpts); convErr != nil {
			h.replyVideoError(ctx, evt, true, convErr)
			return
		}
		rawWebP, readErr := os.ReadFile(fallbackOutPath)
		if readErr != nil {
			h.replyVideoError(ctx, evt, true, readErr)
			return
		}
		packName, packPub := h.resolvePackMeta(opts.Pack, opts.Author)
		stickerBytes := media.AddStickerMetadata(rawWebP, packName, packPub)
		if _, sendErr := h.sendTrackedSticker(ctx, chat, stickerBytes, true, evt); sendErr != nil {
			h.replyVideoError(ctx, evt, true, sendErr)
		}
		return
	}
	if err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	if _, err := h.sendTrackedSoundSticker(ctx, chat, assets, evt); err != nil {
		h.replySoundStickerError(ctx, evt, err)
	}
}

func (h *Handler) savePendingPhoto(ctx context.Context, evt *events.Message, imgMsg *waE2E.ImageMessage, opts media.SoundStickerOptions, warning string) {
	chat := evt.Info.Chat
	jidStr := chat.ToNonAD().String()
	senderStr := evt.Info.Sender.ToNonAD().String()

	if warning != "" {
		h.sendTrackedText(ctx, chat, warning, evt)
	}

	photoPath := h.media.TempFilePath("ss_pending_img", ".img")
	if err := h.msg.DownloadImageToFile(ctx, imgMsg, photoPath, h.cfg.MaxVideoBytes); err != nil {
		media.SafeRemove(photoPath)
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	h.pending.Set(jidStr, senderStr, PendingMedia{
		Kind:      pendingKindPhoto,
		TempPath:  photoPath,
		MessageID: evt.Info.ID,
		Options:   opts,
	})
	h.sendTrackedText(ctx, chat, "Foto diterima. Kirim atau balas pesan audio/voice note dalam 2 menit untuk membuat Sound Sticker (atau kirim /cancel untuk batal).", evt)
}

func (h *Handler) savePendingAudio(ctx context.Context, evt *events.Message, audMsg *waE2E.AudioMessage, opts media.SoundStickerOptions, warning string) {
	chat := evt.Info.Chat
	jidStr := chat.ToNonAD().String()
	senderStr := evt.Info.Sender.ToNonAD().String()

	if warning != "" {
		h.sendTrackedText(ctx, chat, warning, evt)
	}

	if err := h.validateReportedDuration(audMsg.GetSeconds()); err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	audioPath := h.media.TempFilePath("ss_pending_aud", ".audio")
	if err := h.msg.DownloadAudioToFile(ctx, audMsg, audioPath, h.cfg.MaxAudioInputBytes); err != nil {
		media.SafeRemove(audioPath)
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	h.pending.Set(jidStr, senderStr, PendingMedia{
		Kind:      pendingKindAudio,
		TempPath:  audioPath,
		MessageID: evt.Info.ID,
		Options:   opts,
	})
	h.sendTrackedText(ctx, chat, "Audio diterima. Kirim atau balas gambar dalam 2 menit untuk membuat Sound Sticker (atau kirim /cancel untuk batal).", evt)
}

func (h *Handler) completePendingPhotoWithAudio(ctx context.Context, evt *events.Message, audMsg *waE2E.AudioMessage, overrideOpts media.SoundStickerOptions, explicit map[string]bool) {
	chat := evt.Info.Chat
	jidStr := chat.ToNonAD().String()
	senderStr := evt.Info.Sender.ToNonAD().String()

	pendingPhoto, ok := h.pending.Take(jidStr, senderStr)
	if !ok || pendingPhoto.Kind != pendingKindPhoto {
		h.sendTrackedText(ctx, chat, "Sesi foto sudah kedaluwarsa. Kirim ulang gambar dengan .sa.", evt)
		return
	}
	defer media.SafeRemove(pendingPhoto.TempPath)

	if !h.tryLockVideo(jidStr) {
		h.sendTrackedText(ctx, chat, "Tunggu, stiker sebelumnya sedang diproses.", evt)
		return
	}
	defer h.unlockVideo(jidStr)

	if err := h.validateReportedDuration(audMsg.GetSeconds()); err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	audioPath := h.media.TempFilePath("ss_aud_in", ".audio")
	defer media.SafeRemove(audioPath)

	h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, "\u23F3")
	defer h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, whatsmeow.RemoveReactionText)

	if err := h.msg.DownloadAudioToFile(ctx, audMsg, audioPath, h.cfg.MaxAudioInputBytes); err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	mergedOpts := media.MergeSoundStickerOptions(pendingPhoto.Options, overrideOpts, explicit)
	h.finishPhotoAudioSoundSticker(ctx, evt, pendingPhoto.TempPath, audioPath, mergedOpts)
}

func (h *Handler) completePendingAudioWithPhoto(ctx context.Context, evt *events.Message, imgMsg *waE2E.ImageMessage, overrideOpts media.SoundStickerOptions, explicit map[string]bool) {
	chat := evt.Info.Chat
	jidStr := chat.ToNonAD().String()
	senderStr := evt.Info.Sender.ToNonAD().String()

	pendingAudio, ok := h.pending.Take(jidStr, senderStr)
	if !ok || pendingAudio.Kind != pendingKindAudio {
		h.sendTrackedText(ctx, chat, "Sesi audio sudah kedaluwarsa. Balas audio dengan .sa lalu kirim gambar.", evt)
		return
	}
	defer media.SafeRemove(pendingAudio.TempPath)

	if !h.tryLockVideo(jidStr) {
		h.sendTrackedText(ctx, chat, "Tunggu, stiker sebelumnya sedang diproses.", evt)
		return
	}
	defer h.unlockVideo(jidStr)

	photoPath := h.media.TempFilePath("ss_img_in", ".img")
	defer media.SafeRemove(photoPath)

	h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, "\u23F3")
	defer h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, whatsmeow.RemoveReactionText)

	if err := h.msg.DownloadImageToFile(ctx, imgMsg, photoPath, h.cfg.MaxVideoBytes); err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	mergedOpts := media.MergeSoundStickerOptions(pendingAudio.Options, overrideOpts, explicit)
	h.finishPhotoAudioSoundSticker(ctx, evt, photoPath, pendingAudio.TempPath, mergedOpts)
}

func (h *Handler) processDirectPhotoAudioSoundSticker(ctx context.Context, evt *events.Message, imgMsg *waE2E.ImageMessage, audMsg *waE2E.AudioMessage, opts media.SoundStickerOptions, warning string) {
	chat := evt.Info.Chat
	jidStr := chat.ToNonAD().String()

	if !h.tryLockVideo(jidStr) {
		h.sendTrackedText(ctx, chat, "Tunggu, stiker sebelumnya sedang diproses.", evt)
		return
	}
	defer h.unlockVideo(jidStr)

	if err := h.validateReportedDuration(audMsg.GetSeconds()); err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	photoPath := h.media.TempFilePath("ss_direct_img", ".img")
	audioPath := h.media.TempFilePath("ss_direct_aud", ".audio")
	defer media.SafeRemove(photoPath)
	defer media.SafeRemove(audioPath)

	h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, "\u23F3")
	defer h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, whatsmeow.RemoveReactionText)

	if warning != "" {
		h.sendTrackedText(ctx, chat, warning, evt)
	}

	if err := h.msg.DownloadImageToFile(ctx, imgMsg, photoPath, h.cfg.MaxVideoBytes); err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}
	if err := h.msg.DownloadAudioToFile(ctx, audMsg, audioPath, h.cfg.MaxAudioInputBytes); err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}

	h.finishPhotoAudioSoundSticker(ctx, evt, photoPath, audioPath, opts)
}

func (h *Handler) finishPhotoAudioSoundSticker(ctx context.Context, evt *events.Message, photoPath, audioPath string, opts media.SoundStickerOptions) {
	assets, err := h.media.ProcessPhotoAudioToSoundStickerWithOptions(ctx, photoPath, audioPath, opts)
	if err != nil {
		h.replySoundStickerError(ctx, evt, err)
		return
	}
	if _, err := h.sendTrackedSoundSticker(ctx, evt.Info.Chat, assets, evt); err != nil {
		h.replySoundStickerError(ctx, evt, err)
	}
}

func (h *Handler) replySoundStickerError(ctx context.Context, evt *events.Message, err error) {
	if ctx.Err() != nil || errors.Is(err, media.ErrMediaPoolClosed) {
		return
	}
	log.Printf("[ssticker] Error: %v", err)
	reply := "Gagal membuat Sound Sticker. Coba media lain."
	if msg, ok := media.IsUserError(err); ok {
		reply = msg
	}
	h.sendTrackedText(ctx, evt.Info.Chat, reply, evt)
}

func (h *Handler) handleVStickerCommand(ctx context.Context, evt *events.Message, rawText string, content, quoted *waE2E.Message) {
	parsed := media.ParseVStickerCommand(rawText)
	if !parsed.Valid {
		h.sendTrackedText(ctx, evt.Info.Chat, parsed.Error, evt)
		return
	}

	mediaScope := quoted
	if mediaScope == nil && (content.GetVideoMessage() != nil || content.GetImageMessage() != nil) {
		mediaScope = content
	}
	h.processVideoTask(ctx, evt, mediaScope, true, parsed.Options, media.DefaultImageStickerOptions(), parsed.Warning)
}

func (h *Handler) handleStickerCommand(ctx context.Context, evt *events.Message, rawText string, content, quoted *waE2E.Message) {
	parsed := media.ParseImageStickerCommand(rawText)
	if !parsed.Valid {
		h.sendTrackedText(ctx, evt.Info.Chat, parsed.Error, evt)
		return
	}

	if quoted.GetVideoMessage() != nil || content.GetVideoMessage() != nil {
		mediaScope := quoted
		if mediaScope == nil && content.GetVideoMessage() != nil {
			mediaScope = content
		}
		h.processVideoTask(ctx, evt, mediaScope, false, media.DefaultVideoStickerOptions(), parsed.Options, "")
		return
	}

	targetImg := content.GetImageMessage()
	if targetImg == nil {
		targetImg = quoted.GetImageMessage()
	}
	if targetImg != nil {
		h.handleImageSticker(ctx, evt, targetImg, parsed.Options)
		return
	}

	h.sendTrackedText(ctx, evt.Info.Chat, "Balas sebuah video atau gambar dengan perintah ini.", evt)
}

func (h *Handler) handleImageSticker(ctx context.Context, evt *events.Message, imgMsg *waE2E.ImageMessage, opts media.ImageStickerOptions) {
	chat := evt.Info.Chat
	imgPath := h.media.TempFilePath("img_in", ".img")
	defer media.SafeRemove(imgPath)

	if err := h.msg.DownloadImageToFile(ctx, imgMsg, imgPath, h.cfg.MaxMediaBytes); err != nil {
		if ctx.Err() != nil {
			return
		}
		log.Printf("Failed to create sticker: %v", err)
		reply := "failed"
		if msg, ok := media.IsUserError(err); ok {
			reply = msg
		}
		h.sendTrackedText(ctx, chat, reply, evt)
		return
	}
	stickerBytes, err := h.media.ConvertImageFileToStickerWithOptions(ctx, imgPath, opts)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, media.ErrMediaPoolClosed) {
			return
		}
		log.Printf("Failed to create sticker: %v", err)
		reply := "failed"
		if msg, ok := media.IsUserError(err); ok {
			reply = msg
		}
		h.sendTrackedText(ctx, chat, reply, evt)
		return
	}
	if _, err := h.sendTrackedSticker(ctx, chat, stickerBytes, false, nil); err != nil {
		log.Printf("Failed to create sticker: %v", err)
		h.sendTrackedText(ctx, chat, "failed", evt)
	}
}

func (h *Handler) validateReportedDuration(reportedSec uint32) error {
	if h.cfg.MaxMediaDurationSec > 0 && reportedSec > uint32(h.cfg.MaxMediaDurationSec) {
		return media.NewUserError(fmt.Sprintf("Durasi media terlalu panjang (maks %d detik).", h.cfg.MaxMediaDurationSec))
	}
	return nil
}

func (h *Handler) processVideoTask(
	ctx context.Context,
	evt *events.Message,
	mediaScope *waE2E.Message,
	isAnimated bool,
	vidOpts media.VideoStickerOptions,
	imgOpts media.ImageStickerOptions,
	warning string,
) {
	chat := evt.Info.Chat
	jidStr := chat.ToNonAD().String()

	if mediaScope == nil {
		h.sendTrackedText(ctx, chat, "Balas sebuah video dengan perintah ini.", evt)
		return
	}

	videoMsg := mediaScope.GetVideoMessage()
	if videoMsg == nil {
		errText := "Media tidak didukung. Kirim video."
		if isAnimated && mediaScope.GetImageMessage() != nil {
			errText = ".sv hanya untuk video. Untuk gambar, gunakan .s."
		} else if mediaScope.GetConversation() != "" || mediaScope.GetExtendedTextMessage() != nil {
			errText = "Balas sebuah video atau gambar dengan perintah ini."
		}
		h.sendTrackedText(ctx, chat, errText, evt)
		return
	}

	if err := h.validateReportedDuration(videoMsg.GetSeconds()); err != nil {
		h.replyVideoError(ctx, evt, isAnimated, err)
		return
	}

	if !h.tryLockVideo(jidStr) {
		h.sendTrackedText(ctx, chat, "Tunggu, stiker sebelumnya sedang diproses.", evt)
		return
	}
	defer h.unlockVideo(jidStr)

	prefix := "vsticker"
	if !isAnimated {
		prefix = "vsticker_static"
	}
	inputPath := h.media.TempFilePath(prefix+"_in", ".mp4")
	outputPath := h.media.TempFilePath(prefix+"_out", ".webp")
	defer media.SafeRemove(inputPath)
	defer media.SafeRemove(outputPath)

	h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, "\u23F3")
	defer h.msg.SendReaction(ctx, chat, evt.Info.Sender, evt.Info.ID, whatsmeow.RemoveReactionText)

	if warning != "" {
		h.sendTrackedText(ctx, chat, warning, evt)
	}

	if err := h.msg.DownloadVideoToFile(ctx, videoMsg, inputPath, h.cfg.MaxVideoBytes); err != nil {
		h.replyVideoError(ctx, evt, isAnimated, err)
		return
	}

	var convErr error
	var packName, packPub string
	if isAnimated {
		convErr = h.media.ConvertToVideoStickerWithOptions(ctx, inputPath, outputPath, vidOpts)
		packName, packPub = h.resolvePackMeta(vidOpts.Pack, vidOpts.Author)
	} else {
		convErr = h.media.ConvertToStaticStickerWithOptions(ctx, inputPath, outputPath, imgOpts)
		packName, packPub = h.resolvePackMeta(imgOpts.Pack, imgOpts.Author)
	}
	if convErr != nil {
		h.replyVideoError(ctx, evt, isAnimated, convErr)
		return
	}

	rawWebP, err := os.ReadFile(outputPath)
	if err != nil {
		h.replyVideoError(ctx, evt, isAnimated, err)
		return
	}

	stickerBytes := media.AddStickerMetadata(rawWebP, packName, packPub)
	if _, err := h.sendTrackedSticker(ctx, chat, stickerBytes, isAnimated, evt); err != nil {
		h.replyVideoError(ctx, evt, isAnimated, err)
		return
	}

	if !isAnimated {
		h.sendTrackedText(
			ctx,
			chat,
			"Stiker statis dibuat dari frame pertama video. Gunakan .sv untuk stiker bergerak.",
			evt,
		)
	}
}

func (h *Handler) replyVideoError(ctx context.Context, evt *events.Message, isAnimated bool, err error) {
	if ctx.Err() != nil || errors.Is(err, media.ErrMediaPoolClosed) {
		return
	}
	log.Printf("[vsticker] Error: %v", err)
	reply := "Gagal membuat stiker. Coba video lain."
	if isAnimated {
		reply = "Gagal membuat stiker video. Coba video lain."
	}
	if msg, ok := media.IsUserError(err); ok {
		reply = msg
	}
	h.sendTrackedText(ctx, evt.Info.Chat, reply, evt)
}

func (h *Handler) tryLockVideo(jid string) bool {
	h.videoLockMu.Lock()
	defer h.videoLockMu.Unlock()
	if _, busy := h.activeVideoLocks[jid]; busy {
		return false
	}
	h.activeVideoLocks[jid] = struct{}{}
	return true
}

func (h *Handler) unlockVideo(jid string) {
	h.videoLockMu.Lock()
	delete(h.activeVideoLocks, jid)
	h.videoLockMu.Unlock()
}

func extractText(msg *waE2E.Message) string {
	if msg == nil {
		return ""
	}
	if c := msg.GetConversation(); c != "" {
		return c
	}
	if t := msg.GetExtendedTextMessage().GetText(); t != "" {
		return t
	}
	if capImg := msg.GetImageMessage().GetCaption(); capImg != "" {
		return capImg
	}
	if capVid := msg.GetVideoMessage().GetCaption(); capVid != "" {
		return capVid
	}
	return ""
}

func extractQuotedMessage(msg *waE2E.Message) *waE2E.Message {
	if msg == nil {
		return nil
	}
	var ci *waE2E.ContextInfo
	switch {
	case msg.GetExtendedTextMessage().GetContextInfo() != nil:
		ci = msg.GetExtendedTextMessage().GetContextInfo()
	case msg.GetImageMessage().GetContextInfo() != nil:
		ci = msg.GetImageMessage().GetContextInfo()
	case msg.GetVideoMessage().GetContextInfo() != nil:
		ci = msg.GetVideoMessage().GetContextInfo()
	case msg.GetAudioMessage().GetContextInfo() != nil:
		ci = msg.GetAudioMessage().GetContextInfo()
	}
	if ci == nil || ci.GetQuotedMessage() == nil {
		return nil
	}
	return events.UnwrapMessage(ci.GetQuotedMessage())
}

func incomingEventToRef(evt *events.Message) *hygiene.MessageRef {
	if evt == nil || evt.Info.ID == "" {
		return nil
	}
	ts := evt.Info.Timestamp.Unix()
	if ts <= 0 {
		ts = time.Now().Unix()
	}
	return &hygiene.MessageRef{
		Key: hygiene.MessageKeyRef{
			RemoteJID: evt.Info.Chat.ToNonAD().String(),
			ID:        evt.Info.ID,
			FromMe:    evt.Info.IsFromMe,
		},
		MessageTimestamp: ts,
	}
}
