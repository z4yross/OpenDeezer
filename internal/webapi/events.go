package webapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

const (
	// eventTick is the fallback refresh while a client is connected. It is what
	// advances positionMs during playback; engine notifications (Notify) cover
	// everything else immediately.
	eventTick         = time.Second
	eventKeepalive    = 20 * time.Second
	eventWriteTimeout = 10 * time.Second
)

// Notify wakes every connected /api/events client so it re-reads the engine
// state and emits whatever changed. Cheap, non-blocking and coalescing: safe to
// call from any goroutine, any number of times.
func (h *Handler) Notify() {
	h.subMu.Lock()
	defer h.subMu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// subscribe registers an event stream. ok is false when the cap
// (Options.MaxEventStreams) is reached: a new stream is refused rather than an
// old one closed, so a caller opening streams in a loop cannot cut off the
// ones already being watched.
func (h *Handler) subscribe() (ch chan struct{}, ok bool) {
	h.subMu.Lock()
	defer h.subMu.Unlock()
	if len(h.subs) >= h.maxSubs {
		return nil, false
	}
	ch = make(chan struct{}, 1)
	h.subs[ch] = struct{}{}
	return ch, true
}

func (h *Handler) unsubscribe(ch chan struct{}) {
	h.subMu.Lock()
	delete(h.subs, ch)
	h.subMu.Unlock()
}

// handleEvents serves GET /api/events (text/event-stream). Events:
//
//	state  PlayerState     on connect, then whenever it changes
//	queue  the queue body  on connect, then when its version or index changes
//	auth   AuthStatus      on connect, then whenever it changes
//	connect ConnectStatus  on connect, then whenever it changes (the devices'
//	                       players included); only to callers the host lets
//	                       read GET /api/connect (Options.ConnectEvents)
//	ambient AmbientStatus  on connect, then whenever it changes; only from an
//	                       engine with the ambient lights switch (Ambient)
//
// A host whose ResponseWriter cannot flush (some embedded asset servers buffer
// the whole response) gets 501 with a JSON error up front instead of a stream
// that never delivers anything; such clients poll GET /api/state.
func (h *Handler) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !canFlush(w) {
		writeError(w, http.StatusNotImplemented,
			"event streaming is not supported by this host; poll GET /api/state instead")
		return
	}
	wake, ok := h.subscribe()
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusServiceUnavailable, "too many event streams")
		return
	}
	defer h.unsubscribe(wake)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	write := func(chunk string) error {
		_ = rc.SetWriteDeadline(time.Now().Add(eventWriteTimeout))
		_, err := io.WriteString(w, chunk)
		if err == nil {
			err = rc.Flush()
		}
		_ = rc.SetWriteDeadline(time.Time{})
		return err
	}

	var lastState, lastAuth, lastConnect, lastAmbient string
	var conn Connect
	if c, ok := h.eng.(Connect); ok && h.connectEvents != nil && h.connectEvents(r) {
		conn = c
	}
	lastQueueVersion, lastQueueIndex, queueSent := uint64(0), 0, false
	// marshal is the JSON of an event as this caller reads it (Options.BodyFor).
	rewrite := h.rewriteFor(r)
	marshal := func(v any) ([]byte, error) {
		b, err := json.Marshal(v)
		if err == nil && rewrite != nil {
			b, err = rewrite(b)
		}
		return b, err
	}
	// emit sends each event whose payload differs from the last one sent.
	emit := func() error {
		if b, err := marshal(h.eng.AuthStatus()); err == nil && string(b) != lastAuth {
			if err := write("event: auth\ndata: " + string(b) + "\n\n"); err != nil {
				return err
			}
			lastAuth = string(b)
		}
		st := h.eng.PlayerState()
		if !queueSent || st.QueueVersion != lastQueueVersion || st.QueueIndex != lastQueueIndex {
			if q, err := h.eng.Queue(); err == nil {
				if b, err := marshal(q); err == nil {
					if err := write("event: queue\ndata: " + string(b) + "\n\n"); err != nil {
						return err
					}
					lastQueueVersion, lastQueueIndex, queueSent = st.QueueVersion, st.QueueIndex, true
				}
			}
		}
		if b, err := marshal(st); err == nil && string(b) != lastState {
			if err := write("event: state\ndata: " + string(b) + "\n\n"); err != nil {
				return err
			}
			lastState = string(b)
		}
		if amb := h.ambientStatus(); amb != nil {
			if b, err := marshal(amb); err == nil && string(b) != lastAmbient {
				if err := write("event: ambient\ndata: " + string(b) + "\n\n"); err != nil {
					return err
				}
				lastAmbient = string(b)
			}
		}
		if conn != nil {
			if b, err := marshal(conn.ConnectStatus()); err == nil && string(b) != lastConnect {
				if err := write("event: connect\ndata: " + string(b) + "\n\n"); err != nil {
					return err
				}
				lastConnect = string(b)
			}
		}
		return nil
	}
	if err := emit(); err != nil {
		return
	}

	tick := time.NewTicker(eventTick)
	defer tick.Stop()
	keepalive := time.NewTicker(eventKeepalive)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-tick.C:
		case <-keepalive.C:
			if err := write(": keepalive\n\n"); err != nil {
				return
			}
			continue
		}
		if err := emit(); err != nil {
			return
		}
	}
}

// CanFlush reports whether an event stream can be served on w. Handlers of
// other packages that stream next to this API use it to answer 501 up front,
// like /api/events does.
func CanFlush(w http.ResponseWriter) bool { return canFlush(w) }

// canFlush reports whether w, or a writer it wraps (the Unwrap convention
// http.ResponseController follows), can flush.
func canFlush(w http.ResponseWriter) bool {
	for {
		switch t := w.(type) {
		case http.Flusher:
			return true
		case interface{ FlushError() error }:
			return true
		case interface{ Unwrap() http.ResponseWriter }:
			w = t.Unwrap()
		default:
			return false
		}
	}
}

// StateSnapshot is the body of GET /api/state: everything the event stream
// carries, in one document.
type StateSnapshot struct {
	Auth  AuthStatus  `json:"auth"`
	Queue any         `json:"queue"`
	State PlayerState `json:"state"`
	// Ambient is there when the engine has the ambient lights switch.
	Ambient *AmbientStatus `json:"ambient,omitempty"`
}

// handleState serves GET /api/state, the polling alternative to /api/events.
// The ETag is a hash of the body: a poll with If-None-Match set to the last
// ETag answers 304 with no body when nothing changed.
func (h *Handler) handleState(w http.ResponseWriter, r *http.Request) {
	snap := StateSnapshot{Auth: h.eng.AuthStatus(), State: h.eng.PlayerState(), Ambient: h.ambientStatus()}
	q, err := h.eng.Queue()
	if err != nil {
		h.writeEngineError(w, r, err)
		return
	}
	snap.Queue = q
	body, err := json.Marshal(snap)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not encode response")
		return
	}
	if rewrite := h.rewriteFor(r); rewrite != nil {
		if body, err = rewrite(body); err != nil {
			writeError(w, http.StatusInternalServerError, "could not encode response")
			return
		}
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(body)
}
