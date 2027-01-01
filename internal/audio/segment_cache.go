package audio

import (
	"container/list"
	"context"
	"errors"
	"sync"
	"time"
)

// SegmentKey identifies one decoded segment of one stream.
type SegmentKey struct {
	TrackID string
	Format  string
	// Preview separates the 30 s preview clip from the full track: both are
	// served under the same track id and format.
	Preview bool
	Pos     SegmentPos
	Dur     time.Duration
}

// SegmentCache is a small in-memory LRU of decoded segments, so a track's
// head and tail are decoded (and analysed) once however often the track is
// preloaded. Each entry also carries one opaque value for whatever was
// derived from the segment (the beat analysis), stored with SetAnalysis; the
// cache never looks inside it.
//
// PCM dominates an entry's size (about 16 MB for 45 s of 44.1 kHz stereo), so
// the cache is bounded both by entry count and by total PCM bytes. Once an
// analysis is stored the PCM is usually dead weight: DropPCM frees it and
// keeps the rest. An entry without PCM still answers Get (position and
// analysis), but Load treats it as a miss: Load never returns a segment
// without samples, it decodes again and keeps the stored analysis.
//
// A SegmentCache is safe for concurrent use. Cached Segments are shared and
// must be treated as read-only.
type SegmentCache struct {
	mu       sync.Mutex
	maxItems int
	maxBytes int64
	bytes    int64
	order    *list.List // front = most recently used; values are *segmentEntry
	items    map[SegmentKey]*list.Element
	inflight map[SegmentKey]*segmentCall
}

type segmentEntry struct {
	key      SegmentKey
	seg      *Segment
	analysis any
}

type segmentCall struct {
	done chan struct{}
	seg  *Segment
	err  error
}

const (
	// DefaultSegmentCacheItems and DefaultSegmentCacheBytes are the bounds
	// NewSegmentCache applies for arguments <= 0: the head and tail of the
	// few tracks around the playhead, and four default-length segments of
	// PCM.
	DefaultSegmentCacheItems = 16
	DefaultSegmentCacheBytes = 64 << 20
)

// NewSegmentCache returns a cache holding at most maxItems segments and
// maxPCMBytes bytes of PCM. Values <= 0 select the defaults.
func NewSegmentCache(maxItems int, maxPCMBytes int64) *SegmentCache {
	if maxItems <= 0 {
		maxItems = DefaultSegmentCacheItems
	}
	if maxPCMBytes <= 0 {
		maxPCMBytes = DefaultSegmentCacheBytes
	}
	return &SegmentCache{
		maxItems: maxItems,
		maxBytes: maxPCMBytes,
		order:    list.New(),
		items:    make(map[SegmentKey]*list.Element),
		inflight: make(map[SegmentKey]*segmentCall),
	}
}

func segmentPCMBytes(s *Segment) int64 {
	if s == nil {
		return 0
	}
	return int64(cap(s.PCM)) * 4
}

// Get returns the cached segment for key and the analysis stored with it
// (nil when none), marking the entry as recently used.
func (c *SegmentCache) Get(key SegmentKey) (seg *Segment, analysis any, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, nil, false
	}
	c.order.MoveToFront(el)
	e := el.Value.(*segmentEntry)
	return e.seg, e.analysis, true
}

// Put stores seg under key, replacing any previous entry (and its analysis).
func (c *SegmentCache) Put(key SegmentKey, seg *Segment) {
	if seg == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.putLocked(key, seg)
}

func (c *SegmentCache) putLocked(key SegmentKey, seg *Segment) {
	c.storeLocked(key, seg, nil)
}

// storeLocked replaces the entry for key; analysis is attached to the new
// one.
func (c *SegmentCache) storeLocked(key SegmentKey, seg *Segment, analysis any) {
	if el, ok := c.items[key]; ok {
		c.removeLocked(el)
	}
	c.items[key] = c.order.PushFront(&segmentEntry{key: key, seg: seg, analysis: analysis})
	c.bytes += segmentPCMBytes(seg)
	// Evict from the cold end, but never the entry just stored: a single
	// segment larger than the byte bound is still worth keeping once.
	for c.order.Len() > 1 && (c.order.Len() > c.maxItems || c.bytes > c.maxBytes) {
		c.removeLocked(c.order.Back())
	}
}

func (c *SegmentCache) removeLocked(el *list.Element) {
	e := el.Value.(*segmentEntry)
	c.order.Remove(el)
	delete(c.items, e.key)
	c.bytes -= segmentPCMBytes(e.seg)
}

// SetAnalysis attaches v to the entry for key. It reports false when the
// entry is not (or no longer) cached.
func (c *SegmentCache) SetAnalysis(key SegmentKey, v any) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return false
	}
	el.Value.(*segmentEntry).analysis = v
	return true
}

