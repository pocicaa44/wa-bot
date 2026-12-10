package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"whatsapp-sticker-bot/internal/bot"
	"whatsapp-sticker-bot/internal/config"
)

type cliOptions struct {
	clean     bool
	cleanOnly bool
}

func parseCLIOptions(args []string, stderr io.Writer) (cliOptions, error) {
	var opts cliOptions
	var resetFlag bool
	var cleanOnlyFlag bool
	var resetOnlyFlag bool
	var logoutFlag bool

	fs := flag.NewFlagSet("whatsapp-sticker-bot", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&opts.clean, "clean", false, "Unlink/delete WhatsApp session and start fresh pairing")
	fs.BoolVar(&resetFlag, "reset", false, "Alias for --clean")
	fs.BoolVar(&cleanOnlyFlag, "clean-only", false, "Unlink/delete WhatsApp session and exit without pairing")
	fs.BoolVar(&resetOnlyFlag, "reset-only", false, "Alias for --clean-only")
	fs.BoolVar(&logoutFlag, "logout", false, "Alias for --clean-only")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: whatsapp-sticker-bot [options]")
		_, _ = fmt.Fprintln(stderr, "")
		_, _ = fmt.Fprintln(stderr, "Options:")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return opts, err
	}

	if resetFlag {
		opts.clean = true
	}
	if cleanOnlyFlag || resetOnlyFlag || logoutFlag {
		opts.cleanOnly = true
	}

	if fs.NArg() > 0 {
		if fs.NArg() == 1 {
			switch fs.Arg(0) {
			case "clean", "reset":
				opts.clean = true
				return opts, nil
			case "logout", "clean-only", "reset-only":
				opts.cleanOnly = true
				return opts, nil
			}
		}
		return opts, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	return opts, nil
}

func main() {
	log.SetFlags(log.LstdFlags)

	opts, err := parseCLIOptions(os.Args[1:], os.Stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}

	cfg := config.Load("")
	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	if opts.clean || opts.cleanOnly {
		if err := bot.ResetSession(sigCtx, cfg); err != nil {
			log.Fatalf("Fatal session reset error: %v", err)
		}
		if opts.cleanOnly {
			return
		}
	}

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

	app, err := bot.NewApp(sigCtx, cfg, false)
	if err != nil {
		log.Fatalf("Fatal initialization error: %v", err)
	}

	if err := app.Start(); err != nil {
		app.Shutdown()
		if sigCtx.Err() != nil {
			log.Printf("Startup cancelled by signal.")
			return
		}
		log.Fatalf("Fatal startup error: %v", err)
	}

	<-sigCtx.Done()
	stopSig()
	log.Printf("Shutting down...")
	app.Shutdown()
}
