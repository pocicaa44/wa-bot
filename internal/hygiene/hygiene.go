package hygiene

import (
	"context"
	"errors"
	"log"
	"math/rand"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const (
	initialSyncGrace = 8 * time.Second
	appStateRetryGap = 10 * time.Second
)

type AppStateBackend interface {
	HasAppStateKey(ctx context.Context) (bool, error)
	FetchAppState(ctx context.Context, name appstate.WAPatchName, fullSync, onlyIfNotSynced bool) error
	SendAppState(ctx context.Context, patch appstate.PatchInfo) error
}

// AltJIDResolver optionally resolves an alternate JID (such as PN <-> LID)
// so bot-side delete/clear patches target whichever chat key the primary device uses.
type AltJIDResolver interface {
	ResolveAltJID(ctx context.Context, jid types.JID) (types.JID, bool)
}

type Manager struct {
	store           *Store
	backend         AppStateBackend
	retention       time.Duration
	cleanupInterval time.Duration
	syncGrace       time.Duration

	// opMu serializes all WhatsApp App State operations (archive, clear, flush)
	// because whatsmeow.Client.SendAppState is not safe for concurrent updates on the same collection.
	opMu sync.Mutex

	mu              sync.Mutex
	pendingArchives map[string]*MessageRef
	warnedAppState  bool
	syncSession     int64
	cleanupCancel   context.CancelFunc
	nowFn           func() time.Time
	paceFn          func(ctx context.Context)
}

func NewManager(store *Store, backend AppStateBackend, retention, cleanupInterval time.Duration) *Manager {
	return &Manager{
		store:           store,
		backend:         backend,
		retention:       retention,
		cleanupInterval: cleanupInterval,
		syncGrace:       initialSyncGrace,
		pendingArchives: make(map[string]*MessageRef),
		nowFn:           time.Now,
		paceFn: func(ctx context.Context) {
			delay := time.Duration(200+rand.Intn(201)) * time.Millisecond
			select {
			case <-ctx.Done():
			case <-time.After(delay):
			}
		},
	}
}

func (m *Manager) Store() *Store {
	return m.store
}

func (m *Manager) Load() error {
	return m.store.Load()
}

func (m *Manager) Flush() error {
	return m.store.Flush()
}

func (m *Manager) ResetAppStateWarning() {
	m.mu.Lock()
	m.warnedAppState = false
	m.mu.Unlock()
}

func (m *Manager) CancelAppStateSync() {
	m.mu.Lock()
	m.syncSession++
	m.mu.Unlock()
}

func (m *Manager) hasAppStateKey(ctx context.Context, silent bool) bool {
	if m.backend == nil {
		return false
	}
	ok, err := m.backend.HasAppStateKey(ctx)
	if err == nil && ok {
		return true
	}
	if !silent {
		m.mu.Lock()
		if !m.warnedAppState {
			log.Printf("[Privacy] Menunggu sinkronisasi app state key; aksi hygiene ditunda sementara.")
			m.warnedAppState = true
		}
		m.mu.Unlock()
	}
	return false
}

func isRecoverableAppStateError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, appstate.ErrMismatchingLTHash) ||
		errors.Is(err, appstate.ErrMismatchingPatchMAC) ||
		errors.Is(err, appstate.ErrMismatchingContentMAC) ||
		errors.Is(err, appstate.ErrMismatchingIndexMAC) ||
		errors.Is(err, appstate.ErrMissingPreviousSetValueOperation) ||
		errors.Is(err, whatsmeow.ErrAppStateUpdate) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "mismatching LTHash") ||
		strings.Contains(msg, "mismatching") ||
		strings.Contains(msg, "unexpectedly returned snapshot") ||
		strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, `code="409"`) ||
		strings.Contains(msg, `code="500"`)
}

// sendAppStateSafe ensures the target collection is synced before sending a patch,
// and recovers corrupted local LTHash/conflict state via a single full sync retry.
// Caller must hold m.opMu.
func (m *Manager) sendAppStateSafe(ctx context.Context, patch appstate.PatchInfo) error {
	if err := m.backend.FetchAppState(ctx, patch.Type, false, true); err != nil {
		if isRecoverableAppStateError(err) {
			log.Printf("[Hygiene] Reset app state %s via full sync: %v", patch.Type, err)
			if fullErr := m.backend.FetchAppState(ctx, patch.Type, true, false); fullErr != nil {
				return fullErr
			}
		} else {
			return err
		}
	}

	err := m.backend.SendAppState(ctx, patch)
	if err == nil {
		return nil
	}
	if !isRecoverableAppStateError(err) {
		return err
	}

	log.Printf("[Hygiene] Konflik/desync app state %s, melakukan full sync lalu retry...", patch.Type)
	if fullErr := m.backend.FetchAppState(ctx, patch.Type, true, false); fullErr != nil {
		return err
	}
	return m.backend.SendAppState(ctx, patch)
}

