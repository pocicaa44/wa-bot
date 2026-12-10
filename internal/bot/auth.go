package bot

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/mattn/go-colorable"
	"go.mau.fi/whatsmeow"
	"golang.org/x/term"
	"rsc.io/qr"

	"whatsapp-sticker-bot/internal/config"
)

const (
	defaultQRQuietZone = 2
	ansiQRReset        = "\x1b[0m"
	ansiQRInit         = "\x1b[38;5;16;48;5;231m"
	ansiQRBlackBG      = "\x1b[48;5;16m"
	ansiQRWhiteBG      = "\x1b[48;5;231m"
)

func qrUseColor() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb")
}

func terminalWidth(f *os.File) int {
	if f == nil {
		return 0
	}
	fd := int(f.Fd())
	if !term.IsTerminal(fd) {
		return 0
	}
	w, _, err := term.GetSize(fd)
	if err != nil || w <= 0 {
		return 0
	}
	return w
}

// RenderQRCode encodes code at Level L and writes a compact half-block QR code to w.
// When ANSI color is enabled, it uses explicit pure-black-on-pure-white 256-color cells
// so the QR stays high-contrast and non-inverted across light, dark, and themed terminals.
func RenderQRCode(w io.Writer, code string) (cols int, rows int, err error) {
	return renderQRCode(w, code, defaultQRQuietZone, qrUseColor())
}

func renderQRCode(w io.Writer, code string, quietZone int, useColor bool) (cols int, rows int, err error) {
	if code == "" {
		return 0, 0, errors.New("empty QR payload")
	}
	if quietZone < 1 {
		quietZone = defaultQRQuietZone
	}
	qrCode, err := qr.Encode(code, qr.L)
	if err != nil {
		return 0, 0, fmt.Errorf("encode QR: %w", err)
	}

	size := qrCode.Size
	cols = size + 2*quietZone
	estRows := (cols + 1) / 2

	var buf bytes.Buffer
	buf.Grow(cols * estRows * 8)

	for y := -quietZone; y < size+quietZone; y += 2 {
		rows++
		if useColor {
			buf.WriteString(ansiQRInit)
			blackBG := false
			for x := -quietZone; x < size+quietZone; x++ {
				top := qrCode.Black(x, y)
				bot := qrCode.Black(x, y+1)
				switch {
				case top && bot:
					if !blackBG {
						buf.WriteString(ansiQRBlackBG)
						blackBG = true
					}
					buf.WriteByte(' ')
				case !top && !bot:
					if blackBG {
						buf.WriteString(ansiQRWhiteBG)
						blackBG = false
					}
					buf.WriteByte(' ')
				case top && !bot:
					if blackBG {
						buf.WriteString(ansiQRWhiteBG)
						blackBG = false
					}
					buf.WriteString("▀")
				default:
					if blackBG {
						buf.WriteString(ansiQRWhiteBG)
						blackBG = false
					}
					buf.WriteString("▄")
				}
			}
			buf.WriteString(ansiQRReset)
			buf.WriteByte('\n')
			continue
		}

		for x := -quietZone; x < size+quietZone; x++ {
			top := qrCode.Black(x, y)
			bot := qrCode.Black(x, y+1)
			switch {
			case top && bot:
				buf.WriteByte(' ')
			case !top && !bot:
				buf.WriteString("█")
			case top && !bot:
				buf.WriteString("▄")
			default:
				buf.WriteString("▀")
			}
		}
		buf.WriteByte('\n')
	}

	if _, err := w.Write(buf.Bytes()); err != nil {
		return 0, 0, err
	}
	return cols, rows, nil
}

func formatQRHeader(attempt int, timeout time.Duration) string {
	secs := int(timeout.Round(time.Second) / time.Second)
	if attempt <= 1 {
		if secs > 0 {
			return fmt.Sprintf("Scan QR berikut di WhatsApp (Perangkat Tertaut -> Tautkan Perangkat, berlaku ~%ds):", secs)
		}
		return "Scan QR berikut di WhatsApp (Perangkat Tertaut -> Tautkan Perangkat):"
	}
	if secs > 0 {
		return fmt.Sprintf("QR diperbarui (#%d, berlaku ~%ds) - scan dengan WhatsApp:", attempt, secs)
	}
	return fmt.Sprintf("QR diperbarui (#%d) - scan dengan WhatsApp:", attempt)
}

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

	var qrOut io.Writer = os.Stdout
	if method == "qr" {
		restoreConsole := colorable.EnableColorsStdout(nil)
		defer restoreConsole()
		qrOut = colorable.NewColorableStdout()
	}

	qrAttempt := 0
	pairingRequested := false
	linked := false
	for evt := range qrChan {
		switch evt.Event {
		case "code":
			if method == "qr" {
				qrAttempt++
				var qrBuf bytes.Buffer
				cols, _, qrErr := RenderQRCode(&qrBuf, evt.Code)
				if qrErr != nil {
					log.Printf("[Auth] Gagal membuat QR code: %v", qrErr)
					continue
				}
				fmt.Fprintf(os.Stdout, "\n%s\n", formatQRHeader(qrAttempt, evt.Timeout))
				if termCols := terminalWidth(os.Stdout); termCols > 0 && termCols < cols {
					fmt.Fprintf(os.Stdout, "[Auth] Lebar terminal (%d kolom) lebih sempit dari QR (%d kolom). Perlebar terminal, perkecil zoom, atau gunakan AUTH_METHOD=pairing.\n", termCols, cols)
				}
				if _, writeErr := qrOut.Write(qrBuf.Bytes()); writeErr != nil {
					log.Printf("[Auth] Gagal menulis QR code ke terminal: %v", writeErr)
					continue
				}
				if qrAttempt == 1 {
					fmt.Fprintln(os.Stdout, "Tips: jika QR sulit dipindai, perkecil zoom font terminal atau gunakan AUTH_METHOD=pairing.")
				}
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
