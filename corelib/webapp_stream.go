//go:build webapp

package main

// Audio side of the web API (webhost.Streamer): a track as the file Deezer
// delivers it, for the audio endpoint. This is deliberately thin. The stream is
// resolved by the client the player uses (deezer.Client.PrepareStreamAt, the
// same resolution as playback at an explicit quality) and fetched and decrypted
// by the downloader the download feature uses (deezer.DownloadTrackFrom, the
// resilient fetcher behind SaveTrack, started at a byte offset). Nothing is
// written to disk and the media cache is not involved.

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webhost"
)

const (
	// A player fetches one track with several requests (a probe, then ranges
	// as it seeks). The resolved plan and the size are remembered for a while
	// so that each of them is not two more calls to Deezer.
	streamPlanTTL  = 10 * time.Minute
	streamPlanKeep = 32
	// streamSizeTimeout bounds the size probe (one CDN request, headers only).
	streamSizeTimeout = 45 * time.Second

	// Resolving a track is calls to Deezer on the owner's account, so it is
	// rationed here whatever the HTTP layer let through: one resolve per track
	// and quality at a time (later callers wait for it), streamResolveSlots
	// resolves in flight in total, streamResolveQueue more waiting for a slot
	// (beyond that OpenStream answers webhost.ErrStreamBusy), and a track that
	// just failed is not asked for again for streamFailTTL.
	streamResolveSlots = 2
	streamResolveQueue = 8
	streamFailTTL      = 15 * time.Second
	streamFailKeep     = 64
)

type streamPlanEntry struct {
	plan *deezer.StreamPlan
	size int64
	at   time.Time
}

// streamFlight is one resolve in progress and everybody waiting for it.
type streamFlight struct {
	done    chan struct{} // closed when entry and err are set
	entry   streamPlanEntry
	err     error
	waiters int // callers still waiting; guarded by streamPlanMu
}

type streamFailure struct {
	err error
	at  time.Time
}

var (
	streamPlanMu  sync.Mutex // guards the three maps below
	streamPlans   = map[string]streamPlanEntry{}
	streamFlights = map[string]*streamFlight{}
	streamFails   = map[string]streamFailure{}
	// streamSlots is the semaphore of resolves in flight.
	streamSlots = make(chan struct{}, streamResolveSlots)
)

var errStreamAbandoned = errors.New("nobody was waiting for this track any more")

// Seams for tests: the two calls that reach Deezer.
var (
	streamResolve = func(c *deezer.Client, id string, quality int) (*deezer.StreamPlan, error) {
		return c.PrepareStreamAt(id, quality)
	}
	streamSize = deezer.StreamSize
)

func cachedStreamPlan(key string) (streamPlanEntry, bool) {
	streamPlanMu.Lock()
	defer streamPlanMu.Unlock()
	return cachedStreamPlanLocked(key)
}

func cachedStreamPlanLocked(key string) (streamPlanEntry, bool) {
	e, ok := streamPlans[key]
	if ok && time.Since(e.at) > streamPlanTTL {
		delete(streamPlans, key)
		ok = false
	}
	return e, ok
}

func storeStreamPlanLocked(key string, e streamPlanEntry) {
	if len(streamPlans) >= streamPlanKeep {
		oldest, first := "", true
		for k, v := range streamPlans {
			if time.Since(v.at) > streamPlanTTL {
				delete(streamPlans, k)
			} else if first || v.at.Before(streamPlans[oldest].at) {
				oldest, first = k, false
			}
		}
		if len(streamPlans) >= streamPlanKeep && !first {
			delete(streamPlans, oldest)
		}
	}
	streamPlans[key] = e
}

func streamContentType(format string) string {
	if strings.Contains(strings.ToUpper(format), "FLAC") {
		return "audio/flac"
	}
	return "audio/mpeg" // every other format Deezer serves is MP3
}

func streamKeyOf(c *deezer.Client, trackID string, quality int) (string, int) {
	if quality < deezer.QualityNormal {
		quality = deezer.QualityNormal
	} else if quality > deezer.QualityLossless {
		quality = deezer.QualityLossless
	}
	return c.UserID() + "\x00" + trackID + "\x00" + string(rune('0'+quality)), quality
}