func (m *Manager) ArchiveChat(ctx context.Context, jidStr string, lastMsg *MessageRef) {
	if IsExcludedJID(jidStr) {
		return
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.archiveChatLocked(ctx, jidStr, lastMsg)
}

func (m *Manager) archiveChatLocked(ctx context.Context, jidStr string, lastMsg *MessageRef) {
	if IsExcludedJID(jidStr) {
		return
	}
	if !m.hasAppStateKey(ctx, false) {
		m.mu.Lock()
		m.pendingArchives[jidStr] = lastMsg
		m.mu.Unlock()
		return
	}

	target, err := types.ParseJID(jidStr)
	if err != nil {
		log.Printf("[Hygiene] Gagal arsip chat %s: %v", jidStr, err)
		return
	}

	ts, msgKey := messageRefToSyncParams(jidStr, lastMsg)
	patch := appstate.BuildArchive(target, true, ts, msgKey)
	if err := m.sendAppStateSafe(ctx, patch); err != nil {
		log.Printf("[Hygiene] Gagal arsip chat %s: %v", jidStr, err)
		return
	}
	m.store.MarkArchived(jidStr)
}

func (m *Manager) FlushPendingHygiene(ctx context.Context) {
	m.opMu.Lock()
	defer m.opMu.Unlock()

	if !m.hasAppStateKey(ctx, true) {
		return
	}

	m.flushPendingArchivesLocked(ctx)
	m.clearExpiredChatsLocked(ctx)
}

func (m *Manager) flushPendingArchivesLocked(ctx context.Context) {
	snap := m.store.Snapshot()
	m.mu.Lock()
	for jid, entry := range snap {
		if !entry.Archived && !entry.Deleted {
			if _, exists := m.pendingArchives[jid]; !exists {
				m.pendingArchives[jid] = entry.LastMessage
			}
		}
	}
	var toArchive []struct {
		jid string
		ref *MessageRef
	}
	for jid, ref := range m.pendingArchives {
		toArchive = append(toArchive, struct {
			jid string
			ref *MessageRef
		}{jid: jid, ref: ref})
	}
	m.pendingArchives = make(map[string]*MessageRef)
	m.mu.Unlock()

	for _, item := range toArchive {
		if ctx.Err() != nil {
			return
		}
		m.archiveChatLocked(ctx, item.jid, item.ref)
	}
}

func (m *Manager) EnsureAppStateKey(ctx context.Context) bool {
	m.mu.Lock()
	m.syncSession++
	sessionID := m.syncSession
	m.mu.Unlock()

	if m.hasAppStateKey(ctx, true) {
		m.ResetAppStateWarning()
		// Flush pending archives immediately, then wait briefly before 24h deletion
		// so offline messages delivered right after reconnect update LastActivity first.
		m.opMu.Lock()
		m.flushPendingArchivesLocked(ctx)
		m.opMu.Unlock()

		if m.syncGrace > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(m.syncGrace):
			}
		}
		if !m.isSessionActive(sessionID) || ctx.Err() != nil {
			return false
		}
		m.FlushPendingHygiene(ctx)
		return true
	}

	if m.syncGrace > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(m.syncGrace):
		}
	}

	for attempt := 0; attempt <= 1; attempt++ {
		if !m.isSessionActive(sessionID) || ctx.Err() != nil {
			return false
		}
		if m.hasAppStateKey(ctx, true) {
			m.ResetAppStateWarning()
			log.Printf("[Privacy] App state key tersinkronisasi.")
			m.FlushPendingHygiene(ctx)
			return true
		}

		if attempt == 0 {
			log.Printf("[Privacy] Meminta sinkronisasi app state key ke perangkat utama...")
		}
		m.opMu.Lock()
		for _, patchName := range []appstate.WAPatchName{
			appstate.WAPatchRegularLow,
			appstate.WAPatchRegularHigh,
		} {
			if err := m.backend.FetchAppState(ctx, patchName, false, false); err != nil {
				log.Printf("[Privacy] Sync app state %s: %v", patchName, err)
			}
		}
		m.opMu.Unlock()

		if attempt == 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(appStateRetryGap):
			}
		}
	}

	if m.hasAppStateKey(ctx, false) {
		m.ResetAppStateWarning()
		m.FlushPendingHygiene(ctx)
		return true
	}
	return false
}

