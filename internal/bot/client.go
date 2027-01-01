package bot

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"

	"whatsapp-sticker-bot/internal/config"
	"whatsapp-sticker-bot/internal/hygiene"
	"whatsapp-sticker-bot/internal/media"
	"whatsapp-sticker-bot/internal/monitor"
	"whatsapp-sticker-bot/internal/outbox"
	"whatsapp-sticker-bot/internal/ratelimit"
	"whatsapp-sticker-bot/internal/scheduler"
)

type App struct {
	cfg       config.Config
	container *sqlstore.Container
	client    *whatsmeow.Client
	hygiene   *hygiene.Manager
	handler   *Handler
	mediaProc *media.Processor
	outbox    *outbox.Queue
	monitor   *monitor.Monitor
	scheduler *scheduler.Scheduler[*events.Message]

	ctx      context.Context
	cancel   context.CancelFunc
	stopping atomic.Bool
	mu       sync.Mutex
}

func CleanSessionDB(dbPath string) error {
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm", dbPath + "-journal"} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove session file %s (pastikan tidak ada instance bot lain yang berjalan): %w", p, err)
		}
	}
	return nil
}

// CleanSessionFiles removes the SQLite session DB, its journal/WAL/SHM sidecars,
// and any leftover non-dotfile session artifacts inside cfg.SessionDir when the DB
// resides there. Preserves data/seen_jids.json and dotfiles like .gitkeep.
func CleanSessionFiles(cfg config.Config) error {
	if err := CleanSessionDB(cfg.SessionDBPath); err != nil {
		return err
	}
	if cfg.SessionDir == "" {
		return nil
	}
	if filepath.Clean(filepath.Dir(cfg.SessionDBPath)) != filepath.Clean(cfg.SessionDir) {
		return nil
	}
	entries, err := os.ReadDir(cfg.SessionDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		p := filepath.Join(cfg.SessionDir, entry.Name())
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove session artifact %s (pastikan tidak ada instance bot lain yang berjalan): %w", p, err)
		}
	}
	return nil
}

// ResetSession performs a best-effort remote WhatsApp Logout to unlink the active companion
// device from the primary phone, closes the SQLite store, and deletes all local session files.
func ResetSession(ctx context.Context, cfg config.Config) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, err := os.Stat(cfg.SessionDBPath); err == nil {
		tryUnlinkExistingSession(ctx, cfg.SessionDBPath)
	}
	if err := CleanSessionFiles(cfg); err != nil {
		return err
	}
	log.Printf("[Auth] Sesi %s berhasil direset.", cfg.SessionDBPath)
	return nil
}

func tryUnlinkExistingSession(ctx context.Context, dbPath string) {
	logoutCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	container, err := NewSQLiteContainer(logoutCtx, dbPath, "SILENT")
	if err != nil {
		log.Printf("[Auth] Melewati unlink jarak jauh (store tidak terbaca: %v)", err)
		return
	}
	defer func() {
		_ = container.Close()
	}()

	dev, err := container.GetFirstDevice(logoutCtx)
	if err != nil || dev == nil || dev.ID == nil {
		return
	}

	cli := whatsmeow.NewClient(dev, waLog.Noop)
	cli.EnableAutoReconnect = false
	cli.InitialAutoReconnect = false
	defer cli.Disconnect()

	if err := cli.Connect(); err != nil {
		log.Printf("[Auth] Unlink jarak jauh dilewati (%v); menghapus sesi lokal.", err)
		return
	}
	if !cli.WaitForConnection(5 * time.Second) {
		log.Printf("[Auth] Unlink jarak jauh timeout; menghapus sesi lokal.")
		return
	}
	if err := cli.Logout(logoutCtx); err != nil {
		log.Printf("[Auth] Unlink jarak jauh dilewati (%v); menghapus sesi lokal.", err)
		return
	}
	log.Printf("[Auth] Perangkat berhasil di-unlink dari WhatsApp.")
}

func NewSQLiteContainer(ctx context.Context, dbPath, logLevel string) (*sqlstore.Container, error) {
	if err := config.EnsureDir(filepath.Dir(dbPath)); err != nil {
		return nil, fmt.Errorf("create session directory: %w", err)
	}

	var dbLog waLog.Logger = waLog.Noop
	if logLevel != "" && logLevel != "SILENT" {
		dbLog = waLog.Stdout("Database", logLevel, false)
	}

	dsn := fmt.Sprintf(
		"file:%s?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)",
		filepath.ToSlash(dbPath),
	)
	container, err := sqlstore.New(ctx, "sqlite", dsn, dbLog)
	if err != nil {
		return nil, fmt.Errorf("open sqlite session store: %w", err)
	}
	return container, nil
}

