package hygiene

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/types"
)

type fakeBackend struct {
	mu             sync.Mutex
	hasKey         bool
	connected      *bool
	enableKeyOnNth int
	patches        []appstate.PatchInfo
	fetchCalls     []bool // true = fullSync
	failNextSend   error
	sendDelay      time.Duration
	inFlightSends  int
	maxConcurrent  int
	altJIDs        map[string]types.JID
}

func (f *fakeBackend) IsConnected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.connected == nil {
		return true
	}
	return *f.connected
}

func (f *fakeBackend) HasAppStateKey(ctx context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hasKey, nil
}

func (f *fakeBackend) FetchAppState(ctx context.Context, name appstate.WAPatchName, fullSync, onlyIfNotSynced bool) error {
	f.mu.Lock()
	f.fetchCalls = append(f.fetchCalls, fullSync)
	if f.enableKeyOnNth > 0 && len(f.fetchCalls) >= f.enableKeyOnNth {
		f.hasKey = true
	}
	f.mu.Unlock()
	return nil
}

func (f *fakeBackend) SendAppState(ctx context.Context, patch appstate.PatchInfo) error {
	f.mu.Lock()
	f.inFlightSends++
	if f.inFlightSends > f.maxConcurrent {
		f.maxConcurrent = f.inFlightSends
	}
	delay := f.sendDelay
	failErr := f.failNextSend
	f.failNextSend = nil
	f.mu.Unlock()

	if delay > 0 {
		time.Sleep(delay)
	}

	f.mu.Lock()
	f.inFlightSends--
	if failErr == nil {
		f.patches = append(f.patches, patch)
	}
	f.mu.Unlock()
	return failErr
}

func (f *fakeBackend) ResolveAltJID(ctx context.Context, jid types.JID) (types.JID, bool) {
	if f.altJIDs == nil {
		return types.EmptyJID, false
	}
	alt, ok := f.altJIDs[jid.String()]
	return alt, ok
}