// DropPCM releases the PCM of the entry for key while keeping its position
// metadata and analysis. Segments already handed out keep their PCM. From
// then on Get returns a Segment whose PCM is nil, and Load decodes afresh.
func (c *SegmentCache) DropPCM(key SegmentKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return
	}
	e := el.Value.(*segmentEntry)
	c.bytes -= segmentPCMBytes(e.seg)
	slim := *e.seg
	slim.PCM = nil
	e.seg = &slim
}

// Remove drops the entry for key.
func (c *SegmentCache) Remove(key SegmentKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.removeLocked(el)
	}
}

// Purge drops every entry, PCM and analyses alike. A decode that is under way
// still stores its segment when it completes.
func (c *SegmentCache) Purge() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.order.Init()
	clear(c.items)
	c.bytes = 0
}

// Len reports the number of cached segments.
func (c *SegmentCache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// PCMBytes reports the PCM memory the cache currently holds.
func (c *SegmentCache) PCMBytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bytes
}

// Load returns the segment cached under key, or runs decode to produce and
// cache it. The segment it returns always has its PCM: an entry whose PCM
// was dropped is decoded again, and the analysis stored with it is kept.
//
// Concurrent Loads of one key share a single decode; the cache's lock is not
// held while decode runs. Errors are not cached. A caller whose ctx ends
// stops waiting. A key names a track, not a source, and two sources of one
// track can be alive at once (the current track and a preload of it, a track
// queued twice). So an outcome that only says something about the decoding
// caller's own source or context (it was cancelled, its source was closed,
// its download is not complete) is not handed to the callers waiting on it:
// they decode for themselves.
func (c *SegmentCache) Load(ctx context.Context, key SegmentKey, decode func(context.Context) (*Segment, error)) (*Segment, error) {
	for {
		c.mu.Lock()
		if el, ok := c.items[key]; ok {
			c.order.MoveToFront(el)
			if seg := el.Value.(*segmentEntry).seg; seg.PCM != nil {
				c.mu.Unlock()
				return seg, nil
			}
		}
		call, waiting := c.inflight[key]
		if !waiting {
			call = &segmentCall{done: make(chan struct{})}
			c.inflight[key] = call
		}
		c.mu.Unlock()

		if !waiting {
			c.runLoad(ctx, key, call, decode)
			return call.seg, call.err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-call.done:
		}
		if call.err == nil {
			return call.seg, nil
		}
		if !segmentErrIsCallers(call.err) {
			return nil, call.err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// segmentErrIsCallers reports whether err describes the caller that was
// decoding (its context, its source) and not the track.
func segmentErrIsCallers(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrSegmentSourceClosed) || errors.Is(err, ErrSegmentNotReady)
}

// runLoad decodes for call and publishes the outcome, also when decode
// panics, so waiters are never left hanging.
func (c *SegmentCache) runLoad(ctx context.Context, key SegmentKey, call *segmentCall, decode func(context.Context) (*Segment, error)) {
	finished := false
	defer func() {
		if !finished {
			call.seg, call.err = nil, errors.New("audio: segment decode panicked")
		}
		c.mu.Lock()
		delete(c.inflight, key)
		if call.err == nil && call.seg != nil {
			var analysis any
			if el, ok := c.items[key]; ok {
				analysis = el.Value.(*segmentEntry).analysis
			}
			c.storeLocked(key, call.seg, analysis)
		}
		c.mu.Unlock()
		close(call.done)
	}()
	call.seg, call.err = decode(ctx)
	if call.err == nil && (call.seg == nil || call.seg.PCM == nil) {
		call.seg, call.err = nil, ErrSegmentUnsupported
	}
	finished = true
}

// segmentKey is the cache key of one of this source's segments. ok is false
// for streams without a track id, which cannot be told apart and so are not
// cached.
func (s *source) segmentKey(from SegmentPos, dur time.Duration) (key SegmentKey, ok bool) {
	if dur <= 0 {
		dur = DefaultSegmentDur
	}
	if dur > MaxSegmentDur {
		dur = MaxSegmentDur
	}
	if s.plan == nil || s.plan.TrackID == "" {
		return SegmentKey{}, false
	}
	return SegmentKey{TrackID: s.plan.TrackID, Format: s.format, Preview: s.plan.Preview, Pos: from, Dur: dur}, true
}

// CachedSegment is DecodeSegment through cache: the segment is decoded at
// most once per track, format, end and duration. The returned key is what
// SetAnalysis and DropPCM take; ok is false when the stream could not be
// keyed and was decoded without caching.
func (s *source) CachedSegment(ctx context.Context, cache *SegmentCache, from SegmentPos, dur time.Duration) (seg *Segment, key SegmentKey, ok bool, err error) {
	key, ok = s.segmentKey(from, dur)
	if cache == nil || !ok {
		seg, err = s.DecodeSegment(ctx, from, dur)
		return seg, key, false, err
	}
	seg, err = cache.Load(ctx, key, func(ctx context.Context) (*Segment, error) {
		return s.DecodeSegment(ctx, from, dur)
	})
	return seg, key, true, err
}
