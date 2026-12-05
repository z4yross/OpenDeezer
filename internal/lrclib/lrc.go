package lrclib

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// timeTag is one leading [mm:ss], [mm:ss.xx], [mm:ss.xxx] or [mm:ss:xx] tag.
var timeTag = regexp.MustCompile(`^\[(\d{1,3}):(\d{1,2})(?:[.:](\d{1,3}))?\]`)

// hourTag is a leading [hh:mm:ss.xx] tag (long tracks). The dot tells it from
// [mm:ss:xx], whose third part is a fraction.
var hourTag = regexp.MustCompile(`^\[(\d{1,2}):(\d{1,2}):(\d{1,2})\.(\d{1,3})\]`)

// metaTag is an ID tag such as [ar:Queen] or [offset:+250].
var metaTag = regexp.MustCompile(`^\[([a-zA-Z#]+):(.*)\]\s*$`)

// wordTag is an enhanced-LRC word timestamp (<mm:ss.xx>), dropped from text.
var wordTag = regexp.MustCompile(`<\d{1,3}:\d{1,2}(?:[.:]\d{1,3})?>`)

// ParseLRC reads LRC text into time-sorted lines. A line may carry several
// timestamps (a repeated chorus); each yields its own line. ID tags are
// skipped, except [offset:ms], which shifts every line (a positive offset
// makes the lyrics appear sooner, as the LRC format defines it). A timestamp
// with no text is kept as an empty line: it marks an instrumental stretch,
// the same way Deezer's synced lyrics do. Lines without a timestamp are
// ignored.
func ParseLRC(src string) []deezer.LyricLine {
	var out []deezer.LyricLine
	var offset int64
	for _, raw := range strings.Split(src, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" {
			continue
		}
		var times []int64
		for {
			if m := hourTag.FindStringSubmatch(line); m != nil {
				h, _ := strconv.ParseInt(m[1], 10, 64)
				times = append(times, h*3_600_000+tagMS(m[2], m[3], m[4]))
				line = strings.TrimLeft(line[len(m[0]):], " \t")
				continue
			}
			m := timeTag.FindStringSubmatch(line)
			if m == nil {
				break
			}
			times = append(times, tagMS(m[1], m[2], m[3]))
			line = strings.TrimLeft(line[len(m[0]):], " \t")
		}
		if len(times) == 0 {
			if m := metaTag.FindStringSubmatch(line); m != nil && strings.EqualFold(m[1], "offset") {
				if v, err := strconv.ParseInt(strings.TrimSpace(m[2]), 10, 64); err == nil {
					offset = v
				}
			}
			continue
		}
		text := strings.TrimSpace(wordTag.ReplaceAllString(line, ""))
		for _, t := range times {
			out = append(out, deezer.LyricLine{TimeMS: t, Text: text})
		}
	}
	for i := range out {
		out[i].TimeMS = max(0, out[i].TimeMS-offset)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].TimeMS < out[j].TimeMS })
	return out
}

// tagMS converts the parts of a time tag to milliseconds. The fraction is
// read as a decimal: "5" is 500 ms, "05" 50 ms, "005" 5 ms.
func tagMS(min, sec, frac string) int64 {
	m, _ := strconv.ParseInt(min, 10, 64)
	s, _ := strconv.ParseInt(sec, 10, 64)
	ms := (m*60 + s) * 1000
	if frac != "" {
		f, _ := strconv.ParseInt(frac, 10, 64)
		for i := len(frac); i < 3; i++ {
			f *= 10
		}
		ms += f
	}
	return ms
}

// plainOf joins synced lines into plain text (for when LRCLIB has synced
// lyrics but no plain ones).
func plainOf(lines []deezer.LyricLine) string {
	texts := make([]string, len(lines))
	for i, l := range lines {
		texts[i] = l.Text
	}
	return strings.Join(texts, "\n")
}