func TestStoreLoadsExistingSchemaAndLegacyNumericEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")

	raw := `{
		"110686206173189@lid": {
			"firstSeen": 1795854312204,
			"lastActivity": 1795855643218,
			"lastClearedAt": 0,
			"archived": true,
			"lastMessage": {
				"key": {
					"remoteJid": "110686206173189@lid",
					"id": "3EB0C6F2B22653F4CD176A",
					"fromMe": true
				},
				"messageTimestamp": 1795855642
			}
		},
		"legacy@s.whatsapp.net": 1700000000000,
		"group@g.us": 1700000000000
	}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	s := NewStore(dir, path)
	if err := s.Load(); err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	snap := s.Snapshot()
	if len(snap) != 2 {
		t.Fatalf("expected 2 entries (group filtered), got %d", len(snap))
	}
	lid := snap["110686206173189@lid"]
	if !lid.Archived || lid.LastMessage == nil || lid.LastMessage.Key.ID != "3EB0C6F2B22653F4CD176A" {
		t.Fatalf("unexpected lid entry: %+v", lid)
	}
	leg := snap["legacy@s.whatsapp.net"]
	if leg.FirstSeen != 1700000000000 || leg.Archived {
		t.Fatalf("unexpected legacy entry: %+v", leg)
	}
}

func TestArchiveAndClearExpiredChats(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	store := NewStore(dir, path)
	now := time.Unix(1700000000, 0)
	store.nowFn = func() time.Time { return now }

	backend := &fakeBackend{hasKey: false}
	mgr := NewManager(store, backend, 24*time.Hour, 30*time.Minute)
	mgr.nowFn = func() time.Time { return now }
	mgr.paceFn = func(ctx context.Context) {}

	jid := "628123456789@s.whatsapp.net"
	ref := &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "MSG1", FromMe: false},
		MessageTimestamp: now.Unix(),
	}
	needsArchive := store.RecordIncoming(jid, ref)
	if !needsArchive {
		t.Fatal("expected needsArchive=true for new chat")
	}

	// Archive deferred while key missing
	mgr.ArchiveChat(context.Background(), jid, ref)
	if len(backend.patches) != 0 {
		t.Fatalf("expected 0 patches before key ready, got %d", len(backend.patches))
	}

	// Enable key and flush -> archives chat, does not clear (< 24h)
	backend.hasKey = true
	mgr.FlushPendingHygiene(context.Background())
	if len(backend.patches) != 1 || backend.patches[0].Type != appstate.WAPatchRegularLow {
		t.Fatalf("expected 1 archive patch, got %+v", backend.patches)
	}
	if !store.Snapshot()[jid].Archived {
		t.Fatal("expected chat to be marked archived")
	}

	// Advance 25 hours -> ClearExpiredChats emits deleteMessageForMe + clearChat (deleteMedia=1) + deleteChat (deleteMedia=1)
	now = now.Add(25 * time.Hour)
	cleared := mgr.ClearExpiredChats(context.Background())
	if cleared != 1 {
		t.Fatalf("expected 1 cleared chat, got %d", cleared)
	}
	if len(backend.patches) != 3 {
		t.Fatalf("expected 3 patches total (archive, deleteMessageForMe, clear+delete), got %d", len(backend.patches))
	}
	msgDelPatch := backend.patches[1]
	if msgDelPatch.Type != appstate.WAPatchRegularHigh || len(msgDelPatch.Mutations) != 1 {
		t.Fatalf("unexpected deleteMessageForMe patch: %+v", msgDelPatch)
	}
	dfmMut := msgDelPatch.Mutations[0]
	if dfmMut.Version != 3 || dfmMut.Index[0] != appstate.IndexDeleteMessageForMe || dfmMut.Index[1] != jid || dfmMut.Index[2] != "MSG1" || dfmMut.Index[3] != "0" || dfmMut.Index[4] != "0" {
		t.Fatalf("unexpected deleteMessageForMe mutation: %+v", dfmMut)
	}
	if !dfmMut.Value.GetDeleteMessageForMeAction().GetDeleteMedia() || dfmMut.Value.GetDeleteMessageForMeAction().GetMessageTimestamp() == 0 {
		t.Fatalf("expected deleteMedia=true and non-zero messageTimestamp: %+v", dfmMut.Value.GetDeleteMessageForMeAction())
	}

	deletePatch := backend.patches[2]
	if deletePatch.Type != appstate.WAPatchRegularHigh || len(deletePatch.Mutations) != 2 {
		t.Fatalf("unexpected auto-delete patch: %+v", deletePatch)
	}
	clearMut := deletePatch.Mutations[0]
	if clearMut.Version != 6 || clearMut.Index[0] != appstate.IndexClearChat || clearMut.Index[1] != jid || clearMut.Index[2] != "1" || clearMut.Index[3] != "1" {
		t.Fatalf("unexpected clear mutation index/version: %+v", clearMut)
	}
	clearRange := clearMut.Value.GetClearChatAction().GetMessageRange()
	if clearRange.GetLastMessageTimestamp() == 0 || clearRange.GetLastSystemMessageTimestamp() == 0 {
		t.Fatalf("expected non-zero LastMessageTimestamp and LastSystemMessageTimestamp in ClearChatAction: %+v", clearRange)
	}
	delMut := deletePatch.Mutations[1]
	if delMut.Version != 6 || delMut.Index[0] != appstate.IndexDeleteChat || delMut.Index[1] != jid || delMut.Index[2] != "1" {
		t.Fatalf("unexpected delete mutation index/version: %+v", delMut)
	}
	delRange := delMut.Value.GetDeleteChatAction().GetMessageRange()
	if delRange.GetLastMessageTimestamp() == 0 || delRange.GetLastSystemMessageTimestamp() == 0 {
		t.Fatalf("expected non-zero LastMessageTimestamp and LastSystemMessageTimestamp in DeleteChatAction: %+v", delRange)
	}

	// Running again should not re-delete already deleted chat
	if cleared2 := mgr.ClearExpiredChats(context.Background()); cleared2 != 0 {
		t.Fatalf("expected 0 cleared on second run, got %d", cleared2)
	}

	// Flush atomic JSON write and reload
	if err := store.Flush(); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}
	reloaded := NewStore(dir, path)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	entry := reloaded.Snapshot()[jid]
	if entry.Archived || !entry.Deleted || entry.LastClearedAt == 0 {
		t.Fatalf("reloaded state mismatch (expected Archived=false, Deleted=true): %+v", entry)
	}

	// If the user texts again later, RecordIncoming resets Deleted and requests re-archiving
	if !reloaded.RecordIncoming(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "MSG2", FromMe: false},
		MessageTimestamp: now.Unix(),
	}) {
		t.Fatal("expected needsArchive=true when deleted chat receives a new message")
	}
	if reloaded.Snapshot()[jid].Deleted {
		t.Fatal("expected Deleted=false after new incoming message")
	}
}

func TestBuildClearChatPatchStructure(t *testing.T) {
	target := types.NewJID("628111", types.DefaultUserServer)
	patch := BuildClearChatPatch(target, time.Unix(1700000000, 0), nil)
	if patch.Type != appstate.WAPatchRegularHigh {
		t.Fatalf("got type %s", patch.Type)
	}
	mut := patch.Mutations[0]
	if mut.Index[0] != "clearChat" || mut.Index[2] != "1" || mut.Index[3] != "1" {
		t.Fatalf("got index %v", mut.Index)
	}
	if mut.Value.GetClearChatAction().GetMessageRange().GetLastSystemMessageTimestamp() == 0 {
		t.Fatal("expected LastSystemMessageTimestamp to be populated")
	}
}

func TestAutoDeleteResolvesAltJIDAndUsesMaxActivityCutoff(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	store := NewStore(dir, path)

	msgTime := time.Unix(1700000000, 0)
	actTime := msgTime.Add(16 * time.Second)
	store.nowFn = func() time.Time { return actTime }

	lidJID := "110686206173189@lid"
	pnJID := types.NewJID("628123456789", types.DefaultUserServer)
	store.RecordIncoming(lidJID, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: lidJID, ID: "M1", FromMe: false},
		MessageTimestamp: msgTime.Unix(),
	})
	store.MarkArchived(lidJID)

	backend := &fakeBackend{
		hasKey: true,
		altJIDs: map[string]types.JID{
			lidJID: pnJID,
		},
	}
	mgr := NewManager(store, backend, 24*time.Hour, 30*time.Minute)
	mgr.nowFn = func() time.Time { return actTime.Add(25 * time.Hour) }
	mgr.paceFn = func(ctx context.Context) {}

	if cleared := mgr.ClearExpiredChats(context.Background()); cleared != 1 {
		t.Fatalf("expected 1 cleared chat, got %d", cleared)
	}
	if len(backend.patches) != 2 {
		t.Fatalf("expected 2 patches (deleteMessageForMe + auto-delete), got %+v", backend.patches)
	}
	msgMuts := backend.patches[0].Mutations
	if len(msgMuts) != 2 || msgMuts[0].Index[0] != appstate.IndexDeleteMessageForMe || msgMuts[0].Index[1] != lidJID || msgMuts[1].Index[1] != pnJID.String() {
		t.Fatalf("unexpected deleteMessageForMe mutations for LID+PN: %+v", msgMuts)
	}
	if len(backend.patches[1].Mutations) != 4 {
		t.Fatalf("expected 4 mutations (clear+delete for LID and PN), got %+v", backend.patches[1].Mutations)
	}
	muts := backend.patches[1].Mutations
	if muts[0].Index[1] != lidJID || muts[1].Index[1] != lidJID || muts[2].Index[1] != pnJID.String() || muts[3].Index[1] != pnJID.String() {
		t.Fatalf("unexpected mutation target JIDs: %+v", muts)
	}
	cutoff := muts[1].Value.GetDeleteChatAction().GetMessageRange().GetLastMessageTimestamp()
	if cutoff < actTime.Unix() {
		t.Fatalf("expected cutoff >= LastActivity (%d), got %d", actTime.Unix(), cutoff)
	}
}

func TestLegacyClearedEntryMigratesToDeletedOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	old := time.Unix(1700000000, 0)
	// Simulate an entry marked cleared by the older ClearChat-only bot (no "deleted" field)
	raw := `{"158420002967728@lid":{"firstSeen":1700000000000,"lastActivity":1700000000000,"lastClearedAt":1700001000000,"archived":true,"lastMessage":null}}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	store := NewStore(dir, path)
	if err := store.Load(); err != nil {
		t.Fatal(err)
	}
	backend := &fakeBackend{hasKey: true}
	mgr := NewManager(store, backend, 24*time.Hour, 30*time.Minute)
	mgr.nowFn = func() time.Time { return old.Add(48 * time.Hour) }
	mgr.paceFn = func(ctx context.Context) {}

	if cleared := mgr.ClearExpiredChats(context.Background()); cleared != 1 {
		t.Fatalf("expected legacy non-deleted entry to be deleted once, got %d", cleared)
	}
	if cleared2 := mgr.ClearExpiredChats(context.Background()); cleared2 != 0 {
		t.Fatalf("expected 0 on second pass, got %d", cleared2)
	}
}

