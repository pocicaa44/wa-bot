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
	"path/filepath"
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
	ansiQRBlackBG      = "\x1b[48;5;16m"
	ansiQRWhiteBG      = "\x1b[48;5;231m"
)

func qrUseColor() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb")
}

func terminalSize(f *os.File) (cols, rows int) {
	if f == nil {
		return 0, 0
	}
	fd := int(f.Fd())
	if !term.IsTerminal(fd) {
		return 0, 0
	}
	w, h, err := term.GetSize(fd)
	if err != nil || w <= 0 || h <= 0 {
		return 0, 0
	}
	return w, h
}

func chooseQRQuietZone(qrSize, termCols int) int {
	if termCols > 0 && termCols < 2*(qrSize+2*defaultQRQuietZone) && termCols >= 2*(qrSize+2) {
		return 1
	}
	return defaultQRQuietZone
}

// RenderQRCode encodes code at Level L and writes a font-independent full-block QR code to w.
// Uses pure ASCII double-spaces ("  ") with explicit ANSI 256-color black/white backgrounds so
// broken Unicode half-block glyphs (▀/▄) in terminal fonts can never corrupt the QR modules.
func RenderQRCode(w io.Writer, code string) (cols int, rows int, err error) {
	return renderQRCode(w, code, defaultQRQuietZone, qrUseColor())
}

func renderQRCode(w io.Writer, code string, quietZone int, useColor bool) (cols int, rows int, err error) {
	if code == "" {
		return 0, 0, errors.New("empty QR payload")
	}
	qrCode, err := qr.Encode(code, qr.L)
	if err != nil {
		return 0, 0, fmt.Errorf("encode QR: %w", err)
	}
	return writeEncodedQR(w, qrCode, quietZone, useColor)
}

func writeEncodedQR(w io.Writer, qrCode *qr.Code, quietZone int, useColor bool) (cols int, rows int, err error) {
	if qrCode == nil {
		return 0, 0, errors.New("nil QR code")
	}
	if quietZone < 1 {
		quietZone = defaultQRQuietZone
	}

	size := qrCode.Size
	modules := size + 2*quietZone
	cols = modules * 2
	rows = modules

	var buf bytes.Buffer
	buf.Grow(cols * rows * 4)

	for y := -quietZone; y < size+quietZone; y++ {
		if useColor {
			buf.WriteString(ansiQRWhiteBG)
			blackBG := false
			for x := -quietZone; x < size+quietZone; x++ {
				if qrCode.Black(x, y) {
					if !blackBG {
						buf.WriteString(ansiQRBlackBG)
						blackBG = true
					}
				} else if blackBG {
					buf.WriteString(ansiQRWhiteBG)
					blackBG = false
				}
				buf.WriteString("  ")
			}
			buf.WriteString(ansiQRReset)
			buf.WriteByte('\n')
			continue
		}

		for x := -quietZone; x < size+quietZone; x++ {
			if qrCode.Black(x, y) {
				buf.WriteString("  ")
			} else {
				buf.WriteString("██")
			}
		}
		buf.WriteByte('\n')
	}

	if _, err := w.Write(buf.Bytes()); err != nil {
		return 0, 0, err
	}
	return cols, rows, nil
}

func saveEncodedQRPNG(path string, qrCode *qr.Code) error {
	if path == "" || qrCode == nil {
		return errors.New("invalid QR PNG path or code")
	}
	if err := config.EnsureDir(filepath.Dir(path)); err != nil {
		return err
	}
	return os.WriteFile(path, qrCode.PNG(), 0o600)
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
	var qrPNGPath string
	if method == "qr" {
		restoreConsole := colorable.EnableColorsStdout(nil)
		defer restoreConsole()
		qrOut = colorable.NewColorableStdout()
		if cfg.TmpDir != "" {
			qrPNGPath = filepath.Join(cfg.TmpDir, "qr.png")
			defer func() {
				_ = os.Remove(qrPNGPath)
			}()
		}
	}

	qrAttempt := 0
	pairingRequested := false
	linked := false
	for evt := range qrChan {
		switch evt.Event {
		case "code":
			if method == "qr" {
				qrAttempt++
				qrCode, encErr := qr.Encode(evt.Code, qr.L)
				if encErr != nil {
					log.Printf("[Auth] Gagal membuat QR code: %v", encErr)
					continue
				}
				pngSaved := false
				if qrPNGPath != "" {
					if saveErr := saveEncodedQRPNG(qrPNGPath, qrCode); saveErr == nil {
						pngSaved = true
					}
				}

				termCols, termRows := terminalSize(os.Stdout)
				qz := chooseQRQuietZone(qrCode.Size, termCols)

				var qrBuf bytes.Buffer
				cols, rows, qrErr := writeEncodedQR(&qrBuf, qrCode, qz, qrUseColor())
				if qrErr != nil {
					log.Printf("[Auth] Gagal merender QR code: %v", qrErr)
					continue
				}

				fmt.Fprintf(os.Stdout, "\n%s\n", formatQRHeader(qrAttempt, evt.Timeout))
				if termCols > 0 && termCols < cols {
					fmt.Fprintf(os.Stdout, "[Auth] Lebar terminal (%d kolom) lebih sempit dari QR (%d kolom) - QR bisa terpotong/wrap. Perkecil zoom terminal (Ctrl + -), perlebar jendela, atau gunakan AUTH_METHOD=pairing.\n", termCols, cols)
				} else if termRows > 0 && termRows < rows+2 {
					fmt.Fprintf(os.Stdout, "[Auth] Tinggi terminal (%d baris) lebih pendek dari QR (%d baris). Perkecil zoom font terminal (Ctrl + -) agar seluruh QR terlihat utuh.\n", termRows, rows)
				}
				if _, writeErr := qrOut.Write(qrBuf.Bytes()); writeErr != nil {
					log.Printf("[Auth] Gagal menulis QR code ke terminal: %v", writeErr)
					continue
				}
				if pngSaved {
					fmt.Fprintf(os.Stdout, "QR PNG tersimpan di: %s\n", qrPNGPath)
				}
				if qrAttempt == 1 {
					fmt.Fprintln(os.Stdout, "Tips: perkecil zoom font terminal jika QR terpotong, atau gunakan AUTH_METHOD=pairing.")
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
