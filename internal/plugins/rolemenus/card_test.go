package rolemenus

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func manyOptions(n int) []Option {
	out := make([]Option, n)
	for i := range out {
		out[i] = opt(fmt.Sprintf("o%d", i+1), fmt.Sprintf("Faction %d", i+1), fmt.Sprint(5000+i))
	}
	return out
}

func TestValidate(t *testing.T) {
	ok := Spec{Title: "t", Style: StyleButtons, Mode: ModeToggle, Options: []Option{opt("o1", "A", "501")}}
	if err := ok.validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*Spec){
		"style":         func(s *Spec) { s.Style = "carousel" },
		"mode":          func(s *Spec) { s.Mode = "two" },
		"title":         func(s *Spec) { s.Title = " " },
		"too many":      func(s *Spec) { s.Options = manyOptions(26) },
		"no roles":      func(s *Spec) { s.Options[0].RoleIDs = nil },
		"big bundle":    func(s *Spec) { s.Options[0].RoleIDs = []string{"1", "2", "3", "4", "5", "6"} },
		"bad role":      func(s *Spec) { s.Options[0].RoleIDs = []string{"abc"} },
		"self require":  func(s *Spec) { s.Options[0].Requires = "501" },
		"long label":    func(s *Spec) { s.Options[0].Label = strings.Repeat("a", 81) },
		"bad emoji":     func(s *Spec) { s.Options[0].Emoji = "smile" },
		"cooldown":      func(s *Spec) { s.CooldownSeconds = 31 * 24 * 3600 },
		"reaction none": func(s *Spec) { s.Style = StyleReactions },
		"twin emoji": func(s *Spec) {
			s.Style = StyleReactions
			s.Options = []Option{{Key: "o1", Label: "A", Emoji: "🦉", RoleIDs: []string{"501"}}, {Key: "o2", Label: "B", Emoji: "🦉", RoleIDs: []string{"502"}}}
		},
		"twin key": func(s *Spec) { s.Options = append(s.Options, opt("o1", "B", "502")) },
	} {
		s := ok
		s.Options = []Option{opt("o1", "A", "501")}
		mutate(&s)
		if err := s.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	big := ok
	big.Style, big.Options = StyleDropdown, manyOptions(100)
	if err := big.validate(); err != nil {
		t.Fatalf("a hundred-option dropdown: %v", err)
	}
}

