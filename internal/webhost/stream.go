package webhost

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// The audio endpoint: GET /api/stream/{trackId} serves a track as the file
// Deezer delivers it (MP3 or FLAC, decrypted, nothing re-encoded), so that a
// cast device, a DLNA renderer or a browser can play it. Nothing is buffered
// beyond a copy buffer and nothing is written to disk: the bytes go from the
// CDN through the decryptor to the client.

// AudioStream is one track's audio as the engine resolved it.
type AudioStream struct {
	// Format is Deezer's format name ("MP3_128", "MP3_320", "FLAC"). It can be
	// lower than what was asked for: the account's entitlement caps it.
	Format string
	// ContentType is the media type of the bytes ("audio/mpeg", "audio/flac").
	ContentType string
	// Preview is true when the account only gets the 30-second preview.
	Preview bool
	// Size is the length of the file in bytes, 0 when it is not known (no
	// byte ranges then).
	Size int64
	// Copy writes the file from byte offset to its end into w. It returns
	// when it is done, when ctx is cancelled or when the source fails. A
	// failing w does not have to stop it: the caller cancels ctx.
	Copy func(ctx context.Context, w io.Writer, offset int64) error
}

// Streamer is the audio side of the engine.
type Streamer interface {
	// OpenStream resolves a track at a quality (0 = MP3 128, 1 = MP3 320,
	// 2 = FLAC; capped by the account's entitlement) without touching the
	// player. It returns webapi.ErrNotLoggedIn without a Deezer session.
	//
	// Resolving costs calls to Deezer on the owner's account, so the engine
	// keeps what it resolved for a while. OpenStream must give up waiting when
	// ctx is cancelled, and may return ErrStreamBusy when too many tracks are
	// being resolved at once.
	OpenStream(ctx context.Context, trackID string, quality int) (*AudioStream, error)
	// StreamCached reports, without calling anybody, whether OpenStream would
	// be served from what the engine already resolved, and the format if so.
	StreamCached(trackID string, quality int) (format string, ok bool)
}

// ErrStreamBusy is returned by OpenStream when it will not queue another
// resolve. The audio endpoint answers 503 with Retry-After.
var ErrStreamBusy = errors.New("too many tracks are being resolved")

const (
	defaultMaxStreams         = 8
	defaultMaxStreamsPerToken = 4
	defaultStreamURLTTL       = 6 * time.Hour
	defaultStreamStall        = 60 * time.Second
	streamRetryAfter          = "2"

	// Tracks a credential may have resolved that the engine does not hold yet
	// (each is calls to Deezer on the owner's account): a burst of
	// resolveBurst, refilled at resolvePerSecond. Playing an album needs one
	// every few minutes; skipping through a playlist needs a handful at once.
	// The same budget pays for uncached metadata lookups (metadata.go). The
	// desktop UI is not limited.
	resolveBurst     = 10
	resolvePerSecond = 0.5
)

// formatOf names the format a quality asks for and its media type. The
// account's entitlement may deliver less.
func formatOf(quality int) (format, mime string) {
	switch {
	case quality <= 0:
		return "MP3_128", "audio/mpeg"
	case quality == 1:
		return "MP3_320", "audio/mpeg"
	}
	return "FLAC", "audio/flac"
}

func mimeOf(format string) string {
	if strings.Contains(strings.ToUpper(format), "FLAC") {
		return "audio/flac"
	}
	return "audio/mpeg"
}

// spendResolve charges the caller's budget for something the engine has to
// ask Deezer for.
func (s *Server) spendResolve(id websession.Identity) error {
	if id.Local {
		return nil
	}
	key := streamKey(id)
	if !s.resolveLimit.Allow(key) {
		return &websession.RateLimitError{RetryAfter: s.resolveLimit.RetryAfter(key)}
	}
	return nil
}

// validStreamID accepts what the engine API accepts as a track id.
func validStreamID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i, c := range id {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c == '-' && i == 0 && len(id) > 1:
		default:
			return false
		}
	}
	return true
}

// parseQuality reads a quality: 0..2 or a format name. "" is -1, "not said".
func parseQuality(v string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return -1, nil
	case "0", "mp3_128":
		return 0, nil
	case "1", "mp3_320":
		return 1, nil
	case "2", "flac":
		return 2, nil
	}
	return 0, badRequest("q must be 0, 1, 2, mp3_128, mp3_320 or flac")
}

type byteRange struct{ start, length int64 }

