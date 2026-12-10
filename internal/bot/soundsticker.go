package bot

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"whatsapp-sticker-bot/internal/media"
)

const (
	maxPendingAssociations = 128
	pendingKindPhoto       = "photo"
	pendingKindAudio       = "audio"
)

type SoundStickerBuildInput struct {
	VisualUpload  whatsmeow.UploadResponse
	AudioUpload   whatsmeow.UploadResponse
	Width         uint32
	Height        uint32
	AudioSeconds  uint32
	AudioWaveform []byte
	Emojis        []string
	SoundSHA256   string
	Quoted        *events.Message
	Now           time.Time
}

// SoundStickerBuilder constructs a single native WhatsApp Sound Sticker protobuf message:
// Message.AudioStickerMessage (134) -> FutureProofMessage.Message (1) ->
// Message.StickerMessage (26) with Premium (24), Emojis (25), and
// StickerMessage_AudioMessage (26).
type SoundStickerBuilder struct{}

func NewSoundStickerBuilder() *SoundStickerBuilder {
	return &SoundStickerBuilder{}
}

func validateUploadResp(label string, up whatsmeow.UploadResponse) error {
	if up.URL == "" && up.DirectPath == "" {
		return fmt.Errorf("%s upload missing URL and DirectPath", label)
	}
	if len(up.MediaKey) != 32 {
		return fmt.Errorf("%s upload invalid MediaKey length: %d", label, len(up.MediaKey))
	}
	if len(up.FileSHA256) != 32 {
		return fmt.Errorf("%s upload invalid FileSHA256 length: %d", label, len(up.FileSHA256))
	}
	if len(up.FileEncSHA256) != 32 {
		return fmt.Errorf("%s upload invalid FileEncSHA256 length: %d", label, len(up.FileEncSHA256))
	}
	if up.FileLength == 0 {
		return fmt.Errorf("%s upload has zero FileLength", label)
	}
	return nil
}

func (b *SoundStickerBuilder) Build(in SoundStickerBuildInput) (*waE2E.Message, error) {
	if err := validateUploadResp("visual", in.VisualUpload); err != nil {
		return nil, err
	}
	if err := validateUploadResp("audio", in.AudioUpload); err != nil {
		return nil, err
	}

	// Verify plaintext audio SHA-256 matches the sound-sha256 embedded in the WebP EXIF.
	uploadedAudioSHA256B64 := base64.StdEncoding.EncodeToString(in.AudioUpload.FileSHA256)
	if in.SoundSHA256 != "" && uploadedAudioSHA256B64 != in.SoundSHA256 {
		return nil, errors.New("uploaded audio FileSHA256 does not match WebP EXIF sound-sha256")
	}

	width := in.Width
	if width == 0 {
		width = 512
	}
	height := in.Height
	if height == 0 {
		height = 512
	}
	audioSeconds := in.AudioSeconds
	if audioSeconds == 0 {
		audioSeconds = 1
	}

	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	nowSec := now.Unix()
	nowMs := now.UnixMilli()

	emojiStr := strings.Join(in.Emojis, "")
	if emojiStr == "" {
		emojiStr = media.DefaultSoundStickerEmoji
	}

	audioMsg := &waE2E.AudioMessage{
		URL:               proto.String(in.AudioUpload.URL),
		DirectPath:        proto.String(in.AudioUpload.DirectPath),
		MediaKey:          in.AudioUpload.MediaKey,
		FileEncSHA256:     in.AudioUpload.FileEncSHA256,
		FileSHA256:        in.AudioUpload.FileSHA256,
		FileLength:        proto.Uint64(in.AudioUpload.FileLength),
		Mimetype:          proto.String(media.SoundStickerAudioMimetype),
		Seconds:           proto.Uint32(audioSeconds),
		MediaKeyTimestamp: proto.Int64(nowSec),
	}
	if len(in.AudioWaveform) == media.SoundStickerWaveformBars {
		wf := make([]byte, media.SoundStickerWaveformBars)
		copy(wf, in.AudioWaveform)
		audioMsg.Waveform = wf
	}

	stickerMsg := &waE2E.StickerMessage{
		URL:               proto.String(in.VisualUpload.URL),
		DirectPath:        proto.String(in.VisualUpload.DirectPath),
		MediaKey:          in.VisualUpload.MediaKey,
		FileEncSHA256:     in.VisualUpload.FileEncSHA256,
		FileSHA256:        in.VisualUpload.FileSHA256,
		FileLength:        proto.Uint64(in.VisualUpload.FileLength),
		Mimetype:          proto.String("image/webp"),
		Width:             proto.Uint32(width),
		Height:            proto.Uint32(height),
		MediaKeyTimestamp: proto.Int64(nowSec),
		IsAnimated:        proto.Bool(true),
		StickerSentTS:     proto.Int64(nowMs),
		IsAvatar:          proto.Bool(false),
		IsAiSticker:       proto.Bool(false),
		IsLottie:          proto.Bool(false),
		Premium:           proto.Int32(0),
		Emojis:            proto.String(emojiStr),
		Audio: &waE2E.StickerMessage_AudioMessage{
			AudioMessage: audioMsg,
		},
	}
	if in.Quoted != nil {
		stickerMsg.ContextInfo = buildQuoteContext(in.Quoted)
	}

	return &waE2E.Message{
		AudioStickerMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{
				StickerMessage: stickerMsg,
			},
		},
	}, nil
}

