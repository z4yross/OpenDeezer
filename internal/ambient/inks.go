// Package ambient picks the colours of the playing cover for the ambient
// lights: the same three "inks" the web UI tints its background with, worked
// out in the engine so they are known without a window open.
//
// PickInks is a port of pickInks in gui/web/src/cover/inks.ts, step for step,
// so the same pixels give the same inks in both. testdata/parity.json holds
// pixels and the answers of the TypeScript version; keep the two in step.
package ambient

import (
	"fmt"
	"math"
	"sort"
	"unicode/utf16"
)

// Inks are three colours as "#rrggbb", the most present and most saturated
// first.
type Inks [3]string

// IdleInks are the colours while nothing is playing (IDLE_INKS in the UI).
var IdleInks = Inks{"#3d39e0", "#ff5a36", "#ffb347"}

// FallbackPalettes stand in when a cover cannot be read (FALLBACK_PALETTES).
var FallbackPalettes = []Inks{
	{"#ff5a36", "#ffb347", "#3d39e0"},
	{"#2bb3a3", "#f3ead6", "#1f7f9c"},
	{"#ff6b2c", "#f3ead6", "#5b57e8"},
	{"#f6a5c6", "#1c8f6c", "#ffe9f2"},
	{"#2f6fde", "#ffffff", "#e23d3d"},
	{"#f2c230", "#e9e2cf", "#9a7a14"},
	{"#12b89a", "#f3ead6", "#0e8c76"},
	{"#3d39e0", "#f3ead6", "#ffb347"},
	{"#c83e5a", "#ffe27a", "#7a2a78"},
}

// FallbackInks gives the same key the same palette (fallbackInks): FNV-1a
// over the UTF-16 code units of key, like charCodeAt.
func FallbackInks(key string) Inks {
	hash := uint32(2166136261)
	for _, unit := range utf16.Encode([]rune(key)) {
		hash ^= uint32(unit)
		hash *= 16777619
	}
	return FallbackPalettes[hash%uint32(len(FallbackPalettes))]
}

type hsl struct{ h, s, l float64 }

// jsMod is JavaScript's % on numbers (the sign of the dividend).
func jsMod(a, b float64) float64 { return math.Mod(a, b) }

// jsRound is Math.round: halves go towards +Inf.
func jsRound(v float64) float64 { return math.Floor(v + 0.5) }

func toHSL(r, g, b float64) hsl {
	rn, gn, bn := r/255, g/255, b/255
	maxV := math.Max(rn, math.Max(gn, bn))
	minV := math.Min(rn, math.Min(gn, bn))
	l := (maxV + minV) / 2
	d := maxV - minV
	if d == 0 {
		return hsl{0, 0, l}
	}
	s := d / (1 - math.Abs(2*l-1))
	var h float64
	switch maxV {
	case rn:
		h = jsMod((gn-bn)/d, 6)
	case gn:
		h = (bn-rn)/d + 2
	default:
		h = (rn-gn)/d + 4
	}
	return hsl{jsMod(h*60+360, 360), math.Min(1, s), l}
}

func hslToHex(c hsl) string {
	chroma := (1 - math.Abs(2*c.l-1)) * c.s
	x := chroma * (1 - math.Abs(jsMod(c.h/60, 2)-1))
	m := c.l - chroma/2
	var r, g, b float64
	switch {
	case c.h < 60:
		r, g, b = chroma, x, 0
	case c.h < 120:
		r, g, b = x, chroma, 0
	case c.h < 180:
		r, g, b = 0, chroma, x
	case c.h < 240:
		r, g, b = 0, x, chroma
	case c.h < 300:
		r, g, b = x, 0, chroma
	default:
		r, g, b = chroma, 0, x
	}
	return toHex((r+m)*255, (g+m)*255, (b+m)*255)
}

func toHex(r, g, b float64) string {
	part := func(v float64) int { return int(math.Min(255, math.Max(0, jsRound(v)))) }
	return fmt.Sprintf("#%02x%02x%02x", part(r), part(g), part(b))
}

const (
	hueSteps  = 24
	chromaMin = 0.18
)