func NewApp(parentCtx context.Context, cfg config.Config, cleanSession bool) (*App, error) {
	if err := config.EnsureDir(cfg.TmpDir); err != nil {
		return nil, fmt.Errorf("ensure tmp dir: %w", err)
	}
	if err := config.EnsureDir(cfg.DataDir); err != nil {
		return nil, fmt.Errorf("ensure data dir: %w", err)
	}
	if cleaned := config.CleanTmpDir(cfg.TmpDir); cleaned > 0 {
		log.Printf("[Startup] Removed %d stale temporary file(s) from %s", cleaned, cfg.TmpDir)
	}
	if cfg.GoMemoryLimitMB > 0 {
		limitBytes := cfg.GoMemoryLimitMB * 1024 * 1024
		debug.SetMemoryLimit(limitBytes)
		log.Printf("[Runtime] Go soft memory limit set to %d MB", cfg.GoMemoryLimitMB)
	}

	if cleanSession {
		if err := ResetSession(parentCtx, cfg); err != nil {
			return nil, fmt.Errorf("reset session: %w", err)
		}
	}

	ctx, cancel := context.WithCancel(parentCtx)

	store.DeviceProps.Os = proto.String("Ubuntu")
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()

	container, err := NewSQLiteContainer(ctx, cfg.SessionDBPath, cfg.WALogLevel)
	if err != nil {
		cancel()
		return nil, err
	}

	deviceStore, err := container.GetFirstDevice(ctx)
	if err != nil {
		_ = container.Close()
		cancel()
		return nil, fmt.Errorf("get first device: %w", err)
	}

	var clientLog waLog.Logger = waLog.Noop
	if cfg.WALogLevel != "" && cfg.WALogLevel != "SILENT" {
		clientLog = waLog.Stdout("Client", cfg.WALogLevel, false)
	}

	client := whatsmeow.NewClient(deviceStore, clientLog)
	client.EnableAutoReconnect = true
	client.InitialAutoReconnect = true
	client.AutoTrustIdentity = true

	sendQueue := outbox.New(outbox.Config{
		Workers:      cfg.MessageSendWorkers,
		MaxQueueSize: cfg.MessageQueueMaxSize,
		SendDelay:    cfg.MessageSendDelay,
		SendJitter:   cfg.MessageSendJitter,
		MaxRetries:   cfg.MessageMaxRetries,
		IDGenerator:  client.GenerateMessageID,
	})

	waBackend := &waClientAdapter{
		client:  client,
		outbox:  sendQueue,
		builder: NewSoundStickerBuilder(),
		cfg:     cfg,
	}
	hStore := hygiene.NewStore(cfg.DataDir, cfg.SeenJIDsFile)
	if err := hStore.Load(); err != nil {
		log.Printf("[Hygiene] Gagal memuat seen_jids.json: %v", err)
	}
	hMgr := hygiene.NewManager(hStore, waBackend, cfg.ChatRetention, cfg.CleanupInterval)
	limiter := ratelimit.New(cfg.MaxChatsPerMinute, time.Minute)
	mediaProc := media.NewProcessor(cfg)

	handler := NewHandler(cfg, waBackend, mediaProc, hMgr, limiter)
	sched := scheduler.NewBounded[*events.Message](cfg.MaxConcurrentChats, cfg.IncomingQueueMaxSize, func(_ string, evt *events.Message) {
		handler.HandleMessage(ctx, evt)
	})

	resMon := monitor.New(cfg.ResourceMonitorEnabled, cfg.ResourceLogInterval, monitor.Sources{
		MediaStats:    mediaProc.Stats,
		OutboxStats:   sendQueue.Stats,
		IncomingStats: sched.Stats,
	})
	mediaProc.SetMetricsHook(resMon.LogMediaOp)

	app := &App{
		cfg:       cfg,
		container: container,
		client:    client,
		hygiene:   hMgr,
		handler:   handler,
		mediaProc: mediaProc,
		outbox:    sendQueue,
		monitor:   resMon,
		scheduler: sched,
		ctx:       ctx,
		cancel:    cancel,
	}

	client.AddEventHandler(app.onEvent)
	return app, nil
}

