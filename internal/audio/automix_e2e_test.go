package audio_test

// End to end, with real audio data and no device: two synthesized click
// tracks are encoded as FLAC, played through real sources (stream buffer,
// FLAC decoder, rate stage, ring) and the player's callback, analysed with
// the offline segment decoder and internal/beat, and blended by the plan
// internal/automix places. The checks are on the PCM the callback produced.
//
// What this does not cover: MP3 streams, the network, a real output device,
// real music, and how any of it sounds.

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/audio"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/automix"
)

const e2eRate = 44100

// clickPCM renders secs seconds of clicks at bpm on one channel (0 left,
// 1 right), the first centered on frame phase, and returns the PCM and the
// click centres.
func clickPCM(secs, bpm float64, phase, ch int) (pcm []int16, at []int) {
	const half = 24
	frames := int(secs * e2eRate)
	period := 60 * e2eRate / bpm
	pcm = make([]int16, frames*2)
	for k := 0; ; k++ {
		c := phase + int(math.Round(float64(k)*period))
		if c+half >= frames {
			break
		}
		at = append(at, c)
		for i := -half; i <= half; i++ {
			if f := c + i; f >= 0 {
				w := 0.5 * (1 + math.Cos(math.Pi*float64(i)/half))
				pcm[2*f+ch] = int16(20000 * w)
			}
		}
	}
	return pcm, at
}

func noisePCM(secs float64) []int16 {
	r := rand.New(rand.NewSource(7))
	pcm := make([]int16, int(secs*e2eRate)*2)
	for i := range pcm {
		pcm[i] = int16(r.Intn(16000) - 8000)
	}
	return pcm
}

// peakAt returns the frame of the largest magnitude on channel ch within
// ±win of center, and that magnitude.
func peakAt(out []byte, ch, center, win int) (at, mag int) {
	at, mag = -1, -1
	for f := center - win; f <= center+win; f++ {
		i := (2*f + ch) * 2
		if f < 0 || i+1 >= len(out) {
			continue
		}
		v := int(int16(uint16(out[i]) | uint16(out[i+1])<<8))
		if v < 0 {
			v = -v
		}
		if v > mag {
			at, mag = f, v
		}
	}
	return at, mag
}

// offGrid is the signed distance, in frames, from pos to the nearest point
// of the grid phase + k*period.
func offGrid(pos int64, phase, period float64) float64 {
	return math.Remainder(float64(pos)-phase, period)
}

type endState struct {
	State      audio.State
	DurationMS int64
	HasPair    bool
	Pending    bool
	Finishes   int32
	LastError  string
}

func stateOf(p *audio.Player, finishes *atomic.Int32) endState {
	_, pair := p.TransitionPair()
	return endState{p.State(), p.DurationMS(), pair, p.TransitionPending(), finishes.Load(), p.LastError()}
}