func TestParseEmoji(t *testing.T) {
	for in, want := range map[string]discord.ComponentEmoji{
		"🦉":                          {Name: "🦉"},
		"<:owl:123456789012345678>":  {Name: "owl", ID: 123456789012345678},
		"<a:owl:123456789012345678>": {Name: "owl", ID: 123456789012345678, Animated: true},
		"1️⃣":                        {Name: "1️⃣"},
	} {
		got, err := parseEmoji(in)
		if err != nil || got != want {
			t.Errorf("%q: %+v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "owl", ":owl:", "<:o:12>", "🦉 🦉"} {
		if _, err := parseEmoji(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	if reactionKey("<:owl:123456789012345678>") != "owl:123456789012345678" || reactionKey("🦉") != "🦉" {
		t.Fatal("reaction keys")
	}
}

func TestPickIDRoundTrips(t *testing.T) {
	id, rest, ok := parsePick(pickID(42, "o7"))
	if !ok || id != 42 || rest != "o7" {
		t.Fatalf("%d %q %v", id, rest, ok)
	}
	for _, bad := range []string{"rolemenus:pick:x:o1", "rolemenus:pick:", "other:pick:1:o1", "rolemenus:pick:-1:o1"} {
		if _, _, ok := parsePick(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
}

// The biggest menu of each style fits in one Discord message, banner and
// all.
func TestTheLargestMenusFit(t *testing.T) {
	for _, s := range []Style{StyleButtons, StyleDropdown, StyleReactions} {
		sp := Spec{Title: "Pick", Body: "text", Style: s, Mode: ModeOne, Requires: []string{"900"}}
		sp.Options = manyOptions(sp.optionLimit())
		for i := range sp.Options {
			sp.Options[i].Emoji = "🦉"
			if s == StyleReactions {
				sp.Options[i].Emoji = fmt.Sprintf("<:e%d:%d>", i, 100000000000000000+i)
			}
		}
		if err := fits(Menu{ID: 1, Spec: sp}); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
}

func TestCardShapes(t *testing.T) {
	m := Menu{ID: 9, Spec: Spec{Title: "Factions", Body: "pick a side", Color: 0x3A7DBA, Style: StyleDropdown, Mode: ModeOne,
		CooldownSeconds: 3 * 24 * 3600, Options: manyOptions(30)}}
	c := card(m, "attachment://banner.png")
	raw, _ := json.Marshal(c)
	got := string(raw)
	for _, want := range []string{`"accent_color":3833274`, `attachment://banner.png`, `rolemenus:pick:9:s0`, `rolemenus:pick:9:s1`, `Pick one (Faction 1 to Faction 25)`, `switching waits 3d`} {
		if !strings.Contains(got, want) {
			t.Errorf("card lacks %s", want)
		}
	}
	m.Style, m.Mode, m.Options = StyleButtons, ModeToggle, manyOptions(6)
	raw, _ = json.Marshal(card(m, ""))
	if strings.Contains(string(raw), "attachment://") || !strings.Contains(string(raw), "rolemenus:pick:9:o6") {
		t.Errorf("buttons card: %s", raw)
	}
	m.Style = StyleReactions
	m.Options[0].Emoji, m.Options[0].Description = "🦉", "night birds"
	raw, _ = json.Marshal(card(m, ""))
	if !strings.Contains(string(raw), "🦉 **Faction 1**: night birds") || strings.Contains(string(raw), "custom_id") {
		t.Errorf("reactions card: %s", raw)
	}
}

func TestParseColor(t *testing.T) {
	if c, err := parseColor("#3a7dba"); err != nil || c != 0x3A7DBA || formatColor(c) != "#3A7DBA" {
		t.Fatalf("%x %v", c, err)
	}
	if c, err := parseColor(""); err != nil || c != 0 || formatColor(0) != "" {
		t.Fatal("blank is no colour")
	}
	for _, bad := range []string{"blue", "#12345", "#1234567"} {
		if _, err := parseColor(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A banner comes back as pixels only: whatever rode along in the file, a
// phone's GPS position among it, does not.
func TestCleanBannerStripsMetadata(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 8, 4))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, img, nil); err != nil {
		t.Fatal(err)
	}
	// An APP1 Exif segment right after SOI, as a camera writes it.
	exif := append([]byte{0xFF, 0xE1, 0x00, 0x16}, []byte("Exif\x00\x00GPS 51.5N 0.1W")...)
	tagged := append(append(append([]byte{}, jpg.Bytes()[:2]...), exif...), jpg.Bytes()[2:]...)
	out, name, err := cleanBanner(tagged)
	if err != nil || name != "banner.jpg" {
		t.Fatalf("%v %s", err, name)
	}
	if bytes.Contains(out, []byte("GPS")) || bytes.Contains(out, []byte("Exif")) {
		t.Fatal("metadata survived")
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatal(err)
	}
	var pngIn bytes.Buffer
	_ = png.Encode(&pngIn, img)
	if _, name, err := cleanBanner(pngIn.Bytes()); err != nil || name != "banner.png" {
		t.Fatalf("png: %v %s", err, name)
	}

	pal := image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White})
	var anim bytes.Buffer
	if err := gif.EncodeAll(&anim, &gif.GIF{Image: []*image.Paletted{pal, pal}, Delay: []int{10, 10}}); err != nil {
		t.Fatal(err)
	}
	out, name, err = cleanBanner(anim.Bytes())
	if err != nil || name != "banner.gif" {
		t.Fatalf("%v %s", err, name)
	}
	if g, err := gif.DecodeAll(bytes.NewReader(out)); err != nil || len(g.Image) != 2 {
		t.Fatal("an animated banner lost its frames")
	}
	if _, _, err := cleanBanner([]byte("not an image")); err == nil {
		t.Fatal("garbage accepted")
	}
	huge := image.NewPaletted(image.Rect(0, 0, 2000, 2000), color.Palette{color.Black})
	anim.Reset()
	_ = gif.Encode(&anim, huge, nil)
	if _, _, err := cleanBanner(anim.Bytes()); err == nil {
		t.Fatal("an oversized GIF canvas accepted")
	}
}

// A GIF of many frames that compress to nothing is refused from its block
// structure, before DecodeAll allocates every frame.
func TestAGIFBombIsRefusedBeforeDecoding(t *testing.T) {
	frame := image.NewPaletted(image.Rect(0, 0, 1024, 1024), color.Palette{color.Black, color.White})
	g := &gif.GIF{}
	for range maxGIFFrames + 1 {
		g.Image, g.Delay = append(g.Image, frame), append(g.Delay, 1)
	}
	var bomb bytes.Buffer
	if err := gif.EncodeAll(&bomb, g); err != nil {
		t.Fatal(err)
	}
	if frames, _, err := gifFrames(bomb.Bytes()); err != nil || frames != maxGIFFrames+1 {
		t.Fatalf("counted %d: %v", frames, err)
	}
	if _, _, err := cleanBanner(bomb.Bytes()); err == nil || !strings.Contains(err.Error(), "too heavy") {
		t.Fatalf("bomb accepted: %v", err)
	}
	if _, _, err := gifFrames(bomb.Bytes()[:bomb.Len()/2]); err == nil {
		t.Fatal("a cut-short GIF passed")
	}
}