func (a *App) Start() error {
	if a.client.Store.ID == nil {
		if err := LinkDevice(a.ctx, a.client, a.cfg); err != nil {
			return err
		}
		a.monitor.Start(a.ctx)
		a.hygiene.StartCleanupScheduler(a.ctx)
		return nil
	}
	a.monitor.Start(a.ctx)
	a.hygiene.StartCleanupScheduler(a.ctx)
	if err := a.client.Connect(); err != nil {
		return fmt.Errorf("connect whatsapp client: %w", err)
	}
	return nil
}

func (a *App) Shutdown() {
	a.stopping.Store(true)
	a.hygiene.CancelAppStateSync()
	a.hygiene.StopCleanupScheduler()

	// Stop accepting new incoming work and cancel in-flight media processing cleanly.
	a.scheduler.Close()
	a.cancel()

	mediaCtx, mediaCancel := context.WithTimeout(context.Background(), 10*time.Second)
	if err := a.mediaProc.Close(mediaCtx); err != nil {
		log.Printf("[Shutdown] Media worker pool shutdown timeout: %v", err)
	}
	mediaCancel()
	a.scheduler.Wait()

	// Drain queued outgoing replies briefly while WhatsApp socket is still connected.
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := a.outbox.Shutdown(drainCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		log.Printf("[Shutdown] Outbox shutdown: %v", err)
	}
	drainCancel()

	a.monitor.LogNow()
	a.monitor.Stop()

	if a.client != nil && a.client.IsConnected() {
		a.client.Disconnect()
	}
	a.handler.Close()
	if err := a.hygiene.Flush(); err != nil {
		log.Printf("[Hygiene] Gagal menyimpan state saat shutdown: %v", err)
	}
	config.CleanTmpDir(a.cfg.TmpDir)
	if err := a.container.Close(); err != nil {
		log.Printf("[Auth] Gagal menutup database sesi: %v", err)
	}
}

func (a *App) onEvent(rawEvt any) {
	switch evt := rawEvt.(type) {
	case *events.Connected:
		log.Printf("Bot connected successfully.")
		go a.hygiene.EnsureAppStateKey(a.ctx)
		a.hygiene.StartCleanupScheduler(a.ctx)

	case *events.Disconnected:
		// whatsmeow dispatches Disconnected asynchronously; guard against cancelling a newer active reconnect.
		if a.client == nil || !a.client.IsConnected() {
			a.hygiene.CancelAppStateSync()
		}
		log.Printf("Connection closed. Auto-reconnect enabled.")

	case *events.LoggedOut:
		if a.client != nil {
			a.client.EnableAutoReconnect = false
			if a.client.IsConnected() {
				a.client.Disconnect()
			}
		}
		a.hygiene.CancelAppStateSync()
		a.hygiene.StopCleanupScheduler()
		log.Printf("Logged out. Perlu pairing ulang (%s). Jalankan dengan --clean atau --reset untuk menautkan ulang.", evt.PermanentDisconnectDescription())

	case *events.StreamReplaced:
		if a.client != nil {
			a.client.EnableAutoReconnect = false
			if a.client.IsConnected() {
				a.client.Disconnect()
			}
		}
		a.hygiene.CancelAppStateSync()
		a.hygiene.StopCleanupScheduler()
		log.Printf("Stream replaced by another session. Periksa instance bot lain.")

	case *events.AppStateSyncComplete:
		if evt.Name == appstate.WAPatchRegularLow || evt.Name == appstate.WAPatchRegularHigh {
			a.hygiene.ResetAppStateWarning()
			go a.hygiene.FlushPendingHygiene(a.ctx)
		}

	case *events.Message:
		if a.stopping.Load() || evt.Message == nil {
			return
		}
		chat := evt.Info.Chat
		if chat.IsEmpty() || evt.Info.IsGroup || chat.Server == types.BroadcastServer || chat.IsBroadcastList() || a.isOwnChat(chat) {
			return
		}
		if evt.Info.IsFromMe {
			if evt.Message.GetProtocolMessage() == nil && evt.Message.GetSenderKeyDistributionMessage() == nil {
				if ref := incomingEventToRef(evt); ref != nil {
					a.hygiene.Store().RecordOutgoing(chat.ToNonAD().String(), ref)
				}
			}
			return
		}
		a.scheduler.Enqueue(chat.ToNonAD().String(), evt)
	}
}

