package audio

import (
	"bytes"
	"strconv"
	"testing"

	"github.com/mewkiz/flac"
	"github.com/mewkiz/flac/frame"
	"github.com/mewkiz/flac/meta"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// Hooks for the external test package (audio_test), which drives the player
// together with internal/automix. That package imports this one, so its
// tests cannot live in package audio.

// EncodeFLACForTest encodes 16-bit stereo PCM (interleaved s16) as a
// 44.1 kHz FLAC stream of verbatim frames.
func EncodeFLACForTest(pcm []int16) []byte {
	const block = 4096
	n := len(pcm) / 2
	info := &meta.StreamInfo{
		BlockSizeMin: block, BlockSizeMax: block,
		SampleRate: sampleRate, NChannels: 2, BitsPerSample: 16, NSamples: uint64(n),
	}
	var buf bytes.Buffer
	enc, err := flac.NewEncoder(&buf, info)
	if err != nil {
		panic(err)
	}
	for at, num := 0, uint64(0); at < n; at, num = at+block, num+1 {
		bs := min(block, n-at)
		left, right := make([]int32, bs), make([]int32, bs)
		for i := 0; i < bs; i++ {
			left[i], right[i] = int32(pcm[2*(at+i)]), int32(pcm[2*(at+i)+1])
		}
		f := &frame.Frame{
			Header: frame.Header{
				HasFixedBlockSize: true, BlockSize: uint16(bs), SampleRate: sampleRate,
				Channels: frame.ChannelsLR, BitsPerSample: 16, Num: num,
			},
			Subframes: []*frame.Subframe{
				{SubHeader: frame.SubHeader{Pred: frame.PredVerbatim}, Samples: left, NSamples: bs},
				{SubHeader: frame.SubHeader{Pred: frame.PredVerbatim}, Samples: right, NSamples: bs},
			},
		}
		if err := enc.WriteFrame(f); err != nil {
			panic(err)
		}
	}
	if err := enc.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// NewStreamPlayerForTest builds a player without an output device whose
// current and preloaded tracks are the given encoded streams ("FLAC" or an
// MP3 format name), each durMS long. Each goes through a real source: stream
// buffer, decoder, rate stage and ring. Only the network is left out (the
// bytes are in the buffer from the start). The manage goroutine runs; the
// test plays the device's part with PullForTest.
func NewStreamPlayerForTest(t *testing.T, format string, durMS int64, streams ...[]byte) *Player {
	t.Helper()
	p := newPlaybackTestPlayer()
	p.out = &mockOutput{}
	p.stopMgr = make(chan struct{})
	p.gapless.Store(true)
	for i, data := range streams {
		s := newSource(&deezer.StreamPlan{Format: format, TrackID: "stream" + strconv.Itoa(i), Encrypted: true}, durMS)
		s.sb.append(data)
		s.sb.finish(nil)
		go s.decode()
		switch i {
		case 0:
			p.cur.Store(s)
			p.totalMS.Store(s.durMS)
		case 1:
			p.next.Store(s)
		default:
			t.Fatal("at most two streams")
		}
	}
	p.state.Store(int32(Playing))
	go p.manage()
	t.Cleanup(func() {
		p.mgrOnce.Do(func() { close(p.stopMgr) })
		p.stopSources()
	})
	return p
}

// PullForTest plays frames through the audio callback the way a device
// would, never faster than the decoders follow, and returns the PCM produced.
func (p *Player) PullForTest(t *testing.T, frames int) []byte { return pull(t, p, frames) }

// WaitIncomingForTest waits until the preloaded track's ring holds what a
// plan needs at its start, which real playback gets from the lead time a
// plan is set with.
func (p *Player) WaitIncomingForTest(t *testing.T) { waitRing(t, p.next.Load(), planPrimeBytes) }
