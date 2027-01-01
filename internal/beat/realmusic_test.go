package beat

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hajimehoshi/go-mp3"
)

// Real-music measurement. It is not part of the normal test run: it needs
// the network and is only a measurement, so it is skipped unless
// BEAT_REALMUSIC=1 is set.
//
//	BEAT_REALMUSIC=1 go test ./internal/beat -run TestRealMusic -v
//
// The recordings are by Kevin MacLeod (incompetech.com), licensed under
// Creative Commons: By Attribution 4.0 (http://creativecommons.org/licenses/by/4.0/).
// Nothing is stored in the repository: the test downloads the first 4 MB of
// each file into a cache directory (BEAT_REALMUSIC_CACHE, default under the
// OS temp dir) and analyses seconds 15-60.
//
// The expected tempo is the composer's own label from the site's catalogue
// (pieces.json). Neither sample was hand-picked. Take the catalogue entries
// that have a BPM and an ISRC, sorted by ISRC: tuningSample is every 50th
// starting at the first, heldOutSample every 50th starting at the 26th. Both
// therefore contain orchestral and free-time pieces as well as music with
// drums.
//
// The confidence thresholds in beat.go were chosen while looking at
// tuningSample, so its numbers flatter the analysis. heldOutSample was
// analysed only after the thresholds were frozen; it is the honest figure.
type realTrack struct {
	isrc  string
	bpm   float64
	title string
	file  string
}

var tuningSample = []realTrack{
	{"USUAN1100001", 117, "C-Funk", "C-Funk.mp3"},
	{"USUAN1100091", 90, "Royal Banana", "Royal%20Banana.mp3"},
	{"USUAN1100178", 100, "Lasting Hope", "Lasting%20Hope.mp3"},
	{"USUAN1100250", 60, "Duet Musette", "Duet%20Musette.mp3"},
	{"USUAN1100319", 116, "Avant Jazz", "Avant%20Jazz.mp3"},
	{"USUAN1100392", 130, "Klockworx", "Klockworx.mp3"},
	{"USUAN1100474", 101, "Funkorama", "Funkorama.mp3"},
	{"USUAN1100531", 99, "Frost Waltz (Alternate)", "Frost%20Waltz%20%28Alternate%29.mp3"},
	{"USUAN1100597", 68, "Night of the Owl", "Night%20of%20the%20Owl.mp3"},
	{"USUAN1100657", 77, "Final Count", "Final%20Count.mp3"},
	{"USUAN1100720", 95, "Thatched Villagers", "Thatched%20Villagers.mp3"},
	{"USUAN1100777", 56, "Relent", "Relent.mp3"},
	{"USUAN1100831", 93, "Arcane", "Arcane.mp3"},
	{"USUAN1100886", 120, "Deep Haze", "Deep%20Haze.mp3"},
	{"USUAN1200064", 89, "Video Dungeon Crawl", "Video%20Dungeon%20Crawl.mp3"},
	{"USUAN1300009", 65, "Plaint", "Plaint.mp3"},
	{"USUAN1400027", 50, "Reign Supreme", "Reign%20Supreme.mp3"},
	{"USUAN1500023", 114, "Level Up", "Level%20Up.mp3"},
	{"USUAN1500074", 100, "Fretless", "Fretless.mp3"},
	{"USUAN1600046", 74, "Airship Serenity", "Airship%20Serenity.mp3"},
	{"USUAN1700031", 102, "Sunday Dub", "Sunday%20Dub.mp3"},
	{"USUAN1800000", 180, "Captain Scurvy", "Captain%20Scurvy.mp3"},
	{"USUAN1900028", 73, "Holiday Weasel", "Holiday%20Weasel.mp3"},
	{"USUAN2100006", 135, "Ancient Mystery Waltz (Vivace)", "Ancient%20Mystery%20Waltz%20Vivace.mp3"},
}

var heldOutSample = []realTrack{
	{"USUAN1100051", 57, "Thaxted (Holst)", "Thaxted.mp3"},
	{"USUAN1100126", 107, "Olde Timey", "Olde%20Timey.mp3"},
	{"USUAN1100211", 105, "Hand Trolley", "Hand%20Trolley.mp3"},
	{"USUAN1100287", 65, "Comfortable Mystery", "Comfortable%20Mystery.mp3"},
	{"USUAN1100357", 98, "Folk Round", "Folk%20Round.mp3"},
	{"USUAN1100436", 114, "Expeditionary", "Expeditionary.mp3"},
	{"USUAN1100502", 128, "The Second Coming Instrumental", "The%20Second%20Coming%20-%20Instrumental.mp3"},
	{"USUAN1100566", 64, "Blue Paint", "Blue%20Paint.mp3"},
	{"USUAN1100626", 68, "Clear Air", "Clear%20Air.mp3"},
	{"USUAN1100690", 68, "Stealth Groover", "Stealth%20Groover.mp3"},
	{"USUAN1100746", 120, "In The West", "In%20The%20West.mp3"},
	{"USUAN1100803", 126, "Motivator", "Motivator.mp3"},
	{"USUAN1100857", 52, "Pensif", "Pensif.mp3"},
	{"USUAN1200021", 87, "Junkyard Tribe", "Junkyard%20Tribe.mp3"},
	{"USUAN1200092", 104, "Americana", "Americana.mp3"},
	{"USUAN1300046", 70, "Dream Culture", "Dream%20Culture.mp3"},
	{"USUAN1400054", 102, "Life of Riley", "Life%20of%20Riley.mp3"},
	{"USUAN1500048", 50, "Ossuary 6 - Air", "Ossuary%206%20-%20Air.mp3"},
	{"USUAN1600016", 128, "Rynos Theme", "Rynos%20Theme.mp3"},
	{"USUAN1700005", 75, "Mystery Bazaar", "Mystery%20Bazaar.mp3"},
	{"USUAN1700063", 105, "Balloon Game", "Balloon%20Game.mp3"},
	{"USUAN1900001", 100, "Glitter Blast", "Glitter%20Blast.mp3"},
	{"USUAN2000004", 100, "Island Meet and Greet", "Island%20Meet%20and%20Greet.mp3"},
	{"USUAN2200001", 116, "Journey To Ascend", "Journey%20To%20Ascend.mp3"},
}