func TestConcurrentFlushNeverRacesAppState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	store := NewStore(dir, path)
	old := time.Unix(1700000000, 0)
	now := old.Add(48 * time.Hour)
	store.nowFn = func() time.Time { return old }

	jid := "80565332132072@lid"
	store.RecordIncoming(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "M1", FromMe: false},
		MessageTimestamp: old.Unix(),
	})
	store.MarkArchived(jid)

	backend := &fakeBackend{hasKey: true, sendDelay: 25 * time.Millisecond}
	mgr := NewManager(store, backend, 24*time.Hour, 30*time.Minute)
	mgr.nowFn = func() time.Time { return now }
	mgr.paceFn = func(ctx context.Context) {}

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mgr.FlushPendingHygiene(context.Background())
		}()
	}
	wg.Wait()

	if backend.maxConcurrent > 1 {
		t.Fatalf("expected serialized SendAppState (maxConcurrent <= 1), got %d", backend.maxConcurrent)
	}
	if len(backend.patches) != 2 {
		t.Fatalf("expected exactly 2 patches (deleteMessageForMe + clear/delete) across 5 concurrent flushes, got %d", len(backend.patches))
	}
}

func TestAppStateLTHashRecoveryAndRetry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	store := NewStore(dir, path)
	old := time.Unix(1700000000, 0)
	now := old.Add(48 * time.Hour)
	store.nowFn = func() time.Time { return old }

	jid := "158420002967728@lid"
	store.RecordIncoming(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "M2", FromMe: false},
		MessageTimestamp: old.Unix(),
	})
	store.MarkArchived(jid)

	backend := &fakeBackend{
		hasKey:       true,
		failNextSend: appstate.ErrMismatchingLTHash,
	}
	mgr := NewManager(store, backend, 24*time.Hour, 30*time.Minute)
	mgr.nowFn = func() time.Time { return now }
	mgr.paceFn = func(ctx context.Context) {}

	cleared := mgr.ClearExpiredChats(context.Background())
	if cleared != 1 {
		t.Fatalf("expected clear to succeed after full-sync recovery, got cleared=%d", cleared)
	}

	// Expect FetchAppState(fullSync=false) before send, then FetchAppState(fullSync=true) on LTHash mismatch
	if len(backend.fetchCalls) < 2 || backend.fetchCalls[0] != false || backend.fetchCalls[1] != true {
		t.Fatalf("unexpected FetchAppState fullSync sequence: %v", backend.fetchCalls)
	}
	if len(backend.patches) != 2 {
		t.Fatalf("expected 2 successful patches after retry (deleteMessageForMe + clear/delete), got %d", len(backend.patches))
	}
}

