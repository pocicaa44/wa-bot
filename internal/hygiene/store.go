package hygiene

import (
	"encoding/json"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"whatsapp-sticker-bot/internal/config"
)

const (
	saveDebounce             = time.Second
	maxStoredMessagesPerChat = 5000
)

type MessageKeyRef struct {
	RemoteJID   string `json:"remoteJid"`
	ID          string `json:"id"`
	FromMe      bool   `json:"fromMe"`
	Participant string `json:"participant,omitempty"`
}

type MessageRef struct {
	Key              MessageKeyRef `json:"key"`
	MessageTimestamp int64         `json:"messageTimestamp"`
}

type ChatEntry struct {
	FirstSeen     int64         `json:"firstSeen"`
	LastActivity  int64         `json:"lastActivity"`
	LastClearedAt int64         `json:"lastClearedAt"`
	Archived      bool          `json:"archived"`
	Deleted       bool          `json:"deleted,omitempty"`
	LastMessage   *MessageRef   `json:"lastMessage"`
	Messages      []*MessageRef `json:"messages,omitempty"`
}

func IsExcludedJID(jid string) bool {
	if jid == "" {
		return true
	}
	return strings.HasSuffix(jid, "@g.us") ||
		jid == "status@broadcast" ||
		strings.HasSuffix(jid, "@broadcast")
}

type Store struct {
	mu       sync.Mutex
	filePath string
	dataDir  string
	entries  map[string]*ChatEntry

	dirty     bool
	saveTimer *time.Timer
	writeMu   sync.Mutex
	nowFn     func() time.Time
}

func NewStore(dataDir, filePath string) *Store {
	return &Store{
		filePath: filePath,
		dataDir:  dataDir,
		entries:  make(map[string]*ChatEntry),
		nowFn:    time.Now,
	}
}

func (s *Store) Load() error {
	if err := s.Flush(); err != nil {
		return err
	}
	if err := config.EnsureDir(s.dataDir); err != nil {
		return err
	}

	raw, err := os.ReadFile(s.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			s.mu.Lock()
			s.entries = make(map[string]*ChatEntry)
			s.mu.Unlock()
			log.Printf("[Hygiene] Loaded 0 JID")
			return nil
		}
		return err
	}

	var parsed map[string]json.RawMessage
	if err := json.Unmarshal(raw, &parsed); err != nil {
		s.mu.Lock()
		s.entries = make(map[string]*ChatEntry)
		s.mu.Unlock()
		log.Printf("[Hygiene] Loaded 0 JID")
		return nil
	}

	nowMs := s.nowFn().UnixMilli()
	next := make(map[string]*ChatEntry, len(parsed))
	for jid, rawVal := range parsed {
		if IsExcludedJID(jid) {
			continue
		}
		if entry := normalizeEntry(rawVal, nowMs); entry != nil {
			next[jid] = entry
		}
	}

	s.mu.Lock()
	s.entries = next
	count := len(s.entries)
	s.mu.Unlock()

	log.Printf("[Hygiene] Loaded %d JID", count)
	return nil
}

func normalizeEntry(raw json.RawMessage, nowMs int64) *ChatEntry {
	var legacyTs float64
	if err := json.Unmarshal(raw, &legacyTs); err == nil {
		ts := int64(legacyTs)
		return &ChatEntry{
			FirstSeen:     ts,
			LastActivity:  ts,
			LastClearedAt: 0,
			Archived:      false,
			LastMessage:   nil,
		}
	}

	var entry ChatEntry
	if err := json.Unmarshal(raw, &entry); err != nil {
		return nil
	}
	if entry.FirstSeen == 0 {
		entry.FirstSeen = nowMs
	}
	if entry.LastActivity == 0 {
		entry.LastActivity = entry.FirstSeen
	}
	fallbackSec := entry.LastActivity / 1000
	if entry.LastMessage != nil {
		entry.LastMessage = cloneMessageRef(entry.LastMessage)
		if entry.LastMessage.Key.ID == "" {
			entry.LastMessage = nil
		} else if entry.LastMessage.MessageTimestamp <= 0 {
			entry.LastMessage.MessageTimestamp = fallbackSec
		}
	}
	if len(entry.Messages) > 0 {
		normalized := make([]*MessageRef, 0, len(entry.Messages))
		for _, m := range entry.Messages {
			if m == nil || m.Key.ID == "" {
				continue
			}
			cp := cloneMessageRef(m)
			if cp.MessageTimestamp <= 0 {
				cp.MessageTimestamp = fallbackSec
			}
			normalized = upsertMessageRef(normalized, cp)
		}
		entry.Messages = normalized
	} else if !entry.Deleted && entry.LastMessage != nil {
		entry.Messages = []*MessageRef{cloneMessageRef(entry.LastMessage)}
	}
	return &entry
}