func (a *App) isOwnChat(chat types.JID) bool {
	if a.client == nil || a.client.Store == nil {
		return false
	}
	if a.client.Store.ID != nil && chat.User == a.client.Store.ID.User && chat.Server == a.client.Store.ID.Server {
		return true
	}
	if !a.client.Store.LID.IsEmpty() && chat.User == a.client.Store.LID.User && chat.Server == a.client.Store.LID.Server {
		return true
	}
	return false
}

type waClientAdapter struct {
	client     *whatsmeow.Client
	outbox     *outbox.Queue
	builder    *SoundStickerBuilder
	cfg        config.Config
	appStateMu sync.Mutex
}

func (w *waClientAdapter) IsConnected() bool {
	return w.client != nil && w.client.IsConnected() && w.client.IsLoggedIn()
}

func (w *waClientAdapter) HasAppStateKey(ctx context.Context) (bool, error) {
	if w.client == nil || w.client.Store == nil || w.client.Store.AppStateKeys == nil {
		return false, nil
	}
	keyID, err := w.client.Store.AppStateKeys.GetLatestAppStateSyncKeyID(ctx)
	if err != nil {
		return false, err
	}
	return len(keyID) > 0, nil
}

func (w *waClientAdapter) FetchAppState(ctx context.Context, name appstate.WAPatchName, fullSync, onlyIfNotSynced bool) error {
	w.appStateMu.Lock()
	defer w.appStateMu.Unlock()
	return w.client.FetchAppState(ctx, name, fullSync, onlyIfNotSynced)
}

func (w *waClientAdapter) SendAppState(ctx context.Context, patch appstate.PatchInfo) error {
	w.appStateMu.Lock()
	defer w.appStateMu.Unlock()
	return w.client.SendAppState(ctx, patch)
}

func (w *waClientAdapter) ResolveAltJID(ctx context.Context, jid types.JID) (types.JID, bool) {
	if w.client == nil || w.client.Store == nil || w.client.Store.LIDs == nil {
		return types.EmptyJID, false
	}
	switch jid.Server {
	case types.HiddenUserServer:
		pn, err := w.client.Store.LIDs.GetPNForLID(ctx, jid)
		if err == nil && !pn.IsEmpty() {
			return pn.ToNonAD(), true
		}
	case types.DefaultUserServer:
		lid, err := w.client.Store.LIDs.GetLIDForPN(ctx, jid)
		if err == nil && !lid.IsEmpty() {
			return lid.ToNonAD(), true
		}
	}
	return types.EmptyJID, false
}

func (w *waClientAdapter) MarkRead(ctx context.Context, chat, sender types.JID, msgID types.MessageID) {
	_ = w.client.MarkRead(ctx, []types.MessageID{msgID}, time.Now(), chat, sender)
}

func (w *waClientAdapter) SetPresence(ctx context.Context, chat types.JID, state types.ChatPresence) {
	_ = w.client.SendChatPresence(ctx, chat, state, types.ChatPresenceMediaText)
}

func (w *waClientAdapter) SendReaction(ctx context.Context, chat, sender types.JID, msgID types.MessageID, reaction string) {
	msg := w.client.BuildReaction(chat, sender, msgID, reaction)
	if w.outbox == nil {
		_, _ = w.client.SendMessage(ctx, chat, msg)
		return
	}
	_ = w.outbox.EnqueueAsync(chat.String(), "reaction", func(sendCtx context.Context, outID types.MessageID) (whatsmeow.SendResponse, error) {
		return w.client.SendMessage(sendCtx, chat, msg, whatsmeow.SendRequestExtra{ID: outID})
	})
}

func (w *waClientAdapter) SendText(ctx context.Context, chat types.JID, text string, quoted *events.Message) (*hygiene.MessageRef, error) {
	var msg *waE2E.Message
	if quoted != nil {
		msg = &waE2E.Message{
			ExtendedTextMessage: &waE2E.ExtendedTextMessage{
				Text:        proto.String(text),
				ContextInfo: buildQuoteContext(quoted),
			},
		}
	} else {
		msg = &waE2E.Message{
			Conversation: proto.String(text),
		}
	}

	resp, err := w.sendQueuedMessage(ctx, chat, "text", msg)
	if err != nil {
		return nil, err
	}
	return sentRespToRef(chat, resp), nil
}

