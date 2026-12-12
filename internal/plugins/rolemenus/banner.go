package rolemenus

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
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
	// maxGIFFrames and maxGIFTotal bound what DecodeAll will allocate: the
	// frames are counted from the file's own block structure first, since
	// a frame of one colour compresses to almost nothing.
	maxGIFFrames = 500
	maxGIFTotal  = 64 << 20 // pixels across every frame, a byte each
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
		if cfg.Width*cfg.Height > maxGIFPixels {
			return nil, "", fmt.Errorf("an animated banner is at most %d pixels in all; this is %dx%d", maxGIFPixels, cfg.Width, cfg.Height)
		}
		frames, pixels, err := gifFrames(data)
		if err != nil {
			return nil, "", fmt.Errorf("reading the GIF: %w", err)
		}
		if frames > maxGIFFrames || pixels > maxGIFTotal {
			return nil, "", fmt.Errorf("the GIF is too heavy (%d frames); keep it under %d frames and short", frames, maxGIFFrames)
		}
		g, err := gif.DecodeAll(bytes.NewReader(data))
		if err != nil {
			return nil, "", fmt.Errorf("reading the GIF: %w", err)
		}
		if err := gif.EncodeAll(&out, g); err != nil {
			return nil, "", err
		}
		return sized(out.Bytes(), "banner.gif")
	case "png", "jpeg":
		img, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, "", fmt.Errorf("reading the image: %w", err)
		}
		// A photo stays a JPEG: as a PNG it can come out several times
		// the size and past what Discord takes.
		if format == "jpeg" {
			if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil {
				return nil, "", err
			}
			return sized(out.Bytes(), "banner.jpg")
		}
		if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, img); err != nil {
			return nil, "", err
		}
		return sized(out.Bytes(), "banner.png")
	}
	return nil, "", fmt.Errorf("%s images aren't supported; use PNG, JPEG or GIF", strings.ToUpper(format))
}

// sized refuses a cleaned banner that came out past the upload limit: one
// stored anyway would make every later redraw of the card fail.
func sized(data []byte, name string) ([]byte, string, error) {
	if len(data) > maxBannerBytes {
		return nil, "", fmt.Errorf("the image comes out over %d MB once cleaned; make it smaller", maxBannerBytes>>20)
	}
	return data, name, nil
}

// gifFrames counts a GIF's frames and their pixels from its block
// structure, decoding nothing, so a file can be refused before DecodeAll
// allocates every frame.
func gifFrames(data []byte) (frames int, pixels int64, err error) {
	short := errors.New("the file is cut short")
	if len(data) < 13 {
		return 0, 0, short
	}
	table := func(packed byte) int {
		if packed&0x80 == 0 {
			return 0
		}
		return 3 << ((packed & 7) + 1)
	}
	pos := 13 + table(data[10])
	skipBlocks := func() error {
		for {
			if pos >= len(data) {
				return short
			}
			n := int(data[pos])
			pos++
			if n == 0 {
				return nil
			}
			pos += n
		}
	}
	for {
		if pos >= len(data) {
			return 0, 0, short
		}
		switch data[pos] {
		case 0x3B: // trailer
			return frames, pixels, nil
		case 0x21: // extension: introducer, label, sub-blocks
			pos += 2
			if err := skipBlocks(); err != nil {
				return 0, 0, err
			}
		case 0x2C: // image: descriptor, local table, LZW size, sub-blocks
			if pos+10 > len(data) {
				return 0, 0, short
			}
			w := int64(data[pos+5]) | int64(data[pos+6])<<8
			h := int64(data[pos+7]) | int64(data[pos+8])<<8
			pos += 10 + table(data[pos+9]) + 1
			if err := skipBlocks(); err != nil {
				return 0, 0, err
			}
			frames++
			pixels += w * h
		default:
			return 0, 0, errors.New("the file is not a well-formed GIF")
		}
	}
}