func TestDeleteForMeInActiveChatPreservesRecentMessages(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	store := NewStore(dir, path)

	t0 := time.Unix(1700000000, 0)
	cur := t0
	store.nowFn = func() time.Time { return cur }

	jid := "628123456789@s.whatsapp.net"
	// Day 1 messages (incoming + outgoing)
	store.RecordIncoming(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "OLD_IN", FromMe: false},
		MessageTimestamp: t0.Unix(),
	})
	store.MarkArchived(jid)
	store.RecordOutgoing(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "OLD_OUT", FromMe: true},
		MessageTimestamp: t0.Add(5 * time.Second).Unix(),
	})

	// Day 2 (22 hours later) -> user continues chatting, resetting LastActivity
	cur = t0.Add(22 * time.Hour)
	store.RecordIncoming(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "NEW_IN", FromMe: false},
		MessageTimestamp: cur.Unix(),
	})
	store.RecordOutgoing(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "NEW_OUT", FromMe: true},
		MessageTimestamp: cur.Add(3 * time.Second).Unix(),
	})

	backend := &fakeBackend{hasKey: true}
	mgr := NewManager(store, backend, 24*time.Hour, 30*time.Minute)
	mgr.paceFn = func(ctx context.Context) {}

	// At t0 + 25h: Day 1 messages are >24h old while Day 2 messages are only 3h old.
	cur = t0.Add(25 * time.Hour)
	mgr.nowFn = func() time.Time { return cur }

	affected := mgr.ClearExpiredChats(context.Background())
	if affected != 1 {
		t.Fatalf("expected 1 affected chat, got %d", affected)
	}
	if len(backend.patches) != 1 {
		t.Fatalf("expected 1 patch (deleteMessageForMe only, no clearChat/deleteChat), got %d: %+v", len(backend.patches), backend.patches)
	}
	muts := backend.patches[0].Mutations
	if len(muts) != 2 {
		t.Fatalf("expected 2 deleteMessageForMe mutations, got %d", len(muts))
	}
	if muts[0].Index[0] != appstate.IndexDeleteMessageForMe || muts[0].Index[2] != "OLD_IN" || muts[0].Index[3] != "0" {
		t.Fatalf("unexpected first mutation: %+v", muts[0])
	}
	if muts[1].Index[0] != appstate.IndexDeleteMessageForMe || muts[1].Index[2] != "OLD_OUT" || muts[1].Index[3] != "1" {
		t.Fatalf("unexpected second mutation: %+v", muts[1])
	}

	entry := store.Snapshot()[jid]
	if entry.Deleted {
		t.Fatal("active chat must not be marked Deleted while recent messages remain")
	}
	if len(entry.Messages) != 2 || entry.Messages[0].Key.ID != "NEW_IN" || entry.Messages[1].Key.ID != "NEW_OUT" {
		t.Fatalf("expected only NEW_IN and NEW_OUT to remain, got %+v", entry.Messages)
	}

	// Running again immediately does nothing
	if again := mgr.ClearExpiredChats(context.Background()); again != 0 {
		t.Fatalf("expected 0 affected on repeat run, got %d", again)
	}

	// Flush and reload -> verifies remaining messages survive restart
	if err := store.Flush(); err != nil {
		t.Fatalf("Flush failed: %v", err)
	}
	reloaded := NewStore(dir, path)
	if err := reloaded.Load(); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if len(reloaded.Snapshot()[jid].Messages) != 2 {
		t.Fatalf("expected 2 remaining messages after reload, got %+v", reloaded.Snapshot()[jid].Messages)
	}
}

