package media

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"whatsapp-sticker-bot/internal/config"
)

func TestRemoveBackgroundImageClearsSolidBorderPreservesSubject(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 120, 120))
	white := color.NRGBA{R: 250, G: 250, B: 250, A: 255}
	subject := color.NRGBA{R: 220, G: 30, B: 40, A: 255}
	for y := 0; y < 120; y++ {
		for x := 0; x < 120; x++ {
			if x >= 35 && x < 85 && y >= 35 && y < 85 {
				img.SetNRGBA(x, y, subject)
			} else {
				img.SetNRGBA(x, y, white)
			}
		}
	}

	out := RemoveBackgroundImage(img)
	if out.NRGBAAt(2, 2).A != 0 {
		t.Fatalf("expected corner background pixel to be transparent, got alpha=%d", out.NRGBAAt(2, 2).A)
	}
	if out.NRGBAAt(117, 117).A != 0 {
		t.Fatalf("expected opposite corner background pixel to be transparent, got alpha=%d", out.NRGBAAt(117, 117).A)
	}
	if out.NRGBAAt(60, 60).A != 255 {
		t.Fatalf("expected center subject pixel to stay opaque, got alpha=%d", out.NRGBAAt(60, 60).A)
	}
}

func TestRemoveBackgroundHTTPUsesConfiguredRembgAPI(t *testing.T) {
	// Create a valid 16x16 transparent PNG returned by the mock rembg HTTP API.
	respImg := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	respImg.SetNRGBA(8, 8, color.NRGBA{R: 10, G: 200, B: 10, A: 255})
	var respBuf bytes.Buffer
	if err := png.Encode(&respBuf, respImg); err != nil {
		t.Fatal(err)
	}

	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if _, _, err := r.FormFile("file"); err != nil {
			http.Error(w, "missing file field", http.StatusBadRequest)
			return
		}
		called = true
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(respBuf.Bytes())
	}))
	defer srv.Close()

	tmpDir := t.TempDir()
	inPath := filepath.Join(tmpDir, "in.png")
	outPath := filepath.Join(tmpDir, "out.png")
	if err := os.WriteFile(inPath, respBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := config.Load(tmpDir)
	cfg.TmpDir = tmpDir
	cfg.RembgAPIURL = srv.URL
	proc := NewProcessor(cfg)

	if err := proc.removeBackground(context.Background(), inPath, outPath); err != nil {
		t.Fatalf("removeBackground via HTTP failed: %v", err)
	}
	if !called {
		t.Fatal("expected REMBG_API_URL endpoint to be called")
	}
	got, err := os.ReadFile(outPath)
	if err != nil || !bytes.Equal(got, respBuf.Bytes()) {
		t.Fatalf("expected output to match mock rembg PNG response, err=%v len=%d", err, len(got))
	}
}
