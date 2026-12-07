package hygiene

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/types"
)

type fakeBackend struct {
	mu            sync.Mutex
	hasKey        bool
	patches       []appstate.PatchInfo
	fetchCalls    []bool // true = fullSync
	failNextSend  error
	sendDelay     time.Duration
	inFlightSends int
	maxConcurrent int
}

func (f *fakeBackend) HasAppStateKey(ctx context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hasKey, nil
}

func (f *fakeBackend) FetchAppState(ctx context.Context, name appstate.WAPatchName, fullSync, onlyIfNotSynced bool) error {
	f.mu.Lock()
	f.fetchCalls = append(f.fetchCalls, fullSync)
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

	// Advance 25 hours -> ClearExpiredChats emits ClearChat patch
	now = now.Add(25 * time.Hour)
	cleared := mgr.ClearExpiredChats(context.Background())
	if cleared != 1 {
		t.Fatalf("expected 1 cleared chat, got %d", cleared)
	}
	if len(backend.patches) != 2 {
		t.Fatalf("expected 2 patches total, got %d", len(backend.patches))
	}
	clearPatch := backend.patches[1]
	if clearPatch.Type != appstate.WAPatchRegularHigh || len(clearPatch.Mutations) != 1 {
		t.Fatalf("unexpected clear patch: %+v", clearPatch)
	}
	mut := clearPatch.Mutations[0]
	if mut.Version != 6 || mut.Index[0] != appstate.IndexClearChat || mut.Index[1] != jid || mut.Index[2] != "1" || mut.Index[3] != "0" {
		t.Fatalf("unexpected clear mutation index/version: %+v", mut)
	}
	if mut.Value.GetClearChatAction().GetMessageRange().GetLastMessageTimestamp() == 0 {
		t.Fatal("expected non-zero LastMessageTimestamp in ClearChatAction")
	}

	// Running again should not re-clear already cleared chat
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
	if !reloaded.Snapshot()[jid].Archived || reloaded.Snapshot()[jid].LastClearedAt == 0 {
		t.Fatalf("reloaded state mismatch: %+v", reloaded.Snapshot()[jid])
	}
}

func TestBuildClearChatPatchStructure(t *testing.T) {
	target := types.NewJID("628111", types.DefaultUserServer)
	patch := BuildClearChatPatch(target, time.Unix(1700000000, 0), nil)
	if patch.Type != appstate.WAPatchRegularHigh {
		t.Fatalf("got type %s", patch.Type)
	}
	if patch.Mutations[0].Index[0] != "clearChat" {
		t.Fatalf("got index %v", patch.Mutations[0].Index)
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
	if len(backend.patches) != 1 {
		t.Fatalf("expected exactly 1 clear patch across 5 concurrent flushes, got %d", len(backend.patches))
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
	if len(backend.fetchCalls) != 2 || backend.fetchCalls[0] != false || backend.fetchCalls[1] != true {
		t.Fatalf("unexpected FetchAppState fullSync sequence: %v", backend.fetchCalls)
	}
	if len(backend.patches) != 1 {
		t.Fatalf("expected 1 successful patch after retry, got %d", len(backend.patches))
	}
}