func TestSimulatedOldMessageTimestampDeletedForMe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	store := NewStore(dir, path)

	now := time.Unix(1760000000, 0)
	// Store wall clock is current, simulating offline/backdated messages with >24h timestamps.
	store.nowFn = func() time.Time { return now }

	jid := "628987654321@s.whatsapp.net"
	oldTS := now.Add(-25 * time.Hour).Unix()
	freshTS := now.Add(-1 * time.Hour).Unix()

	store.RecordIncoming(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "SIM_OLD_IN", FromMe: false},
		MessageTimestamp: oldTS,
	})
	store.MarkArchived(jid)
	store.RecordOutgoing(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "SIM_FRESH_OUT", FromMe: true},
		MessageTimestamp: freshTS,
	})

	backend := &fakeBackend{hasKey: true}
	mgr := NewManager(store, backend, 24*time.Hour, 30*time.Minute)
	mgr.nowFn = func() time.Time { return now }
	mgr.paceFn = func(ctx context.Context) {}

	if affected := mgr.ClearExpiredChats(context.Background()); affected != 1 {
		t.Fatalf("expected 1 affected chat, got %d", affected)
	}
	if len(backend.patches) != 1 || len(backend.patches[0].Mutations) != 1 {
		t.Fatalf("expected 1 deleteMessageForMe mutation, got %+v", backend.patches)
	}
	mut := backend.patches[0].Mutations[0]
	if mut.Index[0] != appstate.IndexDeleteMessageForMe || mut.Index[2] != "SIM_OLD_IN" {
		t.Fatalf("expected SIM_OLD_IN to be deleted for me, got %+v", mut)
	}
	if mut.Value.GetDeleteMessageForMeAction().GetMessageTimestamp() != oldTS {
		t.Fatalf("expected timestamp %d, got %d", oldTS, mut.Value.GetDeleteMessageForMeAction().GetMessageTimestamp())
	}
	rem := store.Snapshot()[jid].Messages
	if len(rem) != 1 || rem[0].Key.ID != "SIM_FRESH_OUT" {
		t.Fatalf("expected SIM_FRESH_OUT to remain, got %+v", rem)
	}
}

