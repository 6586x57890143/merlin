package rolemenus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/gif"
	_ "image/jpeg" // image.Decode only reads the formats registered with it
	"image/png"
	"io"
	"net/http"
	"strings"
	"time"
)

// Banner limits. Discord shows a gallery image at about 550 px wide, so
// anything much past this is weight nobody sees; the pixel cap also bounds
// what decoding a hostile file can cost.
const (
	maxBannerBytes  = 8 << 20
	maxBannerPixels = 4096 * 4096
	maxGIFPixels    = 1024 * 1024
	fetchTimeout    = 15 * time.Second
)

// fetchURL reads a banner upload from Discord's CDN, bounded in time and
// size.
func fetchURL(ctx context.Context, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching the upload: %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBannerBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBannerBytes {
		return nil, fmt.Errorf("the image is over %d MB", maxBannerBytes>>20)
	}
	return data, nil
}

// cleanBanner re-encodes an uploaded image, which is what strips it of
// everything but pixels: EXIF (a phone photo's GPS position among it),
// text chunks, comments. A PNG or JPEG comes back as a PNG; a GIF stays a
// GIF, every frame kept, so an animated banner still moves.
func cleanBanner(data []byte) ([]byte, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", errors.New("that is not a PNG, JPEG or GIF image")
	}
	if cfg.Width*cfg.Height > maxBannerPixels || cfg.Width == 0 || cfg.Height == 0 {
		return nil, "", fmt.Errorf("the image is %dx%d; keep it under %d pixels in all", cfg.Width, cfg.Height, maxBannerPixels)
	}
	var out bytes.Buffer
	switch format {
	case "gif":
		// ponytail: DecodeAll holds every frame, so a small file of many
		// tiny-compressing frames costs memory; the canvas cap bounds each
		// frame and only an admin can upload. Stream frames if that bites.
		if cfg.Width*cfg.Height > maxGIFPixels {
			return nil, "", fmt.Errorf("an animated banner is at most %d pixels in all; this is %dx%d", maxGIFPixels, cfg.Width, cfg.Height)
		}
		g, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return nil, "", fmt.Errorf("reading the GIF: %w", err)
		}
		if len(g.Image) > 500 {
			return nil, "", errors.New("the GIF has over 500 frames")
		}
		if err := gif.EncodeAll(&out, g); err != nil {
			return nil, "", err
		}
		return out.Bytes(), "banner.gif", nil
	case "png", "jpeg":
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, "", fmt.Errorf("reading the image: %w", err)
		}
		if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, img); err != nil {
			return nil, "", err
		}
		return out.Bytes(), "banner.png", nil
	}
	return nil, "", fmt.Errorf("%s images aren't supported; use PNG, JPEG or GIF", strings.ToUpper(format))
}