func (m *Manager) isSessionActive(id int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.syncSession == id
}

func newSyncActionMessageRange(cutoff time.Time, lastMessageTime time.Time, lastMessageKey *waCommon.MessageKey) *waSyncAction.SyncActionMessageRange {
	if cutoff.IsZero() {
		cutoff = time.Now()
	}
	cutoffSec := cutoff.Unix()
	msgRange := &waSyncAction.SyncActionMessageRange{
		LastMessageTimestamp:       proto.Int64(cutoffSec),
		LastSystemMessageTimestamp: proto.Int64(cutoffSec),
	}
	if lastMessageKey != nil {
		msgSec := cutoffSec
		if !lastMessageTime.IsZero() && lastMessageTime.Unix() > 0 {
			msgSec = lastMessageTime.Unix()
		}
		msgRange.Messages = []*waSyncAction.SyncActionMessage{{
			Key:       lastMessageKey,
			Timestamp: proto.Int64(msgSec),
		}}
	}
	return msgRange
}

// BuildClearChatPatch creates a WhatsApp App State Sync patch equivalent to
// clearing all messages, starred messages, and media on the bot account only.
func BuildClearChatPatch(target types.JID, lastMessageTimestamp time.Time, lastMessageKey *waCommon.MessageKey) appstate.PatchInfo {
	msgRange := newSyncActionMessageRange(lastMessageTimestamp, lastMessageTimestamp, lastMessageKey)

	return appstate.PatchInfo{
		Type: appstate.WAPatchRegularHigh,
		Mutations: []appstate.MutationInfo{{
			Index:   []string{appstate.IndexClearChat, target.String(), "1", "1"},
			Version: 6,
			Value: &waSyncAction.SyncActionValue{
				ClearChatAction: &waSyncAction.ClearChatAction{
					MessageRange: msgRange,
				},
			},
		}},
	}
}

// BuildDeleteChatPatch creates a WhatsApp App State Sync patch that deletes the chat
// thread and all its media on the bot account only, without affecting the remote user.
func BuildDeleteChatPatch(target types.JID, cutoff time.Time, lastMessageTime time.Time, lastMessageKey *waCommon.MessageKey) appstate.PatchInfo {
	msgRange := newSyncActionMessageRange(cutoff, lastMessageTime, lastMessageKey)

	return appstate.PatchInfo{
		Type: appstate.WAPatchRegularHigh,
		Mutations: []appstate.MutationInfo{{
			Index:   []string{appstate.IndexDeleteChat, target.String(), "1"},
			Version: 6,
			Value: &waSyncAction.SyncActionValue{
				DeleteChatAction: &waSyncAction.DeleteChatAction{
					MessageRange: msgRange,
				},
			},
		}},
	}
}

// BuildAutoDeletePatch combines clearChat (starred + media) and deleteChat (deleteMedia=true)
// in one regular_high patch for target and an optional alternate JID (LID <-> PN) so all
// bot-side conversation history is deleted without touching the regular user's chat.
func BuildAutoDeletePatch(target types.JID, altTarget *types.JID, cutoff time.Time, lastMessageTime time.Time, lastMessageKey *waCommon.MessageKey) appstate.PatchInfo {
	primaryRange := newSyncActionMessageRange(cutoff, lastMessageTime, lastMessageKey)
	mutations := []appstate.MutationInfo{
		{
			Index:   []string{appstate.IndexClearChat, target.String(), "1", "1"},
			Version: 6,
			Value: &waSyncAction.SyncActionValue{
				ClearChatAction: &waSyncAction.ClearChatAction{
					MessageRange: primaryRange,
				},
			},
		},
		{
			Index:   []string{appstate.IndexDeleteChat, target.String(), "1"},
			Version: 6,
			Value: &waSyncAction.SyncActionValue{
				DeleteChatAction: &waSyncAction.DeleteChatAction{
					MessageRange: newSyncActionMessageRange(cutoff, lastMessageTime, lastMessageKey),
				},
			},
		},
	}

	if altTarget != nil && !altTarget.IsEmpty() && altTarget.String() != target.String() {
		mutations = append(mutations,
			appstate.MutationInfo{
				Index:   []string{appstate.IndexClearChat, altTarget.String(), "1", "1"},
				Version: 6,
				Value: &waSyncAction.SyncActionValue{
					ClearChatAction: &waSyncAction.ClearChatAction{
						MessageRange: newSyncActionMessageRange(cutoff, time.Time{}, nil),
					},
				},
			},
			appstate.MutationInfo{
				Index:   []string{appstate.IndexDeleteChat, altTarget.String(), "1"},
				Version: 6,
				Value: &waSyncAction.SyncActionValue{
					DeleteChatAction: &waSyncAction.DeleteChatAction{
						MessageRange: newSyncActionMessageRange(cutoff, time.Time{}, nil),
					},
				},
			},
		)
	}

	return appstate.PatchInfo{
		Type:      appstate.WAPatchRegularHigh,
		Mutations: mutations,
	}
}

