package roles

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomonobold"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// The rezippening countdown: an animated gif that ticks once a second.
//
// A gif cannot know when it is watched, so this one is anchored to the
// instant it was rendered: frame n shows the time left n seconds after
// that, with an exact one-second delay between frames, and it plays once
// rather than looping back to a time that has passed. countdownFrames of
// it are drawn; the Discord timestamp posted beside it is what stays right
// after that. The bag's zipper closes as the week runs out.
//
// Each frame after the first is only the rectangle that changed since the
// one before (usually one or two digits), which keeps ten minutes of
// animation to a small file.

const (
	countdownFile   = "rezippening.gif"
	countdownFrames = 600
	cdW, cdH        = 480, 270
)

var cdPalette = color.Palette{
	color.RGBA{0x14, 0x16, 0x1f, 0xff}, // 0 background
	color.RGBA{0x1e, 0x22, 0x30, 0xff}, // 1 panel
	color.RGBA{0x3a, 0x40, 0x52, 0xff}, // 2 frame
	color.RGBA{0x9f, 0xd3, 0xe6, 0xff}, // 3 bag
	color.RGBA{0x6f, 0xa9, 0xc2, 0xff}, // 4 bag edge
	color.RGBA{0xd4, 0xee, 0xf6, 0xff}, // 5 bag shine
	color.RGBA{0x3b, 0x6f, 0xd4, 0xff}, // 6 zipper blue
	color.RGBA{0xf2, 0xc9, 0x4c, 0xff}, // 7 zipper yellow
	color.RGBA{0x5f, 0xb3, 0x5a, 0xff}, // 8 zipped green
	color.RGBA{0xf4, 0xf4, 0xf4, 0xff}, // 9 white
	color.RGBA{0x8a, 0x90, 0xa6, 0xff}, // 10 dim
	color.RGBA{0xff, 0x6b, 0x9a, 0xff}, // 11 accent
	color.RGBA{0x2c, 0x2f, 0x3a, 0xff}, // 12 slider
	// Anti-aliasing steps from the panel towards white and towards dim.
	color.RGBA{0x5a, 0x5d, 0x68, 0xff},
	color.RGBA{0x95, 0x98, 0xa0, 0xff},
	color.RGBA{0xc8, 0xca, 0xcf, 0xff},
	color.RGBA{0x40, 0x45, 0x56, 0xff},
	color.RGBA{0x62, 0x68, 0x7c, 0xff},
	// And towards the accent, for the seconds.
	color.RGBA{0x56, 0x34, 0x4b, 0xff},
	color.RGBA{0x8e, 0x46, 0x65, 0xff},
	color.RGBA{0xc7, 0x59, 0x80, 0xff},
}

func cdColor(i int) *image.Uniform { return image.NewUniform(cdPalette[i]) }

type cdFaces struct{ title, digits, small font.Face }

var (
	cdMu        sync.Mutex
	cdFacesOnce sync.Once
	cdFacesVal  cdFaces
	cdFacesErr  error
)

func countdownFaces() (cdFaces, error) {
	cdFacesOnce.Do(func() {
		load := func(ttf []byte, size float64) font.Face {
			if cdFacesErr != nil {
				return nil
			}
			f, err := opentype.Parse(ttf)
			if err != nil {
				cdFacesErr = err
				return nil
			}
			face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
			if err != nil {
				cdFacesErr = err
			}
			return face
		}
		cdFacesVal = cdFaces{title: load(gobold.TTF, 16), digits: load(gomonobold.TTF, 40), small: load(goregular.TTF, 13)}
	})
	return cdFacesVal, cdFacesErr
}

// countdownText is what is left, always with days so the width never
// changes: "6d 23:59:59".
func countdownText(left time.Duration) string {
	if left < 0 {
		left = 0
	}
	s := int64(left / time.Second)
	return fmt.Sprintf("%dd %02d:%02d:%02d", s/86400, s/3600%24, s/60%60, s%60)
}