// binKey: hue bins for colours, lightness bins for greys.
func binKey(c hsl) int {
	if c.s < chromaMin || c.l < 0.06 || c.l > 0.96 {
		return 1000 + int(math.Min(4, math.Floor(c.l*5)))
	}
	hue := int(math.Floor(c.h/360*hueSteps)) % hueSteps
	light := 2
	if c.l < 0.35 {
		light = 0
	} else if c.l < 0.65 {
		light = 1
	}
	return hue*3 + light
}

func hueGap(a, b float64) float64 {
	d := jsMod(math.Abs(a-b), 360)
	if d > 180 {
		return 360 - d
	}
	return d
}

type candidate struct {
	hsl
	key       int
	share     float64
	score     float64
	hex       string
	chromatic bool
}

func distinct(a, b *candidate, hueMin, lightMin float64) bool {
	if a.chromatic != b.chromatic {
		return math.Abs(a.l-b.l) >= lightMin/2 || a.chromatic || b.chromatic
	}
	if !a.chromatic {
		return math.Abs(a.l-b.l) >= lightMin
	}
	return hueGap(a.h, b.h) >= hueMin || math.Abs(a.l-b.l) >= lightMin
}

type bin struct {
	key     int
	count   int
	r, g, b float64
}

// PickInks returns three distinct colours of RGBA pixels (any count; a 32 x 32
// downscale is plenty), or ok false when no pixel is opaque enough to count.
func PickInks(pixels []byte) (inks Inks, ok bool) {
	bins := map[int]*bin{}
	total := 0
	for i := 0; i+3 < len(pixels); i += 4 {
		if pixels[i+3] < 128 {
			continue
		}
		r, g, b := float64(pixels[i]), float64(pixels[i+1]), float64(pixels[i+2])
		key := binKey(toHSL(r, g, b))
		bn := bins[key]
		if bn == nil {
			bn = &bin{key: key}
			bins[key] = bn
		}
		bn.count++
		bn.r += r
		bn.g += g
		bn.b += b
		total++
	}
	if total == 0 {
		return Inks{}, false
	}

	candidates := make([]*candidate, 0, len(bins))
	for _, bn := range bins {
		r, g, b := bn.r/float64(bn.count), bn.g/float64(bn.count), bn.b/float64(bn.count)
		c := toHSL(r, g, b)
		share := float64(bn.count) / float64(total)
		chromatic := bn.key < 1000
		weight := 0.12
		if chromatic {
			weight = 0.4 + c.s
		}
		dark := 1.0
		if c.l < 0.12 {
			dark = 0.01
		}
		candidates = append(candidates, &candidate{
			hsl: c, key: bn.key, share: share, score: share * weight * dark,
			hex: toHex(r, g, b), chromatic: chromatic,
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.score != b.score {
			return a.score > b.score
		}
		return a.key < b.key
	})

	var picked []*candidate
	passes := [][3]float64{{0.02, 45, 0.3}, {0.01, 25, 0.2}, {0, 15, 0.12}}
	for _, pass := range passes {
		minShare, hueMin, lightMin := pass[0], pass[1], pass[2]
		for _, c := range candidates {
			if len(picked) == 3 {
				break
			}
			if c.share < minShare || contains(picked, c) {
				continue
			}
			all := true
			for _, p := range picked {
				if !distinct(p, c, hueMin, lightMin) {
					all = false
					break
				}
			}
			if all {
				picked = append(picked, c)
			}
		}
	}

	out := make([]string, 0, 3)
	for _, p := range picked {
		out = append(out, p.hex)
	}
	// A cover of one flat colour: fill up with lighter and darker cuts of it.
	base := picked[0]
	cuts := []float64{math.Min(0.9, base.l+0.28), math.Max(0.32, base.l-0.22), math.Min(0.95, base.l+0.45)}
	for _, l := range cuts {
		if len(out) == 3 {
			break
		}
		hex := hslToHex(hsl{base.h, base.s, l})
		if !containsString(out, hex) {
			out = append(out, hex)
		}
	}
	for len(out) < 3 {
		out = append(out, out[len(out)-1])
	}
	return Inks{out[0], out[1], out[2]}, true
}

func contains(list []*candidate, c *candidate) bool {
	for _, p := range list {
		if p == c {
			return true
		}
	}
	return false
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