// parseRange reads a Range header against a file of size bytes. ok false with
// unsatisfiable false means "serve the whole file": no header, a unit other
// than bytes, several ranges or a malformed value, all of which a server may
// ignore. unsatisfiable is a well-formed range that lies outside the file.
func parseRange(header string, size int64) (rg byteRange, ok, unsatisfiable bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(header), "bytes=")
	if !found || strings.Contains(spec, ",") {
		return byteRange{}, false, false
	}
	first, last, found := strings.Cut(strings.TrimSpace(spec), "-")
	first, last = strings.TrimSpace(first), strings.TrimSpace(last)
	if !found {
		return byteRange{}, false, false
	}
	num := func(s string) (int64, bool) {
		if s == "" || len(s) > 18 {
			return 0, false
		}
		for _, c := range s {
			if c < '0' || c > '9' {
				return 0, false
			}
		}
		n, err := strconv.ParseInt(s, 10, 64)
		return n, err == nil
	}
	if first == "" { // suffix: the last n bytes
		n, valid := num(last)
		if !valid {
			return byteRange{}, false, false
		}
		if n == 0 {
			return byteRange{}, false, true
		}
		if n > size {
			n = size
		}
		return byteRange{start: size - n, length: n}, true, false
	}
	start, valid := num(first)
	if !valid {
		return byteRange{}, false, false
	}
	end := size - 1
	if last != "" {
		e, valid := num(last)
		if !valid || e < start {
			return byteRange{}, false, false
		}
		if e < end {
			end = e
		}
	}
	if start >= size {
		return byteRange{}, false, true
	}
	return byteRange{start: start, length: end - start + 1}, true, false
}

// streamSlot reserves one of the concurrent streams for key (a token, a
// session or the desktop UI). release must be called when the stream ends.
func (s *Server) streamSlot(key string) (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.audio >= s.cfg.MaxStreams || s.audioBy[key] >= s.cfg.MaxStreamsPerToken {
		return nil, false
	}
	if s.audioBy == nil {
		s.audioBy = map[string]int{}
	}
	s.audio++
	s.audioBy[key]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.audio--
		if s.audioBy[key]--; s.audioBy[key] <= 0 {
			delete(s.audioBy, key)
		}
	}, true
}

// streamKey is what the per-credential caps count by. A signed URL counts
// against the token or the device session that signed it.
func streamKey(id websession.Identity) string {
	switch {
	case id.TokenID != "":
		return "t:" + id.TokenID
	case id.SessionID != "":
		return "s:" + id.SessionID
	case id.Local:
		return "local"
	}
	return "signed" // URLs signed by the desktop UI share one allowance
}

var errRangeDone = errors.New("range complete")

// rangeWriter passes at most remaining bytes on to the client, bounds how
// long one write may block (a client that stopped reading) and cancels the
// source when the range is complete or the client is gone.
type rangeWriter struct {
	w         io.Writer
	rc        *http.ResponseController
	remaining int64 // < 0: no limit
	stall     time.Duration
	cancel    context.CancelFunc
	wrote     int64
}