func (w *waClientAdapter) SendSticker(ctx context.Context, chat types.JID, webpBytes []byte, isAnimated bool, quoted *events.Message) (*hygiene.MessageRef, error) {
	up, err := w.client.Upload(ctx, webpBytes, whatsmeow.MediaImage)
	if err != nil {
		return nil, err
	}

	sticker := &waE2E.StickerMessage{
		URL:           proto.String(up.URL),
		DirectPath:    proto.String(up.DirectPath),
		MediaKey:      up.MediaKey,
		FileEncSHA256: up.FileEncSHA256,
		FileSHA256:    up.FileSHA256,
		FileLength:    proto.Uint64(up.FileLength),
		Mimetype:      proto.String("image/webp"),
		Width:         proto.Uint32(512),
		Height:        proto.Uint32(512),
		IsAnimated:    proto.Bool(isAnimated),
		StickerSentTS: proto.Int64(time.Now().UnixMilli()),
	}
	if quoted != nil {
		sticker.ContextInfo = buildQuoteContext(quoted)
	}

	resp, err := w.sendQueuedMessage(ctx, chat, "sticker", &waE2E.Message{
		StickerMessage: sticker,
	})
	if err != nil {
		return nil, err
	}
	return sentRespToRef(chat, resp), nil
}

func (w *waClientAdapter) SendSoundSticker(ctx context.Context, chat types.JID, assets *media.SoundStickerAssets, quoted *events.Message) (*hygiene.MessageRef, error) {
	if err := media.ValidateSoundStickerAssets(assets, w.cfg.MaxSoundStickerWebPBytes, w.cfg.MaxSoundStickerAudioSize); err != nil {
		return nil, fmt.Errorf("validate sound sticker assets: %w", err)
	}

	var (
		wg        sync.WaitGroup
		visualUp  whatsmeow.UploadResponse
		visualErr error
		audioUp   whatsmeow.UploadResponse
		audioErr  error
	)

	// Upload visual animated WebP and OGG/Opus audio as two separate encrypted WhatsApp media attachments.
	wg.Add(2)
	go func() {
		defer wg.Done()
		visualUp, visualErr = w.client.Upload(ctx, assets.WebPBytes, whatsmeow.MediaImage)
	}()
	go func() {
		defer wg.Done()
		audioUp, audioErr = w.client.Upload(ctx, assets.AudioBytes, whatsmeow.MediaAudio)
	}()
	wg.Wait()

	if visualErr != nil {
		return nil, fmt.Errorf("upload sound sticker visual: %w", visualErr)
	}
	if audioErr != nil {
		return nil, fmt.Errorf("upload sound sticker audio: %w", audioErr)
	}

	builder := w.builder
	if builder == nil {
		builder = NewSoundStickerBuilder()
	}
	waMsg, err := builder.Build(SoundStickerBuildInput{
		VisualUpload:  visualUp,
		AudioUpload:   audioUp,
		Width:         assets.Width,
		Height:        assets.Height,
		AudioSeconds:  assets.AudioSeconds,
		AudioWaveform: assets.AudioWaveform,
		Emojis:        assets.Emojis,
		SoundSHA256:   assets.SoundSHA256,
		Quoted:        quoted,
	})
	if err != nil {
		return nil, fmt.Errorf("build sound sticker message: %w", err)
	}

	resp, err := w.sendQueuedMessage(ctx, chat, "sound_sticker", waMsg)
	if err != nil {
		return nil, err
	}
	log.Printf("[ssticker] Sent id=%s webp=%dB ogg=%dB dur=%ds wf=%dB visPath=%t audPath=%t",
		resp.ID, len(assets.WebPBytes), len(assets.AudioBytes), assets.AudioSeconds,
		len(assets.AudioWaveform), visualUp.DirectPath != "", audioUp.DirectPath != "",
	)
	return sentRespToRef(chat, resp), nil
}