func cloneMessageRef(ref *MessageRef) *MessageRef {
	if ref == nil {
		return nil
	}
	cp := *ref
	return &cp
}

func cloneChatEntry(entry *ChatEntry) ChatEntry {
	cp := *entry
	cp.LastMessage = cloneMessageRef(entry.LastMessage)
	if len(entry.Messages) > 0 {
		cp.Messages = make([]*MessageRef, len(entry.Messages))
		for i, m := range entry.Messages {
			cp.Messages[i] = cloneMessageRef(m)
		}
	}
	return cp
}

func messageRefLookupKey(ref *MessageRef) string {
	if ref == nil {
		return ""
	}
	if ref.Key.FromMe {
		return "1|" + ref.Key.ID
	}
	return "0|" + ref.Key.ID
}

func upsertMessageRef(msgs []*MessageRef, ref *MessageRef) []*MessageRef {
	if ref == nil || ref.Key.ID == "" {
		return msgs
	}
	for _, existing := range msgs {
		if existing != nil && existing.Key.ID == ref.Key.ID && existing.Key.FromMe == ref.Key.FromMe {
			if ref.MessageTimestamp > 0 {
				existing.MessageTimestamp = ref.MessageTimestamp
			}
			if ref.Key.RemoteJID != "" {
				existing.Key.RemoteJID = ref.Key.RemoteJID
			}
			if ref.Key.Participant != "" {
				existing.Key.Participant = ref.Key.Participant
			}
			return msgs
		}
	}
	msgs = append(msgs, cloneMessageRef(ref))
	if len(msgs) > maxStoredMessagesPerChat {
		excess := len(msgs) - maxStoredMessagesPerChat
		copy(msgs, msgs[excess:])
		for i := len(msgs) - excess; i < len(msgs); i++ {
			msgs[i] = nil
		}
		msgs = msgs[:maxStoredMessagesPerChat]
	}
	return msgs
}

func (s *Store) RecordIncoming(jid string, ref *MessageRef) bool {
	if IsExcludedJID(jid) {
		return false
	}

	nowMs := s.nowFn().UnixMilli()
	cp := cloneMessageRef(ref)
	if cp != nil && cp.Key.ID != "" && cp.MessageTimestamp <= 0 {
		cp.MessageTimestamp = nowMs / 1000
	}

	s.mu.Lock()
	existing, ok := s.entries[jid]
	if ok {
		existing.LastActivity = nowMs
		existing.Deleted = false
		if cp != nil && cp.Key.ID != "" {
			existing.LastMessage = cp
			existing.Messages = upsertMessageRef(existing.Messages, cp)
		}
	} else {
		var msgs []*MessageRef
		if cp != nil && cp.Key.ID != "" {
			msgs = []*MessageRef{cloneMessageRef(cp)}
		}
		s.entries[jid] = &ChatEntry{
			FirstSeen:     nowMs,
			LastActivity:  nowMs,
			LastClearedAt: 0,
			Archived:      false,
			Deleted:       false,
			LastMessage:   cp,
			Messages:      msgs,
		}
	}
	needsArchive := !s.entries[jid].Archived
	s.scheduleSaveLocked()
	s.mu.Unlock()
	return needsArchive
}

func (s *Store) RecordOutgoing(jid string, ref *MessageRef) {
	if IsExcludedJID(jid) || ref == nil || ref.Key.ID == "" {
		return
	}

	nowMs := s.nowFn().UnixMilli()
	cp := cloneMessageRef(ref)
	if cp.MessageTimestamp <= 0 {
		cp.MessageTimestamp = nowMs / 1000
	}

	s.mu.Lock()
	if existing, ok := s.entries[jid]; ok {
		existing.LastActivity = nowMs
		existing.Deleted = false
		existing.LastMessage = cp
		existing.Messages = upsertMessageRef(existing.Messages, cp)
	} else {
		s.entries[jid] = &ChatEntry{
			FirstSeen:     nowMs,
			LastActivity:  nowMs,
			LastClearedAt: 0,
			Archived:      false,
			Deleted:       false,
			LastMessage:   cp,
			Messages:      []*MessageRef{cloneMessageRef(cp)},
		}
	}
	s.scheduleSaveLocked()
	s.mu.Unlock()
}