func (rw *rangeWriter) Write(p []byte) (int, error) {
	if rw.remaining == 0 {
		rw.cancel()
		return 0, errRangeDone
	}
	chunk := p
	if rw.remaining > 0 && int64(len(chunk)) > rw.remaining {
		chunk = chunk[:rw.remaining]
	}
	_ = rw.rc.SetWriteDeadline(time.Now().Add(rw.stall))
	n, err := rw.w.Write(chunk)
	rw.wrote += int64(n)
	if rw.remaining > 0 {
		rw.remaining -= int64(n)
	}
	if err != nil {
		rw.cancel()
		return n, err
	}
	if rw.remaining == 0 {
		rw.cancel()
		if n < len(p) {
			return n, errRangeDone
		}
	}
	return n, nil
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	id, _ := websession.FromContext(r.Context())
	track := r.PathValue("id")
	if !validStreamID(track) {
		writeError(w, http.StatusBadRequest, "invalid trackId")
		return
	}
	quality, err := parseQuality(r.URL.Query().Get("q"))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if quality < 0 {
		quality = s.eng.Settings().Quality
	}
	head := r.Method == http.MethodHead
	// A track the engine has not resolved yet is paid for from the caller's
	// budget, HEAD included: asking for one track after another is otherwise a
	// way to make the owner's account hammer Deezer.
	if _, cached := s.eng.StreamCached(track, quality); !cached {
		if err := s.spendResolve(id); err != nil {
			s.writeErr(w, r, err)
			return
		}
	}
	if !head {
		release, ok := s.streamSlot(streamKey(id))
		if !ok {
			w.Header().Set("Retry-After", streamRetryAfter)
			writeError(w, http.StatusServiceUnavailable, "too_many_streams")
			return
		}
		defer release()
	}

	// The transfer ends with the request, with the credential behind it and
	// with the server.
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	revoked, unwatch := s.watchCaller(id)
	defer unwatch()
	go func() {
		select {
		case <-revoked:
			cancel()
		case <-s.closed:
			cancel()
		case <-ctx.Done():
		}
	}()

	st, err := s.eng.OpenStream(ctx, track, quality)
	if err != nil || st == nil || st.Copy == nil {
		switch {
		case ctx.Err() != nil:
			return // nobody is listening any more
		case errors.Is(err, webapi.ErrNotLoggedIn):
			writeError(w, http.StatusUnauthorized, webapi.ErrNotLoggedIn.Error())
		case errors.Is(err, ErrStreamBusy):
			w.Header().Set("Retry-After", streamRetryAfter)
			writeError(w, http.StatusServiceUnavailable, "too_many_streams")
		default:
			if err != nil {
				s.logf("web: stream %s: %s", track, webapi.Redact(err.Error()))
			}
			writeError(w, http.StatusBadGateway, "stream_unavailable")
		}
		return
	}

	h := w.Header()
	h.Set("Content-Type", st.ContentType)
	h.Set("Cache-Control", "no-store")
	h.Set("X-OpenDeezer-Format", st.Format)
	if st.Preview {
		h.Set("X-OpenDeezer-Preview", "1")
	}
	rg := byteRange{start: 0, length: -1}
	status := http.StatusOK
	if st.Size > 0 {
		h.Set("Accept-Ranges", "bytes")
		rg.length = st.Size
		// There is no validator to honour an If-Range with: such a request
		// gets the whole file, as the header asks when the validator fails.
		if r.Header.Get("If-Range") == "" {
			got, ok, unsatisfiable := parseRange(r.Header.Get("Range"), st.Size)
			if unsatisfiable {
				h.Set("Content-Range", "bytes */"+strconv.FormatInt(st.Size, 10))
				writeError(w, http.StatusRequestedRangeNotSatisfiable, "range_not_satisfiable")
				return
			}
			if ok {
				rg, status = got, http.StatusPartialContent
				h.Set("Content-Range", "bytes "+strconv.FormatInt(rg.start, 10)+"-"+
					strconv.FormatInt(rg.start+rg.length-1, 10)+"/"+strconv.FormatInt(st.Size, 10))
			}
		}
		h.Set("Content-Length", strconv.FormatInt(rg.length, 10))
	} else {
		h.Set("Accept-Ranges", "none")
	}
	w.WriteHeader(status)
	if head {
		return
	}

	rc := http.NewResponseController(w)
	rw := &rangeWriter{w: w, rc: rc, remaining: rg.length, stall: s.cfg.StreamStall, cancel: cancel}
	err = st.Copy(ctx, rw, rg.start)
	_ = rc.SetWriteDeadline(time.Time{})
	if rw.remaining > 0 || (rg.length < 0 && err != nil) {
		// Cut short (client gone, credential revoked, source failed). With a
		// Content-Length the server closes the connection on the short body;
		// without one the body has to be aborted, or it would read as a
		// complete file.
		if r.Context().Err() == nil && err != nil && !errors.Is(err, context.Canceled) {
			s.logf("web: stream %s stopped after %d bytes: %s", track, rw.wrote, webapi.Redact(err.Error()))
		}
		if rg.length < 0 {
			panic(http.ErrAbortHandler)
		}
	}
}

// StreamURL is the body of POST /api/stream-url.
type StreamURL struct {
	// URL is absolute: on the LAN address when LAN access is on, else on the
	// Host the request was sent to. Path is the same without scheme and host.
	URL       string    `json:"url"`
	Path      string    `json:"path"`
	ExpiresAt time.Time `json:"expiresAt"`
	TrackID   string    `json:"trackId"`
	// Format and Mime say what the URL will serve, and FormatSource how that
	// is known: "resolved" when the engine already resolved this track at this
	// quality (exact), "requested" when it is only the quality that was asked
	// for (the setting when q is absent), which the account's entitlement may
	// lower. Signing never calls Deezer.
	Format       string `json:"format"`
	Mime         string `json:"mime"`
	FormatSource string `json:"formatSource"`
}

