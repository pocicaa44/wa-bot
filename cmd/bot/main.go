package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"whatsapp-sticker-bot/internal/bot"
	"whatsapp-sticker-bot/internal/config"
)

func hasCleanFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--clean" || arg == "--reset" {
			return true
		}
	}
	return false
}

func main() {
	log.SetFlags(log.LstdFlags)

	cfg := config.Load("")
	clean := hasCleanFlag(os.Args[1:])

	log.Printf("[Startup] media_workers=%d media_queue=%d max_media_mb=%d max_media_dur_s=%d send_delay_ms=%d outbox_max=%d send_workers=%d monitor=%t interval_s=%d",
		cfg.MediaWorkers,
		cfg.MediaQueueMaxSize,
		cfg.MaxMediaSizeMB,
		cfg.MaxMediaDurationSec,
		cfg.MessageSendDelay.Milliseconds(),
		cfg.MessageQueueMaxSize,
		cfg.MessageSendWorkers,
		cfg.ResourceMonitorEnabled,
		int(cfg.ResourceLogInterval.Seconds()),
	)

	app, err := bot.NewApp(context.Background(), cfg, clean)
	if err != nil {
		log.Fatalf("Fatal initialization error: %v", err)
	}

	if err := app.Start(); err != nil {
		app.Shutdown()
		log.Fatalf("Fatal startup error: %v", err)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	sig := <-sigCh

	log.Printf("Shutting down (%s)...", sig)
	app.Shutdown()
}