const realMusicBase = "https://incompetech.com/music/royalty-free/mp3-royaltyfree/"

// fetchHead returns the first 4 MB of a track, from the cache if present.
func fetchHead(dir, isrc, file string) ([]byte, error) {
	path := filepath.Join(dir, isrc+".mp3")
	if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
		return b, nil
	}
	req, err := http.NewRequest(http.MethodGet, realMusicBase+file, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", "bytes=0-4194303")
	req.Header.Set("User-Agent", "beat-accuracy-test")
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return nil, fmt.Errorf("http %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return nil, err
	}
	return b, nil
}

// decodeMP3 decodes as much of a (possibly truncated) MP3 as it can into
// interleaved stereo s16.
func decodeMP3(b []byte) ([]int16, int, error) {
	dec, err := mp3.NewDecoder(bytes.NewReader(b))
	if err != nil {
		return nil, 0, err
	}
	raw, _ := io.ReadAll(dec) // a truncated last frame is expected
	pcm := make([]int16, len(raw)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
	}
	return pcm, dec.SampleRate(), nil
}

// tempoRelation classifies got against want: "exact" within tol, or the
// simple ratio it is off by, or "miss".
func tempoRelation(got, want, tol float64) string {
	for _, r := range []struct {
		name string
		mult float64
	}{{"exact", 1}, {"x2", 2}, {"x1/2", 0.5}, {"x3", 3}, {"x1/3", 1.0 / 3}, {"x3/2", 1.5}, {"x2/3", 2.0 / 3}} {
		if math.Abs(got/(want*r.mult)-1) <= tol {
			return r.name
		}
	}
	return "miss"
}

func TestRealMusic(t *testing.T) {
	if os.Getenv("BEAT_REALMUSIC") != "1" {
		t.Skip("set BEAT_REALMUSIC=1 to download CC-BY recordings and measure real-music accuracy")
	}
	dir := os.Getenv("BEAT_REALMUSIC_CACHE")
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "opendeezer-beat-realmusic")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Run("tuning", func(t *testing.T) { measureRealMusic(t, dir, tuningSample) })
	t.Run("heldout", func(t *testing.T) { measureRealMusic(t, dir, heldOutSample) })
}

func measureRealMusic(t *testing.T, dir string, tracks []realTrack) {
	// Labels are whole numbers, so allow 2 % instead of the 1 % used on
	// synthetic signals.
	const tol = 0.02
	var sb strings.Builder
	fmt.Fprintf(&sb, "\n| %-32s | %5s | %7s | %6s | %-5s | %4s | %-9s | %4s %4s %4s %4s |\n", "track", "label", "got", "err%", "rel", "conf", "edges", "sal", "std", "agr", "tgt")
	var n, exact, octave, conf, confExact, confOctave, headOK, tailOK int
	for _, tr := range tracks {
		b, err := fetchHead(dir, tr.isrc, tr.file)
		if err != nil {
			t.Logf("%s: fetch failed: %v", tr.title, err)
			continue
		}
		pcm, rate, err := decodeMP3(b)
		if err != nil {
			t.Logf("%s: decode failed: %v", tr.title, err)
			continue
		}
		lo, hi := 15*rate*2, 60*rate*2
		if hi > len(pcm) {
			hi = len(pcm)
		}
		if lo >= hi {
			t.Logf("%s: only %.1f s decoded", tr.title, float64(len(pcm))/2/float64(rate))
			continue
		}
		a := AnalyzeInt16(pcm[lo:hi], 2, rate, 0)
		rel := "none"
		if a.BPM > 0 {
			rel = tempoRelation(a.BPM, tr.bpm, tol)
		}
		n++
		isExact := rel == "exact"
		isOctave := isExact || rel == "x2" || rel == "x1/2"
		if isExact {
			exact++
		}
		if isOctave {
			octave++
		}
		if a.Reliable() {
			conf++
			if isExact {
				confExact++
			}
			if isOctave {
				confOctave++
			}
		}
		edges := "-"
		if a.Reliable() {
			edges = ""
			if a.ReliableAt(EdgeHead) {
				edges += "head "
				headOK++
			}
			if a.ReliableAt(EdgeTail) {
				edges += "tail"
				tailOK++
			}
			if edges == "" {
				edges = "none"
			}
		}
		fmt.Fprintf(&sb, "| %-32s | %5.0f | %7.2f | %+6.1f | %-5s | %.2f | %-9s | %.2f %.2f %.2f %.2f |\n",
			tr.title, tr.bpm, a.BPM, (a.BPM/tr.bpm-1)*100, rel, a.Confidence, edges, a.Salience, a.Steadiness, a.Agreement, a.Tightness)
	}
	t.Log(sb.String())
	t.Logf("tracks analysed: %d", n)
	t.Logf("all tracks:      exact %d/%d, exact or octave %d/%d", exact, n, octave, n)
	t.Logf("confidence>=%.1f: %d tracks, exact %d, exact or octave %d", ReliableConfidence, conf, confExact, confOctave)
	t.Logf("of those %d: reliable at the segment start %d, at the segment end %d", conf, headOK, tailOK)
	if n == 0 {
		t.Fatal("no track could be fetched")
	}
}