func (s *Store) MarkArchived(jid string) {
	s.mu.Lock()
	if entry, ok := s.entries[jid]; ok && !entry.Archived {
		entry.Archived = true
		s.scheduleSaveLocked()
	}
	s.mu.Unlock()
}

func (s *Store) MarkCleared(jid string, clearedAtMs int64) {
	s.mu.Lock()
	if entry, ok := s.entries[jid]; ok {
		entry.LastClearedAt = clearedAtMs
		s.scheduleSaveLocked()
	}
	s.mu.Unlock()
}

// MarkMessagesDeleted removes specific expired messages that were deleted for the bot account,
// preserving any newer messages (< retention) in the same chat.
func (s *Store) MarkMessagesDeleted(jid string, deleted []*MessageRef, clearedAtMs int64) {
	if len(deleted) == 0 {
		return
	}
	removeSet := make(map[string]struct{}, len(deleted))
	for _, m := range deleted {
		if key := messageRefLookupKey(m); key != "" {
			removeSet[key] = struct{}{}
		}
	}
	if len(removeSet) == 0 {
		return
	}

	s.mu.Lock()
	if entry, ok := s.entries[jid]; ok {
		kept := make([]*MessageRef, 0, len(entry.Messages))
		for _, m := range entry.Messages {
			if m == nil {
				continue
			}
			if _, drop := removeSet[messageRefLookupKey(m)]; !drop {
				kept = append(kept, m)
			}
		}
		if len(kept) == 0 {
			entry.Messages = nil
		} else {
			entry.Messages = kept
		}
		entry.LastClearedAt = clearedAtMs
		if entry.LastMessage != nil {
			if _, drop := removeSet[messageRefLookupKey(entry.LastMessage)]; drop {
				if len(kept) > 0 {
					entry.LastMessage = cloneMessageRef(kept[len(kept)-1])
				} else {
					entry.LastMessage = nil
				}
			}
		}
		s.scheduleSaveLocked()
	}
	s.mu.Unlock()
}

// MarkDeleted records that the bot-side chat thread and history were deleted.
// Archived is reset to false so a future message from the same user re-archives the reopened chat.
func (s *Store) MarkDeleted(jid string, clearedAtMs int64) {
	s.mu.Lock()
	if entry, ok := s.entries[jid]; ok {
		entry.LastClearedAt = clearedAtMs
		entry.Deleted = true
		entry.Archived = false
		entry.LastMessage = nil
		entry.Messages = nil
		s.scheduleSaveLocked()
	}
	s.mu.Unlock()
}

func (s *Store) Snapshot() map[string]ChatEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]ChatEntry, len(s.entries))
	for jid, entry := range s.entries {
		out[jid] = cloneChatEntry(entry)
	}
	return out
}

func (s *Store) scheduleSaveLocked() {
	s.dirty = true
	if s.saveTimer != nil {
		return
	}
	s.saveTimer = time.AfterFunc(saveDebounce, func() {
		s.mu.Lock()
		s.saveTimer = nil
		s.mu.Unlock()
		if err := s.Flush(); err != nil {
			log.Printf("[Hygiene] Gagal menyimpan state chat: %v", err)
		}
	})
}

func (s *Store) Flush() error {
	s.mu.Lock()
	if s.saveTimer != nil {
		s.saveTimer.Stop()
		s.saveTimer = nil
	}
	s.mu.Unlock()

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	for {
		s.mu.Lock()
		if !s.dirty {
			s.mu.Unlock()
			return nil
		}
		s.dirty = false
		snapshot := make(map[string]ChatEntry, len(s.entries))
		for k, v := range s.entries {
			snapshot[k] = cloneChatEntry(v)
		}
		s.mu.Unlock()

		if err := config.EnsureDir(s.dataDir); err != nil {
			return err
		}
		data, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		tmpPath := s.filePath + ".tmp"
		if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmpPath, s.filePath); err != nil {
			return err
		}
	}
}
