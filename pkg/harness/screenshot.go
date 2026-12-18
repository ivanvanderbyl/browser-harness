package harness

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"math"
	"strings"

	cdpc "github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
)

// ScreenshotOptions configures Page.captureScreenshot and optional post-processing.
type ScreenshotOptions struct {
	Format   string // "png" (default) or "jpeg"
	Quality  int    // 1..100 (jpeg only, defaults to 85)
	FullPage bool
	MaxWidth int // downscale proportionally if image width exceeds MaxWidth
}

// Screenshot captures the active page, returning raw image bytes and MIME type.
func (h *Harness) Screenshot(ctx context.Context, opts ScreenshotOptions) ([]byte, string, error) {
	sess, _, err := h.ActiveSession(ctx)
	if err != nil {
		return nil, "", err
	}

	format := strings.ToLower(strings.TrimSpace(opts.Format))
	if format == "jpg" {
		format = "jpeg"
	}
	if format == "" {
		format = "png"
	}

	params := page.CaptureScreenshotParams{}
	switch format {
	case "jpeg":
		params.Format = page.CaptureScreenshotFormatJpeg
		q := int64(opts.Quality)
		if q <= 0 || q > 100 {
			q = 85
		}
		params.Quality = &q
	case "png":
		params.Format = page.CaptureScreenshotFormatPng
	default:
		return nil, "", fmt.Errorf("unsupported screenshot format %q (expected png or jpeg)", opts.Format)
	}

	if opts.FullPage {
		beyond := true
		params.CaptureBeyondViewport = &beyond
	}

	res, err := cdpc.Call(ctx, sess, page.CaptureScreenshot, params)
	if err != nil {
		return nil, "", fmt.Errorf("Page.captureScreenshot: %w", err)
	}

	raw := res.Data

	mimeType := "image/" + format
	if opts.MaxWidth > 0 {
		resized, err := resizeImageMaxWidth(raw, format, opts.Quality, opts.MaxWidth)
		if err != nil {
			return nil, "", err
		}
		raw = resized
	}
	return raw, mimeType, nil
}

func resizeImageMaxWidth(raw []byte, format string, quality, maxWidth int) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode image for resize: %w", err)
	}
	b := src.Bounds()
	w := b.Dx()
	h := b.Dy()
	if w <= maxWidth || w <= 0 || h <= 0 {
		return raw, nil
	}

	newW := maxWidth
	newH := max(1, int(math.Round(float64(h)*float64(newW)/float64(w))))
	dst := scaleBilinear(src, newW, newH)

	var out bytes.Buffer
	switch format {
	case "jpeg":
		q := quality
		if q <= 0 || q > 100 {
			q = 85
		}
		if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: q}); err != nil {
			return nil, err
		}
	default:
		if err := png.Encode(&out, dst); err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

func scaleBilinear(src image.Image, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	sw := sb.Dx()
	sh := sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))

	for y := range dstH {
		sy := (float64(y)+0.5)*float64(sh)/float64(dstH) - 0.5
		y0 := clampInt(int(math.Floor(sy)), 0, sh-1)
		y1 := clampInt(y0+1, 0, sh-1)
		fy := math.Max(0, sy-float64(y0))

		for x := range dstW {
			sx := (float64(x)+0.5)*float64(sw)/float64(dstW) - 0.5
			x0 := clampInt(int(math.Floor(sx)), 0, sw-1)
			x1 := clampInt(x0+1, 0, sw-1)
			fx := math.Max(0, sx-float64(x0))

			c00 := color.NRGBAModel.Convert(src.At(sb.Min.X+x0, sb.Min.Y+y0)).(color.NRGBA)
			c10 := color.NRGBAModel.Convert(src.At(sb.Min.X+x1, sb.Min.Y+y0)).(color.NRGBA)
			c01 := color.NRGBAModel.Convert(src.At(sb.Min.X+x0, sb.Min.Y+y1)).(color.NRGBA)
			c11 := color.NRGBAModel.Convert(src.At(sb.Min.X+x1, sb.Min.Y+y1)).(color.NRGBA)

			dst.SetRGBA(x, y, color.RGBA{
				R: bilerp(c00.R, c10.R, c01.R, c11.R, fx, fy),
				G: bilerp(c00.G, c10.G, c01.G, c11.G, fx, fy),
				B: bilerp(c00.B, c10.B, c01.B, c11.B, fx, fy),
				A: bilerp(c00.A, c10.A, c01.A, c11.A, fx, fy),
			})
		}
	}
	return dst
}

func bilerp(v00, v10, v01, v11 uint8, fx, fy float64) uint8 {
	top := float64(v00)*(1-fx) + float64(v10)*fx
	bot := float64(v01)*(1-fx) + float64(v11)*fx
	val := math.Round(top*(1-fy) + bot*fy)
	if val < 0 {
		return 0
	}
	if val > 255 {
		return 255
	}
	return uint8(val)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
