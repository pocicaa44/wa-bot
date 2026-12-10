package bot

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"unicode"

	"github.com/mdp/qrterminal/v3"
	"go.mau.fi/whatsmeow"

	"whatsapp-sticker-bot/internal/config"
)

func NormalizePhoneNumber(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	clean := b.String()
	if strings.HasPrefix(clean, "0") {
		clean = "62" + clean[1:]
	}
	return clean
}

func FormatPairingCode(code string) string {
	clean := strings.ReplaceAll(strings.TrimSpace(code), "-", "")
	if len(clean) == 8 {
		return clean[:4] + "-" + clean[4:]
	}
	return code
}

func promptLine(r io.Reader, w io.Writer, question string) (string, error) {
	return promptLineCtx(context.Background(), r, w, question)
}

func promptLineCtx(ctx context.Context, r io.Reader, w io.Writer, question string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, err := fmt.Fprint(w, question); err != nil {
		return "", err
	}
	type readResult struct {
		line string
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		reader := bufio.NewReader(r)
		line, err := reader.ReadString('\n')
		ch <- readResult{line: line, err: err}
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		if res.err != nil && !errors.Is(res.err, io.EOF) {
			return "", res.err
		}
		return strings.TrimSpace(res.line), nil
	}
}

func SelectAuthMethod(cfg config.Config, r io.Reader, w io.Writer) (string, error) {
	return selectAuthMethodCtx(context.Background(), cfg, r, w)
}

func selectAuthMethodCtx(ctx context.Context, cfg config.Config, r io.Reader, w io.Writer) (string, error) {
	if cfg.AuthMethod == "qr" || cfg.AuthMethod == "pairing" {
		return cfg.AuthMethod, nil
	}
	ans, err := promptLineCtx(ctx, r, w, "Link device via [1] QR Code (default) or [2] Pairing Code: ")
	if err != nil {
		return "", err
	}
	if ans == "2" {
		return "pairing", nil
	}
	return "qr", nil
}

func ResolvePhoneNumber(cfg config.Config, r io.Reader, w io.Writer) (string, error) {
	return resolvePhoneNumberCtx(context.Background(), cfg, r, w)
}

func resolvePhoneNumberCtx(ctx context.Context, cfg config.Config, r io.Reader, w io.Writer) (string, error) {
	if cfg.PhoneNumber != "" {
		return NormalizePhoneNumber(cfg.PhoneNumber), nil
	}
	ans, err := promptLineCtx(ctx, r, w, "Enter WhatsApp phone number with country code (e.g. 628123456789): ")
	if err != nil {
		return "", err
	}
	return NormalizePhoneNumber(ans), nil
}

func LinkDevice(ctx context.Context, client *whatsmeow.Client, cfg config.Config) error {
	method, err := selectAuthMethodCtx(ctx, cfg, os.Stdin, os.Stdout)
	if err != nil {
		return fmt.Errorf("select auth method: %w", err)
	}

	var phone string
	if method == "pairing" {
		phone, err = resolvePhoneNumberCtx(ctx, cfg, os.Stdin, os.Stdout)
		if err != nil {
			return fmt.Errorf("read phone number: %w", err)
		}
		if phone == "" {
			return errors.New("phone number is required for pairing code authentication")
		}
	}

	qrChan, err := client.GetQRChannel(ctx)
	if err != nil {
		return fmt.Errorf("get QR channel: %w", err)
	}

	if err := client.Connect(); err != nil {
		return fmt.Errorf("connect for linking: %w", err)
	}

	pairingRequested := false
	linked := false
	for evt := range qrChan {
		switch evt.Event {
		case "code":
			if method == "qr" {
				fmt.Println("Scan QR berikut dengan WhatsApp:")
				qrterminal.GenerateHalfBlock(evt.Code, qrterminal.L, os.Stdout)
			} else if !pairingRequested {
				pairingRequested = true
				code, pairErr := client.PairPhone(ctx, phone, true, whatsmeow.PairClientChrome, "Chrome (Linux)")
				if pairErr != nil {
					log.Printf("Failed to request pairing code: %v", pairErr)
					pairingRequested = false
				} else {
					fmt.Printf("Pairing code: %s\n", FormatPairingCode(code))
				}
			}
		case "success":
			linked = true
			log.Printf("[Auth] Device linked successfully.")
			return nil
		case "timeout":
			return errors.New("pairing timed out before linking completed")
		case "error":
			if evt.Error != nil {
				return fmt.Errorf("pairing error: %w", evt.Error)
			}
			return errors.New("pairing failed")
		default:
			log.Printf("[Auth] Login event: %s", evt.Event)
		}
	}
	if !linked && client.Store.ID == nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return errors.New("pairing channel closed before linking completed")
	}
	return nil
}