func TestCleanupSchedulerRunsAndRecoversAppStateKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	store := NewStore(dir, path)

	now := time.Unix(1760000000, 0)
	store.nowFn = func() time.Time { return now }

	jid := "628111222333@s.whatsapp.net"
	store.RecordIncoming(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "SCHED_OLD_1", FromMe: false},
		MessageTimestamp: now.Add(-26 * time.Hour).Unix(),
	})
	store.MarkArchived(jid)

	var connected atomic.Bool
	connected.Store(false)

	backend := &fakeBackend{
		hasKey:         false,
		enableKeyOnNth: 1,
		connected:      new(bool),
	}
	// Wire dynamic connection state via wrapper
	dynBackend := &dynamicConnBackend{fakeBackend: backend, connected: &connected}

	mgr := NewManager(store, dynBackend, 24*time.Hour, 15*time.Millisecond)
	mgr.nowFn = func() time.Time { return now }
	mgr.paceFn = func(ctx context.Context) {}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mgr.StartCleanupScheduler(ctx)
	// Calling StartCleanupScheduler again with same active parent must be idempotent
	mgr.StartCleanupScheduler(ctx)

	time.Sleep(45 * time.Millisecond)
	backend.mu.Lock()
	offlinePatches := len(backend.patches)
	backend.mu.Unlock()
	if offlinePatches != 0 {
		t.Fatalf("expected 0 patches while disconnected, got %d", offlinePatches)
	}

	// Simulate reconnect: scheduler recovers key on tick and deletes expired message
	connected.Store(true)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		backend.mu.Lock()
		n := len(backend.patches)
		backend.mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mgr.StopCleanupScheduler()

	backend.mu.Lock()
	patches := append([]appstate.PatchInfo(nil), backend.patches...)
	backend.mu.Unlock()
	if len(patches) < 1 || patches[0].Mutations[0].Index[0] != appstate.IndexDeleteMessageForMe || patches[0].Mutations[0].Index[2] != "SCHED_OLD_1" {
		t.Fatalf("expected scheduler to emit deleteMessageForMe after reconnect, got %+v", patches)
	}
}

type dynamicConnBackend struct {
	*fakeBackend
	connected *atomic.Bool
}

func (d *dynamicConnBackend) IsConnected() bool {
	return d.connected.Load()
}