type PendingKey struct {
	ChatJID   string
	SenderJID string
}

type PendingMedia struct {
	Kind      string
	TempPath  string
	MessageID string
	Options   media.SoundStickerOptions
	ExpiresAt time.Time
}

// PendingMediaStore holds short-lived per-(chat, sender) media files for pairing
// a separate photo and audio message into one Sound Sticker.
type PendingMediaStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[PendingKey]*PendingMedia
	nowFn   func() time.Time
}

func NewPendingMediaStore(ttl time.Duration) *PendingMediaStore {
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	return &PendingMediaStore{
		ttl:     ttl,
		entries: make(map[PendingKey]*PendingMedia),
		nowFn:   time.Now,
	}
}

func (s *PendingMediaStore) Set(chatJID, senderJID string, item PendingMedia) {
	key := PendingKey{ChatJID: chatJID, SenderJID: senderJID}
	now := s.nowFn()
	item.ExpiresAt = now.Add(s.ttl)

	s.mu.Lock()
	s.pruneLocked(now)

	if prev, ok := s.entries[key]; ok {
		media.SafeRemove(prev.TempPath)
	}
	if len(s.entries) >= maxPendingAssociations {
		var oldestKey PendingKey
		var oldestExp time.Time
		first := true
		for k, v := range s.entries {
			if first || v.ExpiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.ExpiresAt
				first = false
			}
		}
		if !first {
			media.SafeRemove(s.entries[oldestKey].TempPath)
			delete(s.entries, oldestKey)
		}
	}

	cp := item
	s.entries[key] = &cp
	s.mu.Unlock()
}

func (s *PendingMediaStore) PeekKind(chatJID, senderJID string) string {
	key := PendingKey{ChatJID: chatJID, SenderJID: senderJID}
	now := s.nowFn()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)

	entry, ok := s.entries[key]
	if !ok {
		return ""
	}
	return entry.Kind
}

func (s *PendingMediaStore) Take(chatJID, senderJID string) (*PendingMedia, bool) {
	key := PendingKey{ChatJID: chatJID, SenderJID: senderJID}
	now := s.nowFn()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)

	entry, ok := s.entries[key]
	if !ok {
		return nil, false
	}
	delete(s.entries, key)
	return entry, true
}

func (s *PendingMediaStore) Cancel(chatJID, senderJID string) bool {
	entry, ok := s.Take(chatJID, senderJID)
	if !ok {
		return false
	}
	media.SafeRemove(entry.TempPath)
	return true
}

func (s *PendingMediaStore) Prune() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pruneLocked(s.nowFn())
}

func (s *PendingMediaStore) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.entries {
		media.SafeRemove(v.TempPath)
		delete(s.entries, k)
	}
}

func (s *PendingMediaStore) pruneLocked(now time.Time) int {
	removed := 0
	for k, v := range s.entries {
		if !now.Before(v.ExpiresAt) {
			media.SafeRemove(v.TempPath)
			delete(s.entries, k)
			removed++
		}
	}
	return removed
}
