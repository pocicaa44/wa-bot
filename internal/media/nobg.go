package media

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"io"
	"log"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"time"
)

const (
	rembgHTTPTimeout = 30 * time.Second
	rembgCLITimeout  = 45 * time.Second
	nobgMaxWorkSide  = 1024
)

func (p *Processor) removeBackground(ctx context.Context, inputPath, outputPath string) error {
	if p.cfg.RembgAPIURL != "" {
		if err := removeBackgroundHTTP(ctx, p.cfg.RembgAPIURL, inputPath, outputPath, p.cfg.MaxMediaBytes); err == nil {
			return nil
		} else if ctx.Err() != nil {
			return ctx.Err()
		} else {
			log.Printf("[nobg] REMBG_API_URL gagal (%v); beralih ke mode ringan bawaan.", err)
		}
	}

	if p.cfg.RembgPath != "" {
		if err := removeBackgroundCLI(ctx, p.cfg.RembgPath, inputPath, outputPath); err == nil {
			return nil
		} else if ctx.Err() != nil {
			return ctx.Err()
		} else {
			log.Printf("[nobg] REMBG_PATH gagal (%v); beralih ke mode ringan bawaan.", err)
		}
	}

	return p.removeBackgroundBuiltin(ctx, inputPath, outputPath)
}

func removeBackgroundHTTP(ctx context.Context, apiURL, inputPath, outputPath string, maxBytes int64) error {
	reqCtx, cancel := context.WithTimeout(ctx, rembgHTTPTimeout)
	defer cancel()

	inFile, err := os.Open(inputPath)
	if err != nil {
		return err
	}
	defer inFile.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filepath.Base(inputPath))
	if err != nil {
		return err
	}
	if _, err := io.Copy(part, inFile); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, apiURL, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := (&http.Client{Timeout: rembgHTTPTimeout}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("rembg API status %d", resp.StatusCode)
	}

	limit := maxBytes
	if limit <= 0 {
		limit = 20 * 1024 * 1024
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if int64(len(data)) > limit || len(data) == 0 {
		return fmt.Errorf("rembg API returned invalid payload size: %d", len(data))
	}
	return os.WriteFile(outputPath, data, 0o600)
}

func removeBackgroundCLI(ctx context.Context, rembgPath, inputPath, outputPath string) error {
	runCtx, cancel := context.WithTimeout(ctx, rembgCLITimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, rembgPath, "i", inputPath, outputPath)
	var stderr limitedBuffer
	stderr.max = 64 * 1024
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("rembg cli failed: %w: %s", err, stderr.buf.String())
	}
	info, err := os.Stat(outputPath)
	if err != nil || info.Size() == 0 {
		return fmt.Errorf("rembg cli produced empty output")
	}
	return nil
}