// resolveStream returns the plan and size of a track, from the cache or by
// asking Deezer under the rationing described at the top of this file.
//
// The calls that reach Deezer cannot be interrupted (the resolver takes no
// context), so they run on their own goroutine and the caller only waits for
// them: when ctx is cancelled (the client hung up, its credential was revoked)
// the caller returns at once. A resolve nobody waits for any more is dropped
// if it has not started; one that is already talking to Deezer finishes and
// is kept for the next caller.
func resolveStream(ctx context.Context, c *deezer.Client, key, trackID string, quality int) (streamPlanEntry, error) {
	streamPlanMu.Lock()
	if e, ok := cachedStreamPlanLocked(key); ok {
		streamPlanMu.Unlock()
		return e, nil
	}
	if f, ok := streamFails[key]; ok {
		if time.Since(f.at) < streamFailTTL {
			streamPlanMu.Unlock()
			return streamPlanEntry{}, f.err
		}
		delete(streamFails, key)
	}
	fl := streamFlights[key]
	if fl == nil {
		if len(streamFlights) >= streamResolveSlots+streamResolveQueue {
			streamPlanMu.Unlock()
			return streamPlanEntry{}, webhost.ErrStreamBusy
		}
		fl = &streamFlight{done: make(chan struct{})}
		streamFlights[key] = fl
		go runStreamFlight(fl, c, key, trackID, quality)
	}
	fl.waiters++
	streamPlanMu.Unlock()

	select {
	case <-fl.done:
		return fl.entry, fl.err
	case <-ctx.Done():
		streamPlanMu.Lock()
		fl.waiters--
		streamPlanMu.Unlock()
		return streamPlanEntry{}, ctx.Err()
	}
}

func runStreamFlight(fl *streamFlight, c *deezer.Client, key, trackID string, quality int) {
	streamSlots <- struct{}{}
	defer func() { <-streamSlots }()

	streamPlanMu.Lock()
	abandoned := fl.waiters == 0
	if abandoned {
		// Everybody left while this waited for a slot: do not spend a call
		// on it. A caller arriving later starts a new flight.
		delete(streamFlights, key)
	}
	streamPlanMu.Unlock()
	if abandoned {
		fl.err = errStreamAbandoned
		close(fl.done)
		return
	}

	var entry streamPlanEntry
	plan, err := streamResolve(c, trackID, quality)
	if err == nil {
		sctx, cancel := context.WithTimeout(context.Background(), streamSizeTimeout)
		var size int64
		size, err = streamSize(sctx, plan)
		cancel()
		entry = streamPlanEntry{plan: plan, size: size, at: time.Now()}
	}

	streamPlanMu.Lock()
	delete(streamFlights, key)
	if err == nil {
		storeStreamPlanLocked(key, entry)
	} else {
		if len(streamFails) >= streamFailKeep {
			for k, f := range streamFails {
				if time.Since(f.at) >= streamFailTTL {
					delete(streamFails, k)
				}
			}
			for k := range streamFails { // still full: any one makes room
				if len(streamFails) < streamFailKeep {
					break
				}
				delete(streamFails, k)
			}
		}
		streamFails[key] = streamFailure{err: err, at: time.Now()}
	}
	streamPlanMu.Unlock()
	fl.entry, fl.err = entry, err
	close(fl.done)
}

// StreamCached reports whether OpenStream would be served without asking
// Deezer, and the format that was resolved.
func (e *webEngine) StreamCached(trackID string, quality int) (string, bool) {
	c := curClient()
	if c == nil {
		return "", false
	}
	key, _ := streamKeyOf(c, trackID, quality)
	entry, ok := cachedStreamPlan(key)
	if !ok || entry.plan == nil {
		return "", false
	}
	return entry.plan.Format, true
}

// OpenStream resolves a track for the audio endpoint. The player, its queue
// and the quality setting are not touched, and nothing is reported to Deezer
// as a listen.
func (e *webEngine) OpenStream(ctx context.Context, trackID string, quality int) (*webhost.AudioStream, error) {
	c := curClient()
	if c == nil {
		return nil, webapi.ErrNotLoggedIn
	}
	key, quality := streamKeyOf(c, trackID, quality)
	entry, err := resolveStream(ctx, c, key, trackID, quality)
	if err != nil {
		return nil, err
	}
	plan := entry.plan
	return &webhost.AudioStream{
		Format:      plan.Format,
		ContentType: streamContentType(plan.Format),
		Preview:     plan.Preview,
		Size:        entry.size,
		Copy: func(ctx context.Context, w io.Writer, offset int64) error {
			err := deezer.DownloadTrackFrom(ctx, plan, w, offset, nil)
			if err != nil && ctx.Err() == nil {
				// The source failed on its own (not a client that left): do
				// not serve the next request from the same plan.
				streamPlanMu.Lock()
				if cur, ok := streamPlans[key]; ok && cur.plan == plan {
					delete(streamPlans, key)
				}
				streamPlanMu.Unlock()
			}
			return err
		},
	}, nil
}