func TestArchiveResolvesAltJIDSetsSystemTimestampAndRetriesOffline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	store := NewStore(dir, path)
	now := time.Unix(1760000000, 0)
	store.nowFn = func() time.Time { return now }

	lidJID := "110686206173189@lid"
	pnJID := types.NewJID("628123456789", types.DefaultUserServer)
	ref := &MessageRef{
		Key:              MessageKeyRef{RemoteJID: lidJID, ID: "ARCH1", FromMe: false},
		MessageTimestamp: now.Unix(),
	}
	store.RecordIncoming(lidJID, ref)

	var connected atomic.Bool
	connected.Store(false)
	backend := &fakeBackend{
		hasKey: true,
		altJIDs: map[string]types.JID{
			lidJID: pnJID,
		},
	}
	dynBackend := &dynamicConnBackend{fakeBackend: backend, connected: &connected}
	mgr := NewManager(store, dynBackend, 24*time.Hour, 30*time.Minute)
	mgr.nowFn = func() time.Time { return now }
	mgr.paceFn = func(ctx context.Context) {}

	// Offline archive must queue without calling SendAppState or marking archived.
	mgr.ArchiveChat(context.Background(), lidJID, ref)
	if len(backend.patches) != 0 {
		t.Fatalf("expected 0 patches while offline, got %d", len(backend.patches))
	}
	if store.Snapshot()[lidJID].Archived {
		t.Fatal("expected chat not to be marked archived while offline")
	}

	// Reconnect and flush -> sends archive+unpin for both LID and PN with LastSystemMessageTimestamp.
	connected.Store(true)
	mgr.FlushPendingHygiene(context.Background())

	if len(backend.patches) != 1 {
		t.Fatalf("expected 1 archive patch, got %d", len(backend.patches))
	}
	patch := backend.patches[0]
	if patch.Type != appstate.WAPatchRegularLow || len(patch.Mutations) != 4 {
		t.Fatalf("expected regular_low patch with 4 mutations (archive+pin for LID and PN), got %+v", patch)
	}
	for _, idx := range []int{0, 2} {
		rng := patch.Mutations[idx].Value.GetArchiveChatAction().GetMessageRange()
		if rng.GetLastMessageTimestamp() == 0 || rng.GetLastSystemMessageTimestamp() == 0 {
			t.Fatalf("expected LastMessageTimestamp and LastSystemMessageTimestamp on mutation %d: %+v", idx, rng)
		}
	}
	if patch.Mutations[0].Index[1] != lidJID || patch.Mutations[2].Index[1] != pnJID.String() {
		t.Fatalf("unexpected archive target JIDs: %s, %s", patch.Mutations[0].Index[1], patch.Mutations[2].Index[1])
	}
	if !store.Snapshot()[lidJID].Archived {
		t.Fatal("expected chat to be marked archived after flush")
	}
}

func TestAutoDeleteProceedsWhenDeleteMessageForMeFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen_jids.json")
	store := NewStore(dir, path)
	old := time.Unix(1700000000, 0)
	store.nowFn = func() time.Time { return old }

	jid := "628123456789@s.whatsapp.net"
	store.RecordIncoming(jid, &MessageRef{
		Key:              MessageKeyRef{RemoteJID: jid, ID: "STALE_MSG", FromMe: false},
		MessageTimestamp: old.Unix(),
	})
	store.MarkArchived(jid)

	backend := &fakeBackend{
		hasKey:       true,
		failNextSend: os.ErrNotExist,
	}
	mgr := NewManager(store, backend, 24*time.Hour, 30*time.Minute)
	mgr.nowFn = func() time.Time { return old.Add(25 * time.Hour) }
	mgr.paceFn = func(ctx context.Context) {}

	cleared := mgr.ClearExpiredChats(context.Background())
	if cleared != 1 {
		t.Fatalf("expected chat delete to proceed even if deleteMessageForMe failed, got cleared=%d", cleared)
	}
	if len(backend.patches) != 1 || backend.patches[0].Mutations[0].Index[0] != appstate.IndexClearChat {
		t.Fatalf("expected clearChat+deleteChat patch after deleteMessageForMe error, got %+v", backend.patches)
	}
	if !store.Snapshot()[jid].Deleted {
		t.Fatal("expected chat to be marked Deleted")
	}
}