func waitFinishes(t *testing.T, finishes *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for finishes.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("onFinish fired %d times, want %d", finishes.Load(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

const (
	e2eSecs                = 64.0
	e2eBPMA, e2eBPMB       = 120.0, 126.0
	e2ePhaseA, e2ePhaseB   = 11025, 17640
	e2ePeriodA, e2ePeriodB = 22050, 21000
	e2eTolerance           = e2eRate / 100 // 10 ms
)

// TestAutomixEndToEndClickTracks: a 120 BPM click track on the left channel
// into a 126 BPM one on the right, as FLAC streams.
func TestAutomixEndToEndClickTracks(t *testing.T) {
	pcmA, _ := clickPCM(e2eSecs, e2eBPMA, e2ePhaseA, 0)
	pcmB, _ := clickPCM(e2eSecs, e2eBPMB, e2ePhaseB, 1)
	runClickTransition(t, "FLAC", audio.EncodeFLACForTest(pcmA), audio.EncodeFLACForTest(pcmB), 1)
}

// TestAutomixEndToEndMP3 is the same through a real lossy codec: the click
// tracks are encoded with ffmpeg/libmp3lame (CBR 320 and VBR), so the tail is
// found by the MP3 frame walk and the decoded audio carries the encoder's
// delay and pre-echo. It needs ffmpeg and is opt-in:
//
//	AUTOMIX_E2E_FFMPEG=1 go test ./internal/audio -run TestAutomixEndToEndMP3 -v
func TestAutomixEndToEndMP3(t *testing.T) {
	if os.Getenv("AUTOMIX_E2E_FFMPEG") == "" {
		t.Skip("set AUTOMIX_E2E_FFMPEG=1 (needs ffmpeg with libmp3lame)")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found")
	}
	pcmA, _ := clickPCM(e2eSecs, e2eBPMA, e2ePhaseA, 0)
	pcmB, _ := clickPCM(e2eSecs, e2eBPMB, e2ePhaseB, 1)
	for name, args := range map[string][]string{
		"cbr320": {"-b:a", "320k"},
		"vbr":    {"-q:a", "4"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			encode := func(base string, pcm []int16) []byte {
				raw := make([]byte, len(pcm)*2)
				for i, v := range pcm {
					raw[2*i], raw[2*i+1] = byte(v), byte(uint16(v)>>8)
				}
				in, out := filepath.Join(dir, base+".pcm"), filepath.Join(dir, base+".mp3")
				if err := os.WriteFile(in, raw, 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command(ffmpeg, append(append([]string{"-v", "error", "-y",
					"-f", "s16le", "-ar", "44100", "-ac", "2", "-i", in, "-c:a", "libmp3lame"}, args...), out)...)
				if msg, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("ffmpeg: %v\n%s", err, msg)
				}
				data, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			runClickTransition(t, "MP3_320", encode("a", pcmA), encode("b", pcmB), 3)
		})
	}
}

// firstClick plays the start of one stream alone and returns the frame of
// its first click on channel ch: where the decoder puts the click that the
// source has at frame phase (a lossy codec delays it).
func firstClick(t *testing.T, format string, stream []byte, ch, phase int) int {
	t.Helper()
	p := audio.NewStreamPlayerForTest(t, format, int64(e2eSecs*1000), stream)
	out := p.PullForTest(t, phase+e2eRate/4)
	at, mag := peakAt(out, ch, phase+4000, 8000)
	if mag < 5000 {
		t.Fatalf("first click not found (magnitude %d)", mag)
	}
	return at
}

// runClickTransition plays stream A into stream B with the plan Automix
// places and checks the produced PCM. jitter is how many frames a decoded
// click may sit off its neighbours' spacing (a lossy codec moves peaks).
func runClickTransition(t *testing.T, format string, encA, encB []byte, jitter int) {
	durMS := int64(e2eSecs * 1000)
	framesA := int(e2eSecs * e2eRate)
	// Where the clicks are in the decoded streams.
	phaseA := float64(firstClick(t, format, encA, 0, e2ePhaseA))
	phaseB := float64(firstClick(t, format, encB, 1, e2ePhaseB))
	t.Logf("%s: decoder delay %d frames (outgoing), %d frames (incoming)",
		format, int(phaseA)-e2ePhaseA, int(phaseB)-e2ePhaseB)

	// Reference: the same two streams with no plan, i.e. the ordinary gapless
	// advance. Its end state is what the planned run must end in.
	var refFinishes atomic.Int32
	ref := audio.NewStreamPlayerForTest(t, format, durMS, encA, encB)
	ref.SetOnFinish(func() { refFinishes.Add(1) })
	ref.PullForTest(t, framesA+5*e2eRate)
	waitFinishes(t, &refFinishes, 1)
	want := stateOf(ref, &refFinishes)

	var finishes atomic.Int32
	p := audio.NewStreamPlayerForTest(t, format, durMS, encA, encB)
	p.SetOnFinish(func() { finishes.Add(1) })
	out := p.PullForTest(t, 20*e2eRate)

	pair, ok := p.TransitionPair()
	if !ok {
		t.Fatal("no transition pair")
	}
	cache := audio.NewSegmentCache(0, 0)
	started := time.Now()
	plan, err := automix.Prepare(context.Background(), pair, cache)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	t.Logf("prepare (2 decodes, 2 analyses): %v; plan %+v", time.Since(started), plan)
	if got := cache.PCMBytes(); got != 0 {
		t.Errorf("cache still holds %d bytes of PCM after the analysis", got)
	}

	// The plan against the ground truth of the two click tracks.
	offA := offGrid(plan.OutStartSample, phaseA, e2ePeriodA)
	offB := offGrid(plan.InStartOffset, phaseB, e2ePeriodB)
	t.Logf("plan start is %+.2f ms from an outgoing click, incoming offset %+.2f ms from an incoming click",
		offA*1000/e2eRate, offB*1000/e2eRate)
	if math.Abs(offA) > e2eTolerance || math.Abs(offB) > e2eTolerance {
		t.Errorf("plan not on the beat: outgoing %.0f frames off, incoming %.0f frames off", offA, offB)
	}
	if wantRate := e2eBPMA / e2eBPMB; math.Abs(plan.InRate-wantRate) > 0.001 {
		t.Errorf("rate %.5f, want %.5f", plan.InRate, wantRate)
	}
	if end := plan.OutStartSample + plan.LengthSamples; end > int64(framesA) || end < int64(framesA)-2*e2eRate {
		t.Errorf("overlap ends at frame %d of %d: not at the end of the outgoing track", end, framesA)
	}

	// A second Prepare is served from the cached analyses.
	again, err := automix.Prepare(context.Background(), pair, cache)
	if err != nil || again != plan {
		t.Errorf("second Prepare = %+v, %v; want the same plan", again, err)
	}

	if err := p.SetTransitionPlanFor(pair, plan); err != nil {
		t.Fatalf("SetTransitionPlanFor: %v", err)
	}
	p.WaitIncomingForTest(t)
	overlapEnd := int(plan.OutStartSample + plan.LengthSamples)
	total := overlapEnd + int(plan.RateReturnSamples) + 6*e2eRate
	out = append(out, p.PullForTest(t, total-len(out)/4)...)
	waitFinishes(t, &finishes, 1)

	// Through the overlap every click of the outgoing track (left) must have
	// a click of the incoming track (right) on it. Until the overlap ends the
	// output carries the outgoing track frame for frame, so its clicks are
	// where its decoder puts them.
	var worst, sum float64
	n := 0
	for c := int(phaseA); c < overlapEnd; c += e2ePeriodA {
		frac := float64(c-int(plan.OutStartSample)) / float64(plan.LengthSamples)
		if frac < 0.2 || frac > 0.8 {
			continue // one of the two is faded too low to find its peak
		}
		la, lmag := peakAt(out, 0, c, 40)
		ra, rmag := peakAt(out, 1, c, e2ePeriodB/2-1)
		if lmag < 500 || rmag < 500 {
			t.Fatalf("click at frame %d: peaks too low to measure (left %d, right %d)", c, lmag, rmag)
		}
		d := math.Abs(float64(ra - la))
		worst = math.Max(worst, d)
		sum += d
		n++
	}
	if n < 8 {
		t.Fatalf("only %d clicks measured in the overlap", n)
	}
	t.Logf("overlap: %d click pairs, mean offset %.2f ms, worst %.2f ms", n, sum/float64(n)*1000/e2eRate, worst*1000/e2eRate)
	if worst > e2eTolerance {
		t.Errorf("clicks of the two tracks are up to %.1f ms apart in the overlap, want within 10 ms", worst*1000/e2eRate)
	}

	// After the rate has returned the incoming track plays at its own tempo.
	after := overlapEnd + int(plan.RateReturnSamples) + e2eRate
	first, _ := peakAt(out, 1, after+e2ePeriodB/2, e2ePeriodB/2)
	for k := 1; k <= 3; k++ {
		next, mag := peakAt(out, 1, first+k*e2ePeriodB, 40)
		if d := next - (first + k*e2ePeriodB); mag < 10000 || d < -jitter || d > jitter {
			t.Errorf("incoming click %d after the transition at frame %d (magnitude %d), want %d", k, next, mag, first+k*e2ePeriodB)
		}
	}
	// And the player's position is that track's own timeline: the click found
	// in the output sits on a click of the track.
	posFrames := p.PositionMS() * e2eRate / 1000
	clickFrame := posFrames - int64(len(out)/4-first)
	if off := offGrid(clickFrame, phaseB, e2ePeriodB); math.Abs(off) > 50 {
		t.Errorf("position maps the click at output frame %d to track frame %d, which is no click", first, clickFrame)
	}

	if got := stateOf(p, &finishes); got != want {
		t.Errorf("state after the planned transition %+v, after a gapless advance %+v", got, want)
	}
}

// TestAutomixEndToEndFallsBack: pairs that cannot be matched get no plan, and
// the player carries on to the ordinary advance.
func TestAutomixEndToEndFallsBack(t *testing.T) {
	if raceEnabled {
		t.Skip("covered without the race detector; the analysis is too slow under it")
	}
	pcmA, _ := clickPCM(64, 120, 11025, 0)
	flacA := audio.EncodeFLACForTest(pcmA)
	slow, _ := clickPCM(64, 100, 17640, 1)
	for name, next := range map[string][]int16{"tempo too far": slow, "no beat": noisePCM(64)} {
		t.Run(name, func(t *testing.T) {
			var finishes atomic.Int32
			p := audio.NewStreamPlayerForTest(t, "FLAC", 64000, flacA, audio.EncodeFLACForTest(next))
			p.SetOnFinish(func() { finishes.Add(1) })
			pair, _ := p.TransitionPair()
			if _, err := automix.Prepare(context.Background(), pair, nil); !errors.Is(err, automix.ErrNotMixable) {
				t.Fatalf("Prepare = %v, want ErrNotMixable", err)
			}
			p.PullForTest(t, len(pcmA)/2+e2eRate)
			waitFinishes(t, &finishes, 1)
			if p.State() != audio.Playing || p.TransitionPending() {
				t.Errorf("state %v, pending %v after the ordinary advance", p.State(), p.TransitionPending())
			}
		})
	}
}