// handleStreamURL signs a URL that plays one track without any header, for
// devices that fetch audio themselves (cast, DLNA, Sonos).
func (s *Server) handleStreamURL(r *http.Request, id websession.Identity) (any, error) {
	var req struct {
		TrackID string          `json:"trackId"`
		Q       json.RawMessage `json:"q"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	if !validStreamID(req.TrackID) {
		return nil, badRequest("invalid trackId")
	}
	// A URL signed while signed out of Deezer could not play anything.
	if !s.eng.AuthStatus().LoggedIn {
		return nil, &apiErr{status: http.StatusUnauthorized, code: webapi.ErrNotLoggedIn.Error()}
	}
	quality := -1
	qv := ""
	if raw := strings.TrimSpace(string(req.Q)); raw != "" && raw != "null" {
		var str string
		var num json.Number
		switch {
		case json.Unmarshal(req.Q, &str) == nil:
		case json.Unmarshal(req.Q, &num) == nil:
			str = num.String()
		default:
			return nil, badRequest("q must be 0, 1, 2, mp3_128, mp3_320 or flac")
		}
		q, err := parseQuality(str)
		if err != nil {
			return nil, err
		}
		if q >= 0 {
			quality, qv = q, strconv.Itoa(q)
		}
	}
	if quality < 0 {
		quality = s.eng.Settings().Quality
	}
	until := s.now().Add(s.cfg.StreamURLTTL).Truncate(time.Second)
	query := url.Values{}
	if qv != "" {
		query.Set("q", qv)
	}
	query.Set("exp", strconv.FormatInt(until.Unix(), 10))
	// The URL is bound to who signed it and dies with it: a token ("t"), or
	// the session of a joined device ("s"). One signed by the desktop UI is
	// bound to nothing but the signing key.
	session := ""
	if id.TokenID != "" {
		query.Set("t", id.TokenID)
	} else if id.SessionID != "" {
		session = id.SessionID
		query.Set("s", session)
	}
	query.Set("sig", s.tokens.signature(req.TrackID, qv, until.Unix(), id.TokenID, session))
	path := streamPathPrefix + req.TrackID + "?" + query.Encode()
	base := "http://" + r.Host
	if lan := s.lanInfo(); lan.Enabled {
		base = lan.URL
	}
	out := StreamURL{URL: base + path, Path: path, ExpiresAt: until.UTC(), TrackID: req.TrackID}
	if format, ok := s.eng.StreamCached(req.TrackID, quality); ok && format != "" {
		out.Format, out.Mime, out.FormatSource = format, mimeOf(format), "resolved"
	} else {
		out.Format, out.Mime = formatOf(quality)
		out.FormatSource = "requested"
	}
	return out, nil
}

// NowPlaying is the body of GET /api/now-playing: what a remote player needs
// to show for the track the engine is on.
type NowPlaying struct {
	State      string           `json:"state"`
	PositionMS int64            `json:"positionMs"`
	DurationMS int64            `json:"durationMs"`
	Track      *NowPlayingTrack `json:"track"`
}

// NowPlayingTrack is the display metadata of a track.
type NowPlayingTrack struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Artist     string `json:"artist"`
	Album      string `json:"album"`
	CoverURL   string `json:"coverUrl"`
	DurationMS int64  `json:"durationMs"`
}

func (s *Server) handleNowPlaying(*http.Request, websession.Identity) (any, error) {
	st := s.eng.PlayerState()
	out := NowPlaying{State: st.State, PositionMS: st.PositionMS, DurationMS: st.DurationMS}
	if st.Track == nil {
		return out, nil
	}
	// The engine's track is its own wire shape; read the display fields off it.
	b, err := json.Marshal(st.Track)
	if err != nil {
		return out, nil
	}
	var wire struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		ArtistLine string `json:"artistLine"`
		AlbumName  string `json:"albumName"`
		ArtworkURL string `json:"artworkUrl"`
		DurationMS int64  `json:"durationMs"`
	}
	if json.Unmarshal(b, &wire) != nil || wire.ID == "" {
		return out, nil
	}
	out.Track = &NowPlayingTrack{
		ID: wire.ID, Title: wire.Name, Artist: wire.ArtistLine, Album: wire.AlbumName,
		CoverURL: wire.ArtworkURL, DurationMS: wire.DurationMS,
	}
	return out, nil
}