func (p *Processor) removeBackgroundBuiltin(ctx context.Context, inputPath, outputPath string) error {
	normPNG := p.TempFilePath("nobg_norm", ".png")
	defer SafeRemove(normPNG)

	// Normalize any input format (JPEG/PNG/WebP/HEIC) to bounded RGBA PNG to keep RAM usage tiny.
	vf := fmt.Sprintf("scale='min(%d,iw)':'min(%d,ih)':force_original_aspect_ratio=decrease,format=rgba", nobgMaxWorkSide, nobgMaxWorkSide)
	args := append([]string{"-y", "-hide_banner", "-loglevel", "error"}, p.ffmpegThreadArgs()...)
	args = append(args, "-i", inputPath, "-vf", vf, "-frames:v", "1", normPNG)
	if err := p.runFFmpeg(ctx, args, staticFFmpegTimeout); err != nil {
		return err
	}

	f, err := os.Open(normPNG)
	if err != nil {
		return err
	}
	src, err := png.Decode(f)
	_ = f.Close()
	if err != nil {
		return fmt.Errorf("decode normalized png for nobg: %w", err)
	}

	outImg := RemoveBackgroundImage(src)

	outFile, err := os.OpenFile(outputPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	encErr := enc.Encode(outFile, outImg)
	closeErr := outFile.Close()
	if encErr != nil {
		return encErr
	}
	return closeErr
}

type rgbColor struct {
	r, g, b float64
}

func colorDist(r1, g1, b1, r2, g2, b2 float64) float64 {
	dr := r1 - r2
	dg := g1 - g2
	db := b1 - b2
	return math.Sqrt((2.0*dr*dr + 4.0*dg*dg + 3.0*db*db) / 9.0)
}

func toNRGBA(src image.Image) *image.NRGBA {
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

// RemoveBackgroundImage performs lightweight border-seeded flood-fill background removal
// with gradient tolerance and 1px soft edge feathering in pure Go.
func RemoveBackgroundImage(src image.Image) *image.NRGBA {
	img := toNRGBA(src)
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	if w < 3 || h < 3 {
		return img
	}

	centroids := extractBorderCentroids(img, w, h, 4)
	if len(centroids) == 0 {
		return img
	}

	baseThresh := 38.0
	gradThresh := 12.0
	mask, bgCount := floodFillBackground(img, w, h, centroids, baseThresh, gradThresh)

	total := w * h
	if float64(bgCount) > float64(total)*0.96 {
		baseThresh = 20.0
		gradThresh = 7.0
		mask, _ = floodFillBackground(img, w, h, centroids, baseThresh, gradThresh)
	}

	// Clear removed background pixels.
	for y := 0; y < h; y++ {
		rowOff := y * img.Stride
		maskRow := y * w
		for x := 0; x < w; x++ {
			if mask[maskRow+x] {
				img.Pix[rowOff+x*4+3] = 0
			}
		}
	}

	// Soft-feather foreground pixels touching the removed background boundary.
	for y := 0; y < h; y++ {
		rowOff := y * img.Stride
		maskRow := y * w
		for x := 0; x < w; x++ {
			if mask[maskRow+x] {
				continue
			}
			bgNeighbors := 0
			for dy := -1; dy <= 1; dy++ {
				ny := y + dy
				if ny < 0 || ny >= h {
					continue
				}
				for dx := -1; dx <= 1; dx++ {
					if dx == 0 && dy == 0 {
						continue
					}
					nx := x + dx
					if nx < 0 || nx >= w {
						continue
					}
					if mask[ny*w+nx] {
						bgNeighbors++
					}
				}
			}
			if bgNeighbors == 0 {
				continue
			}

			off := rowOff + x*4
			a := img.Pix[off+3]
			if a == 0 {
				continue
			}
			d := minCentroidDist(float64(img.Pix[off]), float64(img.Pix[off+1]), float64(img.Pix[off+2]), centroids)
			if d < baseThresh*1.5 {
				factor := (d - baseThresh*0.45) / (baseThresh * 1.05)
				if factor < 0.15 {
					factor = 0.15
				}
				if factor > 1.0 {
					factor = 1.0
				}
				img.Pix[off+3] = uint8(math.Round(float64(a) * factor))
			}
		}
	}

	return img
}

func extractBorderCentroids(img *image.NRGBA, w, h, maxClusters int) []rgbColor {
	type binAcc struct {
		count   int
		r, g, b float64
	}
	bins := make(map[int]*binAcc, 64)

	addSample := func(x, y int) {
		off := y*img.Stride + x*4
		if img.Pix[off+3] < 128 {
			return
		}
		r, g, b := img.Pix[off], img.Pix[off+1], img.Pix[off+2]
		key := (int(r>>4) << 8) | (int(g>>4) << 4) | int(b>>4)
		acc := bins[key]
		if acc == nil {
			acc = &binAcc{}
			bins[key] = acc
		}
		acc.count++
		acc.r += float64(r)
		acc.g += float64(g)
		acc.b += float64(b)
	}

	rim := 2
	if w < 6 || h < 6 {
		rim = 1
	}
	for y := 0; y < rim; y++ {
		for x := 0; x < w; x++ {
			addSample(x, y)
			addSample(x, h-1-y)
		}
	}
	for y := rim; y < h-rim; y++ {
		for x := 0; x < rim; x++ {
			addSample(x, y)
			addSample(w-1-x, y)
		}
	}

	if len(bins) == 0 {
		return nil
	}

	sorted := make([]*binAcc, 0, len(bins))
	totalBorder := 0
	for _, acc := range bins {
		sorted = append(sorted, acc)
		totalBorder += acc.count
	}
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].count > sorted[j].count
	})

	minClusterPixels := totalBorder / 25
	if minClusterPixels < 2 {
		minClusterPixels = 2
	}

	var centroids []rgbColor
	for _, acc := range sorted {
		if len(centroids) >= maxClusters {
			break
		}
		if len(centroids) > 0 && acc.count < minClusterPixels {
			break
		}
		c := rgbColor{
			r: acc.r / float64(acc.count),
			g: acc.g / float64(acc.count),
			b: acc.b / float64(acc.count),
		}
		// Avoid near-duplicate centroids.
		tooClose := false
		for _, existing := range centroids {
			if colorDist(c.r, c.g, c.b, existing.r, existing.g, existing.b) < 18.0 {
				tooClose = true
				break
			}
		}
		if !tooClose {
			centroids = append(centroids, c)
		}
	}
	return centroids
}