func (w *waClientAdapter) sendQueuedMessage(ctx context.Context, chat types.JID, kind string, msg *waE2E.Message) (whatsmeow.SendResponse, error) {
	if w.outbox == nil {
		return w.client.SendMessage(ctx, chat, msg)
	}
	return w.outbox.Enqueue(ctx, chat.String(), kind, func(sendCtx context.Context, outID types.MessageID) (whatsmeow.SendResponse, error) {
		return w.client.SendMessage(sendCtx, chat, msg, whatsmeow.SendRequestExtra{ID: outID})
	})
}

func (w *waClientAdapter) DownloadImage(ctx context.Context, img *waE2E.ImageMessage) ([]byte, error) {
	if img == nil {
		return nil, errors.New("image message is nil")
	}
	return w.client.Download(ctx, img)
}

func (w *waClientAdapter) DownloadImageToFile(ctx context.Context, img *waE2E.ImageMessage, targetPath string, maxBytes int64) error {
	if img == nil {
		return media.NewUserError("Gagal mengunduh gambar. Coba kirim ulang.")
	}
	return w.downloadMediaToFile(ctx, img, img.GetFileLength(), targetPath, maxBytes, maxSizeMessage("Gambar", maxBytes), "Gagal mengunduh gambar. Coba kirim ulang.")
}

func (w *waClientAdapter) DownloadAudioToFile(ctx context.Context, aud *waE2E.AudioMessage, targetPath string, maxBytes int64) error {
	if aud == nil {
		return media.NewUserError("Gagal mengunduh audio. Coba kirim ulang.")
	}
	return w.downloadMediaToFile(ctx, aud, aud.GetFileLength(), targetPath, maxBytes, maxSizeMessage("Audio", maxBytes), "Gagal mengunduh audio. Coba kirim ulang.")
}

func (w *waClientAdapter) DownloadVideoToFile(ctx context.Context, vid *waE2E.VideoMessage, targetPath string, maxBytes int64) error {
	if vid == nil {
		return media.NewUserError("Gagal mengunduh media. Coba kirim ulang.")
	}
	return w.downloadMediaToFile(ctx, vid, vid.GetFileLength(), targetPath, maxBytes, maxSizeMessage("Video", maxBytes), "Gagal mengunduh media. Coba kirim ulang.")
}

func maxSizeMessage(label string, maxBytes int64) string {
	mb := maxBytes / (1024 * 1024)
	if mb <= 0 {
		mb = config.DefaultMaxMediaSizeMB
	}
	return fmt.Sprintf("%s terlalu besar (maks %dMB).", label, mb)
}

func (w *waClientAdapter) downloadMediaToFile(
	ctx context.Context,
	msg whatsmeow.DownloadableMessage,
	reportedLen uint64,
	targetPath string,
	maxBytes int64,
	tooLargeMsg string,
	failMsg string,
) error {
	if maxBytes > 0 && reportedLen > uint64(maxBytes) {
		return media.NewUserError(tooLargeMsg)
	}

	f, err := os.OpenFile(targetPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return media.NewUserError(failMsg)
	}

	dlErr := w.client.DownloadToFile(ctx, msg, f)
	stat, statErr := f.Stat()
	_ = f.Close()

	if dlErr != nil {
		media.SafeRemove(targetPath)
		log.Printf("[media] Gagal mengunduh media: %v", dlErr)
		return media.NewUserError(failMsg)
	}
	if statErr != nil {
		media.SafeRemove(targetPath)
		return media.NewUserError(failMsg)
	}
	if maxBytes > 0 && stat.Size() > maxBytes {
		media.SafeRemove(targetPath)
		return media.NewUserError(tooLargeMsg)
	}
	return nil
}

func buildQuoteContext(orig *events.Message) *waE2E.ContextInfo {
	if orig == nil {
		return nil
	}
	participant := orig.Info.Sender.ToNonAD().String()
	return &waE2E.ContextInfo{
		StanzaID:      proto.String(orig.Info.ID),
		Participant:   proto.String(participant),
		QuotedMessage: orig.Message,
	}
}

func sentRespToRef(chat types.JID, resp whatsmeow.SendResponse) *hygiene.MessageRef {
	if resp.ID == "" {
		return nil
	}
	ts := resp.Timestamp.Unix()
	if ts <= 0 {
		ts = time.Now().Unix()
	}
	return &hygiene.MessageRef{
		Key: hygiene.MessageKeyRef{
			RemoteJID: chat.ToNonAD().String(),
			ID:        resp.ID,
			FromMe:    true,
		},
		MessageTimestamp: ts,
	}
}