func (m *Manager) ClearExpiredChats(ctx context.Context) int {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.clearExpiredChatsLocked(ctx)
}

func (m *Manager) clearExpiredChatsLocked(ctx context.Context) int {
	if !m.hasAppStateKey(ctx, false) {
		return 0
	}

	nowMs := m.nowFn().UnixMilli()
	nowSec := nowMs / 1000
	retentionMs := m.retention.Milliseconds()
	snap := m.store.Snapshot()
	cleared := 0

	var altResolver AltJIDResolver
	if r, ok := m.backend.(AltJIDResolver); ok {
		altResolver = r
	}

	for jidStr, entry := range snap {
		if ctx.Err() != nil {
			break
		}
		if entry.Deleted && entry.LastClearedAt >= entry.LastActivity {
			continue
		}
		if nowMs-entry.LastActivity < retentionMs {
			continue
		}

		target, err := types.ParseJID(jidStr)
		if err != nil {
			log.Printf("[Hygiene] Gagal clear chat 24h %s: %v", jidStr, err)
			continue
		}

		var lastMsgTime time.Time
		var msgKey *waCommon.MessageKey
		if entry.LastMessage != nil && entry.LastMessage.Key.ID != "" {
			lastMsgTime, msgKey = messageRefToSyncParams(jidStr, entry.LastMessage)
		}
		cutoffSec := entry.LastActivity / 1000
		if !lastMsgTime.IsZero() && lastMsgTime.Unix() > cutoffSec {
			cutoffSec = lastMsgTime.Unix()
		}
		// Cover sub-second / reaction timestamp skew while remaining safely ~24h in the past.
		if cutoffSec+5 <= nowSec {
			cutoffSec += 5
		}
		cutoffTime := time.Unix(cutoffSec, 0)

		var altPtr *types.JID
		if altResolver != nil {
			if alt, ok := altResolver.ResolveAltJID(ctx, target); ok && !alt.IsEmpty() && alt.String() != target.String() {
				altPtr = &alt
			}
		}

		patch := BuildAutoDeletePatch(target, altPtr, cutoffTime, lastMsgTime, msgKey)
		if err := m.sendAppStateSafe(ctx, patch); err != nil {
			log.Printf("[Hygiene] Gagal delete chat 24h %s: %v", jidStr, err)
			continue
		}

		m.store.MarkDeleted(jidStr, nowMs)
		cleared++
		m.paceFn(ctx)
	}

	if cleared > 0 {
		log.Printf("[Hygiene] Deleted %d bot-side chat(s) (>= 24h).", cleared)
	}
	return cleared
}

func (m *Manager) StartCleanupScheduler(parent context.Context) {
	m.StopCleanupScheduler()
	ctx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	m.cleanupCancel = cancel
	m.mu.Unlock()

	interval := m.cleanupInterval
	if interval <= 0 {
		interval = 30 * time.Minute
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				m.ClearExpiredChats(ctx)
			}
		}
	}()
}

func (m *Manager) StopCleanupScheduler() {
	m.mu.Lock()
	cancel := m.cleanupCancel
	m.cleanupCancel = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func messageRefToSyncParams(jidStr string, ref *MessageRef) (time.Time, *waCommon.MessageKey) {
	if ref == nil || ref.Key.ID == "" {
		return time.Time{}, nil
	}
	remote := ref.Key.RemoteJID
	if remote == "" {
		remote = jidStr
	}
	key := &waCommon.MessageKey{
		RemoteJID: proto.String(remote),
		FromMe:    proto.Bool(ref.Key.FromMe),
		ID:        proto.String(ref.Key.ID),
	}
	if ref.Key.Participant != "" {
		key.Participant = proto.String(ref.Key.Participant)
	}
	var ts time.Time
	if ref.MessageTimestamp > 0 {
		ts = time.Unix(ref.MessageTimestamp, 0)
	}
	return ts, key
}