func minCentroidDist(r, g, b float64, centroids []rgbColor) float64 {
	best := math.MaxFloat64
	for _, c := range centroids {
		d := colorDist(r, g, b, c.r, c.g, c.b)
		if d < best {
			best = d
		}
	}
	return best
}

func floodFillBackground(img *image.NRGBA, w, h int, centroids []rgbColor, baseThresh, gradThresh float64) ([]bool, int) {
	mask := make([]bool, w*h)
	queue := make([]int, 0, (w+h)*4)
	bgCount := 0

	trySeed := func(x, y int) {
		idx := y*w + x
		if mask[idx] {
			return
		}
		off := y*img.Stride + x*4
		a := img.Pix[off+3]
		if a < 32 || minCentroidDist(float64(img.Pix[off]), float64(img.Pix[off+1]), float64(img.Pix[off+2]), centroids) <= baseThresh {
			mask[idx] = true
			queue = append(queue, idx)
			bgCount++
		}
	}

	for x := 0; x < w; x++ {
		trySeed(x, 0)
		trySeed(x, h-1)
	}
	for y := 1; y < h-1; y++ {
		trySeed(0, y)
		trySeed(w-1, y)
	}

	maxGradCentDist := baseThresh * 1.75
	dirs := [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}

	for head := 0; head < len(queue); head++ {
		idx := queue[head]
		x := idx % w
		y := idx / w
		pOff := y*img.Stride + x*4
		pr, pg, pb := float64(img.Pix[pOff]), float64(img.Pix[pOff+1]), float64(img.Pix[pOff+2])

		for _, dir := range dirs {
			nx, ny := x+dir[0], y+dir[1]
			if nx < 0 || nx >= w || ny < 0 || ny >= h {
				continue
			}
			nIdx := ny*w + nx
			if mask[nIdx] {
				continue
			}
			nOff := ny*img.Stride + nx*4
			na := img.Pix[nOff+3]
			if na < 32 {
				mask[nIdx] = true
				queue = append(queue, nIdx)
				bgCount++
				continue
			}
			nr, ng, nb := float64(img.Pix[nOff]), float64(img.Pix[nOff+1]), float64(img.Pix[nOff+2])
			dCent := minCentroidDist(nr, ng, nb, centroids)
			if dCent <= baseThresh || (dCent <= maxGradCentDist && colorDist(pr, pg, pb, nr, ng, nb) <= gradThresh) {
				mask[nIdx] = true
				queue = append(queue, nIdx)
				bgCount++
			}
		}
	}

	return mask, bgCount
}