// drawCountdown paints the whole card for left time remaining.
func drawCountdown(dst *image.RGBA, f cdFaces, left time.Duration) {
	fill := func(r image.Rectangle, c int) { draw.Draw(dst, r, cdColor(c), image.Point{}, draw.Src) }
	text := func(face font.Face, c, x, y int, s string) {
		d := font.Drawer{Dst: dst, Src: cdColor(c), Face: face, Dot: fixed.P(x, y)}
		d.DrawString(s)
	}
	fill(dst.Rect, 0)
	fill(image.Rect(6, 6, cdW-6, cdH-6), 2)
	fill(image.Rect(10, 10, cdW-10, cdH-10), 1)

	week := 7 * 24 * time.Hour
	done := 1 - float64(max(left, 0))/float64(week)
	done = min(max(done, 0), 1)

	// The bag.
	bag := image.Rect(32, 64, 172, 226)
	fill(bag, 4)
	fill(bag.Inset(3), 3)
	fill(image.Rect(bag.Min.X+12, bag.Min.Y+34, bag.Min.X+20, bag.Max.Y-14), 5)
	fill(image.Rect(bag.Min.X+26, bag.Min.Y+34, bag.Min.X+30, bag.Min.Y+70), 5)
	// The write-on label every bag has.
	label := image.Rect(bag.Min.X+40, bag.Min.Y+96, bag.Max.X-14, bag.Max.Y-16)
	fill(label, 9)
	text(f.small, 12, label.Min.X+8, label.Min.Y+17, "contents:")
	for y := label.Min.Y + 27; y < label.Max.Y-4; y += 10 {
		fill(image.Rect(label.Min.X+8, y, label.Max.X-8, y+1), 10)
	}
	// The zipper: closed (interlocked) left of the slider, two open
	// tracks right of it.
	zy := bag.Min.Y + 10
	zl, zr := bag.Min.X+6, bag.Max.X-6
	slider := zl + int(done*float64(zr-zl))
	for x := zl; x < zr; x += 6 {
		end := min(x+6, zr)
		if x < slider {
			c := 6
			if (x-zl)/6%2 == 1 {
				c = 7
			}
			fill(image.Rect(x, zy, end, zy+8), c)
			fill(image.Rect(x+1, zy+3, end-1, zy+5), 8)
			continue
		}
		fill(image.Rect(x, zy-2, end, zy+1), 6)
		fill(image.Rect(x, zy+7, end, zy+10), 7)
	}
	fill(image.Rect(slider-5, zy-5, slider+5, zy+13), 12)
	fill(image.Rect(slider-2, zy+13, slider+2, zy+21), 12)

	// The words.
	text(f.title, 9, 196, 92, "NEXT REZIPPENING")
	// The seconds in the accent, so the tick is what the eye catches.
	digits := countdownText(left)
	head := digits[:len(digits)-2]
	text(f.digits, 9, 194, 146, head)
	text(f.digits, 11, 194+font.MeasureString(f.digits, head).Ceil(), 146, digits[len(head):])
	text(f.small, 10, 196, 172, "every monday, 05:30 utc")
	bar := image.Rect(196, 196, cdW-28, 208)
	fill(bar, 2)
	fill(image.Rect(bar.Min.X, bar.Min.Y, bar.Min.X+int(done*float64(bar.Dx())), bar.Max.Y), 11)
	text(f.small, 10, 196, 228, "the week so far")
}

// renderCountdown is the gif for a rezippening at next, as seen from now.
// The faces keep glyph caches that are not safe to share, so one render
// at a time.
func renderCountdown(now, next time.Time) ([]byte, error) {
	cdMu.Lock()
	defer cdMu.Unlock()
	f, err := countdownFaces()
	if err != nil {
		return nil, err
	}
	bounds := image.Rect(0, 0, cdW, cdH)
	cur, prev := image.NewRGBA(bounds), image.NewRGBA(bounds)
	q := newQuantizer()
	left := next.Sub(now).Truncate(time.Second)
	frames := min(countdownFrames, int(max(left, 0)/time.Second)+1)
	out := &gif.GIF{LoopCount: -1, Config: image.Config{ColorModel: cdPalette, Width: cdW, Height: cdH}}
	for n := range frames {
		drawCountdown(cur, f, left-time.Duration(n)*time.Second)
		r := bounds
		if n > 0 {
			r = changed(prev, cur)
			if r.Empty() {
				r = image.Rect(0, 0, 1, 1)
			}
		}
		out.Image = append(out.Image, q.paletted(cur, r))
		out.Delay = append(out.Delay, 100)
		out.Disposal = append(out.Disposal, gif.DisposalNone)
		cur, prev = prev, cur
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, out); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// changed is the smallest rectangle holding every pixel that differs
// between a and b.
func changed(a, b *image.RGBA) image.Rectangle {
	r := image.Rectangle{}
	w := a.Rect.Dx() * 4
	for y := range a.Rect.Dy() {
		ra, rb := a.Pix[y*a.Stride:y*a.Stride+w], b.Pix[y*b.Stride:y*b.Stride+w]
		if bytes.Equal(ra, rb) {
			continue
		}
		x0, x1 := 0, w
		for x0 < w && ra[x0] == rb[x0] {
			x0++
		}
		for x1 > x0 && ra[x1-1] == rb[x1-1] {
			x1--
		}
		r = r.Union(image.Rect(x0/4, y, (x1+3)/4, y+1))
	}
	return r
}

// quantizer maps the few colours a frame holds to the palette, each
// distinct colour looked up once.
type quantizer struct{ seen map[uint32]uint8 }

func newQuantizer() *quantizer { return &quantizer{seen: make(map[uint32]uint8)} }

func (q *quantizer) paletted(src *image.RGBA, r image.Rectangle) *image.Paletted {
	out := image.NewPaletted(r, cdPalette)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			i := src.PixOffset(x, y)
			p := src.Pix[i : i+4 : i+4]
			key := uint32(p[0])<<16 | uint32(p[1])<<8 | uint32(p[2])
			idx, ok := q.seen[key]
			if !ok {
				idx = uint8(cdPalette.Index(color.RGBA{p[0], p[1], p[2], 0xff}))
				q.seen[key] = idx
			}
			out.Pix[out.PixOffset(x, y)] = idx
		}
	}
	return out
}
