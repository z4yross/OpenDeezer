package webapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// maxBodyBytes bounds request bodies (a full queue of wire tracks fits easily).
const maxBodyBytes = 8 << 20

// Options configures a Handler.
type Options struct {
	// AllowedOrigins extends the Host/Origin guard beyond loopback names. See
	// NewGuard for the entry syntax. Ignored with NoGuard.
	AllowedOrigins []string
	// NoGuard leaves the Host/Origin Guard out. Set it only when the handler
	// is mounted behind another layer that authenticates every request and
	// enforces the Host and Origin rules itself (internal/webhost does, with
	// websession.Middleware); two guards with different rules would conflict.
	NoGuard bool
	// MaxEventStreams caps the concurrent GET /api/events streams; one more
	// is answered 503 with Retry-After. Default DefaultMaxEventStreams.
	MaxEventStreams int
	// ConnectEvents says whether an event stream request may carry the
	// "connect" event (the owner's devices, GET /api/connect). Nil: never.
	// The host passes the rule of the /api/connect routes, so that the
	// stream does not show what those routes would refuse.
	ConnectEvents func(r *http.Request) bool
	// BodyFor returns what rewrites the JSON a caller is sent (the answer of
	// a route, GET /api/state and every event of the stream), or nil to send
	// it as it is. It is asked once per request, and for an event stream the
	// rewrite runs on every event. A rewrite that fails is a 500, and an
	// event that is not sent. The host uses it to keep from some callers what
	// the engine has no way to leave out (internal/webhost: the names of the
	// Family members, for everybody but the desktop UI).
	BodyFor func(r *http.Request) func(body []byte) ([]byte, error)
	// Logf receives server-side diagnostics (the detail of errors answered with
	// a generic 500). Arguments are already redacted. Defaults to log.Printf.
	Logf func(format string, args ...any)
}

// DefaultMaxEventStreams is the default cap on concurrent event streams.
const DefaultMaxEventStreams = 64

// Handler is the /api/... http.Handler. Mount it at the server root (or under
// any mux that forwards /api/ to it); every route it serves starts with /api/.
type Handler struct {
	eng  Engine
	root http.Handler
	mux  *http.ServeMux
	logf func(format string, args ...any)

	maxSubs       int
	connectEvents func(r *http.Request) bool
	bodyFor       func(r *http.Request) func(body []byte) ([]byte, error)
	subMu         sync.Mutex
	subs          map[chan struct{}]struct{}
}

// New builds the API handler around eng, wrapped in the Host/Origin guard
// unless Options.NoGuard is set.
func New(eng Engine, opts Options) *Handler {
	h := &Handler{eng: eng, mux: http.NewServeMux(), subs: map[chan struct{}]struct{}{}, logf: opts.Logf, connectEvents: opts.ConnectEvents, bodyFor: opts.BodyFor}
	if h.logf == nil {
		h.logf = log.Printf
	}
	if h.maxSubs = opts.MaxEventStreams; h.maxSubs <= 0 {
		h.maxSubs = DefaultMaxEventStreams
	}
	h.routes()
	h.root = h.mux
	if !opts.NoGuard {
		h.root = NewGuard(opts.AllowedOrigins).Wrap(h.mux)
	}
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.root.ServeHTTP(w, r) }

// endpoint is a route body: it returns the JSON value to send (nil means
// {"ok":true}) or an error mapped by writeEngineError.
type endpoint func(r *http.Request) (any, error)

func (h *Handler) handle(pattern string, fn endpoint) {
	h.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		v, err := fn(r)
		if err != nil {
			h.writeEngineError(w, r, err)
			return
		}
		if v == nil {
			v = map[string]bool{"ok": true}
		}
		if rewrite := h.rewriteFor(r); rewrite != nil {
			b, err := json.Marshal(v)
			if err == nil {
				b, err = rewrite(b)
			}
			if err != nil {
				writeError(w, http.StatusInternalServerError, "could not encode response")
				return
			}
			writeBody(w, http.StatusOK, b)
			return
		}
		writeJSON(w, http.StatusOK, v)
	})
}

// rewriteFor is Options.BodyFor for r, nil when the body goes out as it is.
func (h *Handler) rewriteFor(r *http.Request) func([]byte) ([]byte, error) {
	if h.bodyFor == nil {
		return nil
	}
	return h.bodyFor(r)
}

// player registers a player command that answers with the fresh PlayerState.
func (h *Handler) player(pattern string, fn func(r *http.Request) error) {
	h.handle(pattern, func(r *http.Request) (any, error) {
		if err := fn(r); err != nil {
			return nil, err
		}
		return h.eng.PlayerState(), nil
	})
}

// queue registers a queue mutation that answers with the fresh queue.
func (h *Handler) queue(pattern string, fn func(r *http.Request) error) {
	h.handle(pattern, func(r *http.Request) (any, error) {
		if err := fn(r); err != nil {
			return nil, err
		}
		return h.eng.Queue()
	})
}

func (h *Handler) routes() {
	e := h.eng

	// ---- auth ----
	h.handle("GET /api/auth/status", func(*http.Request) (any, error) { return e.AuthStatus(), nil })
	h.handle("POST /api/auth/login", func(r *http.Request) (any, error) {
		var req struct {
			ARL string `json:"arl"`
		}
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		arl := strings.TrimSpace(req.ARL)
		if arl == "" {
			return nil, BadRequestf("arl is required")
		}
		if err := e.Login(arl); err != nil {
			return nil, err
		}
		return e.AuthStatus(), nil
	})
	h.handle("POST /api/auth/logout", func(*http.Request) (any, error) {
		if err := e.Logout(); err != nil {
			return nil, err
		}
		return e.AuthStatus(), nil
	})
	// Deezer Family profiles. The web host serves these two to the computer's
	// own UI only (webhost: local_only).
	h.handle("GET /api/auth/profiles", func(*http.Request) (any, error) { return e.Profiles() })
	h.handle("POST /api/auth/profile", func(r *http.Request) (any, error) {
		var req struct {
			ID string `json:"id"`
		}
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		if !validID(req.ID) {
			return nil, BadRequestf("id is required")
		}
		if err := e.SwitchProfile(req.ID); err != nil {
			return nil, err
		}
		return e.AuthStatus(), nil
	})

	// ---- browse ----
	h.handle("GET /api/home", func(*http.Request) (any, error) { return e.Home() })
	h.handle("GET /api/flow", func(*http.Request) (any, error) { return e.Flow() })
	h.handle("GET /api/charts", func(*http.Request) (any, error) { return e.Charts() })
	h.handle("GET /api/search", func(r *http.Request) (any, error) {
		q, err := query(r)
		if err != nil {
			return nil, err
		}
		return e.Search(q)
	})
	h.handle("GET /api/search/podcasts", func(r *http.Request) (any, error) {
		q, err := query(r)
		if err != nil {
			return nil, err
		}
		return e.SearchPodcasts(q)
	})
	byID := func(pattern string, fn func(id string) (any, error)) {
		h.handle(pattern, func(r *http.Request) (any, error) {
			id, err := pathID(r, "id")
			if err != nil {
				return nil, err
			}
			return fn(id)
		})
	}
	byID("GET /api/album/{id}", e.AlbumTracks)
	byID("GET /api/playlist/{id}", e.PlaylistTracks)
	byID("GET /api/artist/{id}", e.Artist)
	byID("GET /api/artist/{id}/top", e.ArtistTop)
	byID("GET /api/mix/track/{id}", e.TrackMix)
	byID("GET /api/mix/artist/{id}", e.ArtistMix)
	byID("GET /api/podcast/{id}", e.Podcast)
	byID("GET /api/podcast/{id}/episodes", e.PodcastEpisodes)
	byID("GET /api/lyrics/{id}", e.Lyrics)

	// ---- library ----
	h.handle("GET /api/library/tracks", func(*http.Request) (any, error) { return e.Favorites() })
	h.handle("GET /api/library/track-ids", func(*http.Request) (any, error) { return e.FavoriteIDs() })
	h.handle("GET /api/library/playlists", func(*http.Request) (any, error) { return e.Playlists() })
	favorite := func(liked bool) endpoint {
		return func(r *http.Request) (any, error) {
			id, err := pathID(r, "id")
			if err != nil {
				return nil, err
			}
			return nil, e.SetFavorite(id, liked)
		}
	}
	h.handle("PUT /api/library/tracks/{id}", favorite(true))
	h.handle("DELETE /api/library/tracks/{id}", favorite(false))

	// ---- podcasts: followed shows, chart, latest episodes, progress ----
	h.handle("GET /api/library/podcasts", func(*http.Request) (any, error) { return e.FollowedPodcasts() })
	follow := func(on bool) endpoint {
		return func(r *http.Request) (any, error) {
			id, err := pathID(r, "id")
			if err != nil {
				return nil, err
			}
			return nil, e.SetPodcastFollowed(id, on)
		}
	}
	h.handle("PUT /api/library/podcasts/{id}", follow(true))
	h.handle("DELETE /api/library/podcasts/{id}", follow(false))
	h.handle("GET /api/podcasts/popular", func(*http.Request) (any, error) { return e.PopularPodcasts() })
	h.handle("GET /api/podcasts/latest", func(*http.Request) (any, error) { return e.LatestPodcastEpisodes() })
	h.handle("GET /api/podcasts/progress", func(*http.Request) (any, error) { return e.PodcastProgress() })
	h.handle("GET /api/podcasts/marks", func(*http.Request) (any, error) { return e.PodcastMarks() })
	h.handle("GET /api/podcasts/next-up", func(r *http.Request) (any, error) { return e.PodcastNextUp(r.Context()) })
	played := func(on bool) endpoint {
		return func(r *http.Request) (any, error) {
			id, err := pathID(r, "id")
			if err != nil {
				return nil, err
			}
			return nil, e.SetEpisodePlayed(id, on)
		}
	}
	h.handle("PUT /api/podcasts/episodes/{id}/played", played(true))
	h.handle("DELETE /api/podcasts/episodes/{id}/played", played(false))

	title := func(r *http.Request) (string, error) {
		var req struct {
			Title string `json:"title"`
		}
		if err := decode(r, &req); err != nil {
			return "", err
		}
		t := strings.TrimSpace(req.Title)
		if t == "" {
			return "", BadRequestf("title is required")
		}
		return t, nil
	}
	h.handle("POST /api/playlists", func(r *http.Request) (any, error) {
		t, err := title(r)
		if err != nil {
			return nil, err
		}
		return e.CreatePlaylist(t)
	})
	h.handle("PATCH /api/playlists/{id}", func(r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		t, err := title(r)
		if err != nil {
			return nil, err
		}
		return nil, e.RenamePlaylist(id, t)
	})
	h.handle("DELETE /api/playlists/{id}", func(r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return nil, e.DeletePlaylist(id)
	})
	playlistTrack := func(present bool) endpoint {
		return func(r *http.Request) (any, error) {
			id, err := pathID(r, "id")
			if err != nil {
				return nil, err
			}
			tid, err := pathID(r, "trackId")
			if err != nil {
				return nil, err
			}
			return nil, e.SetPlaylistTrack(id, tid, present)
		}
	}
	h.handle("PUT /api/playlists/{id}/tracks/{trackId}", playlistTrack(true))
	h.handle("DELETE /api/playlists/{id}/tracks/{trackId}", playlistTrack(false))

	// ---- history ----
	h.handle("GET /api/history", func(r *http.Request) (any, error) {
		n, err := intParam(r, "limit", 50, 0, 5000)
		if err != nil {
			return nil, err
		}
		return e.HistoryRecent(n)
	})
	h.handle("GET /api/history/stats", func(r *http.Request) (any, error) {
		n, err := intParam(r, "days", 0, 0, 36500)
		if err != nil {
			return nil, err
		}
		return e.HistoryStats(n)
	})

	// ---- downloads ----
	h.handle("POST /api/downloads/{kind}/{id}", func(r *http.Request) (any, error) {
		kind := r.PathValue("kind")
		switch kind {
		case "track", "album", "playlist", "offline":
		default:
			return nil, BadRequestf("unknown download kind %q", kind)
		}
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return e.Download(kind, id)
	})

	// ---- player ----
	h.handle("GET /api/player", func(*http.Request) (any, error) { return e.PlayerState(), nil })
	h.player("POST /api/player/play", func(r *http.Request) error {
		var req PlayRequest
		if err := decode(r, &req); err != nil {
			return err
		}
		if n := req.sources(); n != 1 {
			return BadRequestf("exactly one of trackId, albumId, playlistId, episodeId, mixTrackId, mixArtistId, mixId, flow, tracks is required (got %d)", n)
		}
		if err := req.checkQueueOnly(); err != nil {
			return err
		}
		if req.Index < 0 {
			return BadRequestf("index must be >= 0")
		}
		for name, id := range req.ids() {
			if id != "" && !validID(id) {
				return BadRequestf("invalid %s", name)
			}
		}
		if len(req.Tracks) > 0 {
			n, err := trackCount(req.Tracks, false)
			if err != nil {
				return err
			}
			if req.Index >= n {
				return BadRequestf("index %d out of range (%d tracks)", req.Index, n)
			}
		}
		return e.Play(req)
	})
	simple := func(fn func() error) func(*http.Request) error {
		return func(*http.Request) error { return fn() }
	}
	h.player("POST /api/player/pause", simple(e.Pause))
	h.player("POST /api/player/resume", simple(e.Resume))
	h.player("POST /api/player/toggle", simple(e.TogglePause))
	h.player("POST /api/player/stop", simple(e.Stop))
	h.player("POST /api/player/next", simple(e.Next))
	h.player("POST /api/player/prev", simple(e.Prev))
	h.player("POST /api/player/seek", func(r *http.Request) error {
		var req struct {
			PositionMS *int64 `json:"positionMs"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		if req.PositionMS == nil || *req.PositionMS < 0 {
			return BadRequestf("positionMs must be >= 0")
		}
		return e.SeekTo(*req.PositionMS)
	})
	h.player("POST /api/player/volume", func(r *http.Request) error {
		var req struct {
			Volume *float64 `json:"volume"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		if req.Volume == nil || *req.Volume < 0 || *req.Volume > 1 {
			return BadRequestf("volume must be between 0 and 1")
		}
		return e.SetVolume(*req.Volume)
	})
	h.player("POST /api/player/shuffle", func(r *http.Request) error {
		var req struct {
			On *bool `json:"on"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		if req.On == nil {
			return BadRequestf("on is required")
		}
		e.SetShuffle(*req.On)
		return nil
	})
	h.player("POST /api/player/repeat", func(r *http.Request) error {
		var req struct {
			Mode string `json:"mode"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		switch req.Mode {
		case "off", "all", "one":
		default:
			return BadRequestf(`mode must be "off", "all" or "one"`)
		}
		e.SetRepeat(req.Mode)
		return nil
	})
	h.player("POST /api/player/sleep", func(r *http.Request) error {
		var req struct {
			Minutes    int  `json:"minutes"`
			EndOfTrack bool `json:"endOfTrack"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		if !req.EndOfTrack && (req.Minutes <= 0 || req.Minutes > 24*60) {
			return BadRequestf("minutes must be between 1 and 1440 unless endOfTrack is set")
		}
		return e.SetSleepTimer(req.Minutes, req.EndOfTrack)
	})
	h.player("DELETE /api/player/sleep", simple(e.CancelSleepTimer))

	// ---- queue ----
	h.handle("GET /api/queue", func(*http.Request) (any, error) { return e.Queue() })
	h.queue("PUT /api/queue", func(r *http.Request) error {
		var req struct {
			Tracks json.RawMessage `json:"tracks"`
			Index  int             `json:"index"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		if req.Index < 0 {
			return BadRequestf("index must be >= 0")
		}
		// tracks must be a real array: a missing or null value would otherwise
		// silently wipe the queue (DELETE /api/queue is the way to clear it).
		n, err := trackCount(req.Tracks, false)
		if err != nil {
			return err
		}
		if (n == 0 && req.Index != 0) || (n > 0 && req.Index >= n) {
			return BadRequestf("index %d out of range (%d tracks)", req.Index, n)
		}
		return e.QueueSet(req.Tracks, req.Index)
	})
	h.queue("DELETE /api/queue", func(*http.Request) error { return e.QueueClear() })
	h.queue("POST /api/queue/add", func(r *http.Request) error {
		var req QueueAddRequest
		if err := decode(r, &req); err != nil {
			return err
		}
		hasTracks := len(req.Tracks) > 0 && string(bytes.TrimSpace(req.Tracks)) != "null"
		if (req.TrackID == "") == !hasTracks {
			return BadRequestf("exactly one of trackId or tracks is required")
		}
		if req.TrackID != "" && !validID(req.TrackID) {
			return BadRequestf("invalid trackId")
		}
		if req.Next && req.Request {
			return BadRequestf("next and request exclude each other")
		}
		if hasTracks {
			n, err := trackCount(req.Tracks, true)
			if err != nil {
				return err
			}
			if n == 0 {
				return BadRequestf("tracks is empty")
			}
		}
		return e.QueueAdd(req)
	})
	index := func(r *http.Request) (int, error) {
		var req struct {
			Index *int `json:"index"`
		}
		if err := decode(r, &req); err != nil {
			return 0, err
		}
		if req.Index == nil || *req.Index < 0 {
			return 0, BadRequestf("index must be >= 0")
		}
		return *req.Index, nil
	}
	h.queue("POST /api/queue/remove", func(r *http.Request) error {
		i, err := index(r)
		if err != nil {
			return err
		}
		return e.QueueRemove(i)
	})
	h.queue("POST /api/queue/jump", func(r *http.Request) error {
		i, err := index(r)
		if err != nil {
			return err
		}
		return e.QueueJump(i)
	})
	h.queue("POST /api/queue/move", func(r *http.Request) error {
		var req struct {
			From *int `json:"from"`
			To   *int `json:"to"`
		}
		if err := decode(r, &req); err != nil {
			return err
		}
		if req.From == nil || req.To == nil || *req.From < 0 || *req.To < 0 {
			return BadRequestf("from and to must be >= 0")
		}
		return e.QueueMove(*req.From, *req.To)
	})
	h.handle("POST /api/queue/step", func(r *http.Request) (any, error) {
		var req struct {
			To string `json:"to"`
		}
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		switch req.To {
		case StepNext, StepPrev, StepNextUnheard:
		default:
			return nil, BadRequestf("to must be next, prev or next-unheard")
		}
		return e.QueueStep(req.To)
	})
	h.handle("POST /api/queue/more", func(*http.Request) (any, error) {
		res, err := e.QueueMore()
		if err != nil {
			return nil, err
		}
		if res.Queue, err = e.Queue(); err != nil {
			return nil, err
		}
		return res, nil
	})

	// ---- blocklist ("not for me": tracks, artists, genres) ----
	h.handle("GET /api/blocklist", func(*http.Request) (any, error) { return e.Blocklist() })
	h.handle("POST /api/blocklist", func(r *http.Request) (any, error) {
		var req BlockAddRequest
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		if !validBlockKind(req.Kind) {
			return nil, BadRequestf(`kind must be "track", "artist" or "genre"`)
		}
		if !validID(req.ID) {
			return nil, BadRequestf("invalid id")
		}
		req.Name = strings.TrimSpace(req.Name)
		if len([]rune(req.Name)) > MaxBlockNameLen {
			return nil, BadRequestf("name is too long (%d characters at most)", MaxBlockNameLen)
		}
		req.Subtitle = strings.TrimSpace(req.Subtitle)
		if len([]rune(req.Subtitle)) > MaxBlockNameLen {
			return nil, BadRequestf("subtitle is too long (%d characters at most)", MaxBlockNameLen)
		}
		if req.Image = strings.TrimSpace(req.Image); len(req.Image) > MaxBlockImageLen {
			return nil, BadRequestf("image is too long (%d characters at most)", MaxBlockImageLen)
		}
		return e.BlocklistAdd(req)
	})
	blockEntry := func(r *http.Request) (kind, id string, err error) {
		if kind = r.PathValue("kind"); !validBlockKind(kind) {
			return "", "", BadRequestf(`kind must be "track", "artist" or "genre"`)
		}
		id, err = pathID(r, "id")
		return kind, id, err
	}
	enabled := func(r *http.Request) (kind string, on bool, err error) {
		var req struct {
			Kind    string `json:"kind"`
			Enabled *bool  `json:"enabled"`
		}
		if err := decode(r, &req); err != nil {
			return "", false, err
		}
		if req.Enabled == nil {
			return "", false, BadRequestf("enabled is required")
		}
		return req.Kind, *req.Enabled, nil
	}
	h.handle("DELETE /api/blocklist/{kind}/{id}", func(r *http.Request) (any, error) {
		kind, id, err := blockEntry(r)
		if err != nil {
			return nil, err
		}
		return e.BlocklistRemove(kind, id)
	})
	h.handle("PATCH /api/blocklist/{kind}/{id}", func(r *http.Request) (any, error) {
		kind, id, err := blockEntry(r)
		if err != nil {
			return nil, err
		}
		_, on, err := enabled(r)
		if err != nil {
			return nil, err
		}
		return e.BlocklistSetEnabled(kind, id, on)
	})
	h.handle("PATCH /api/blocklist", func(r *http.Request) (any, error) {
		kind, on, err := enabled(r)
		if err != nil {
			return nil, err
		}
		if kind != "" && !validBlockKind(kind) {
			return nil, BadRequestf(`kind must be "track", "artist", "genre" or left out`)
		}
		return e.BlocklistSetAllEnabled(kind, on)
	})
	h.handle("GET /api/blocklist/genres", func(*http.Request) (any, error) {
		genres, err := e.BlocklistGenres()
		if err != nil {
			return nil, err
		}
		if genres == nil {
			genres = []BlockGenre{}
		}
		return map[string]any{"genres": genres}, nil
	})
	h.handle("GET /api/blocklist/options/{trackId}", func(r *http.Request) (any, error) {
		id, err := pathID(r, "trackId")
		if err != nil {
			return nil, err
		}
		return e.BlocklistOptions(id)
	})
	h.handle("POST /api/blocklist/check", func(r *http.Request) (any, error) {
		var req struct {
			TrackIDs []string `json:"trackIds"`
		}
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		if len(req.TrackIDs) > MaxBlockCheckIDs {
			return nil, BadRequestf("at most %d trackIds", MaxBlockCheckIDs)
		}
		for i, id := range req.TrackIDs {
			if !validID(id) {
				return nil, BadRequestf("trackIds[%d]: invalid id", i)
			}
		}
		blocked, err := e.BlocklistCheck(req.TrackIDs)
		if err != nil {
			return nil, err
		}
		if blocked == nil {
			blocked = []string{}
		}
		return map[string]any{"blocked": blocked}, nil
	})

	// ---- versions (which recording of a song Flow and the mixes send) ----
	h.handle("GET /api/versions", func(*http.Request) (any, error) { return e.Versions() })
	h.handle("POST /api/versions", func(r *http.Request) (any, error) {
		var req VersionAddRequest
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		if !validVersionMode(req.Mode) {
			return nil, BadRequestf(`mode must be "prefer" or "noCovers"`)
		}
		if !validID(req.TrackID) {
			return nil, BadRequestf("invalid trackId")
		}
		if req.PreferID != "" && !validID(req.PreferID) {
			return nil, BadRequestf("invalid preferId")
		}
		if req.Mode == "noCovers" && req.PreferID != "" {
			return nil, BadRequestf(`preferId goes with mode "prefer" only`)
		}
		switch req.Replace {
		case "", ReplaceEngine, ReplaceAnswer:
		default:
			return nil, BadRequestf(`replace must be "engine" or "answer"`)
		}
		return e.VersionsAdd(req)
	})
	h.handle("PATCH /api/versions/{id}", func(r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		if err := decode(r, &req); err != nil {
			return nil, err
		}
		if req.Enabled == nil {
			return nil, BadRequestf("enabled is required")
		}
		return e.VersionsSetEnabled(id, *req.Enabled)
	})
	h.handle("DELETE /api/versions/{id}", func(r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return e.VersionsRemove(id)
	})
	h.handle("GET /api/tracks/{id}/versions", func(r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		with := true
		switch r.URL.Query().Get("candidates") {
		case "", "1", "true":
		case "0", "false":
			with = false
		default:
			return nil, BadRequestf("candidates must be 0 or 1")
		}
		return e.TrackVersions(id, with)
	})

	// ---- album facts (release date, label, genres, a Wikipedia line) ----
	h.handle("GET /api/tracks/{id}/album-facts", h.albumFacts)

	// ---- audio + settings ----
	h.handle("GET /api/audio/devices", func(*http.Request) (any, error) { return e.AudioDevices() })
	h.handle("GET /api/settings", func(*http.Request) (any, error) { return e.Settings(), nil })
	h.handle("PATCH /api/settings", func(r *http.Request) (any, error) {
		var patch SettingsPatch
		if err := decode(r, &patch); err != nil {
			return nil, err
		}
		// Validate the whole patch before the engine sees any of it.
		if err := patch.Validate(); err != nil {
			return nil, err
		}
		if err := e.UpdateSettings(patch); err != nil {
			return nil, err
		}
		return e.Settings(), nil
	})
	h.handle("GET /api/eq", func(*http.Request) (any, error) { return e.EQ() })
	h.handle("PATCH /api/eq", func(r *http.Request) (any, error) {
		var patch json.RawMessage
		if err := decode(r, &patch); err != nil {
			return nil, err
		}
		if err := e.SetEQ(patch); err != nil {
			return nil, err
		}
		return e.EQ()
	})
	h.handle("GET /api/discord", h.discordGet)
	h.handle("PATCH /api/discord", h.discordPatch)
	h.handle("GET /api/ambient", h.ambientGet)
	h.handle("PATCH /api/ambient", h.ambientPatch)

	// ---- varied Flow, private mode, Spotify import (flowmix.go; the web
	// host serves these to the desktop UI only) ----
	h.mixRoutes()

	// ---- podcast episodes as YouTube videos (podcastvideo.go; the web host
	// serves these to the desktop UI only) ----
	h.podcastVideoRoutes()

	// ---- Connect: the owner's other devices (connect.go; the web host
	// serves these to the desktop UI only) ----
	h.handle("GET /api/connect", h.connectGet)
	h.handle("PATCH /api/connect", h.connectPatch)
	h.handle("POST /api/connect/reset", h.connectAction(func(c Connect, _ *http.Request) error { return c.ConnectReset() }))
	h.handle("POST /api/connect/join", h.connectAction(func(c Connect, _ *http.Request) error { return c.ConnectJoin() }))
	h.handle("DELETE /api/connect/join", h.connectAction(func(c Connect, _ *http.Request) error { c.ConnectJoinCancel(); return nil }))
	h.handle("POST /api/connect/requests/{id}", h.connectApprove)
	h.handle("DELETE /api/connect/requests/{id}", h.connectReject)
	h.handle("POST /api/connect/devices/{id}/command", h.connectCommand)
	h.handle("GET /api/connect/devices/{id}/queue", h.connectQueue)
	h.handle("POST /api/connect/transfer", h.connectTransfer)
	h.handle("GET /api/connect/devices/{id}/invite", h.connectInvite(http.MethodGet))
	h.handle("POST /api/connect/devices/{id}/invite", h.connectInvite(http.MethodPost))
	h.handle("DELETE /api/connect/devices/{id}/invite", h.connectInvite(http.MethodDelete))

	// ---- misc ----
	h.handle("GET /api/version", func(*http.Request) (any, error) {
		return map[string]string{"version": e.Version()}, nil
	})
	h.handle("GET /api/update", func(*http.Request) (any, error) { return e.CheckUpdate() })
	h.mux.HandleFunc("GET /api/events", h.handleEvents)
	h.mux.HandleFunc("GET /api/state", h.handleState)

	// JSON 404 for everything else, including a known path with the wrong method.
	h.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "no such endpoint: "+r.Method+" "+r.URL.Path)
	})
}

// ---- request helpers ----

// decode reads a JSON request body into v.
func decode(r *http.Request, v any) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBodyBytes))
	if err != nil {
		return BadRequestf("request body too large or unreadable")
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return BadRequestf("a JSON body is required")
	}
	if err := json.Unmarshal(body, v); err != nil {
		// Never echo the body or the decoder's excerpt of it: a malformed login
		// request would leak the ARL into the response.
		return BadRequestf("malformed JSON body")
	}
	return nil
}

// validID accepts Deezer ids: digits, optionally negative (user uploads), plus
// the alphanumerics some catalogue ids use.
func validID(id string) bool {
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

// trackCount validates a tracks payload and returns how many tracks it holds.
// It must be a JSON array of track objects (or, when allowObject is set, a
// single track object), each with a valid id. Missing, null and non-array
// values are rejected.
func trackCount(raw json.RawMessage, allowObject bool) (int, error) {
	type ref struct {
		ID string `json:"id"`
	}
	var refs []ref
	trimmed := bytes.TrimSpace(raw)
	switch {
	case bytes.HasPrefix(trimmed, []byte("[")):
		if json.Unmarshal(trimmed, &refs) != nil {
			return 0, BadRequestf("tracks must be an array of track objects")
		}
	case allowObject && bytes.HasPrefix(trimmed, []byte("{")):
		var one ref
		if json.Unmarshal(trimmed, &one) != nil {
			return 0, BadRequestf("tracks must be a track object or an array of them")
		}
		refs = []ref{one}
	case allowObject:
		return 0, BadRequestf("tracks must be a track object or an array of them")
	default:
		return 0, BadRequestf("tracks must be an array of track objects")
	}
	for i, t := range refs {
		if !validID(t.ID) {
			return 0, BadRequestf("tracks[%d]: missing or invalid id", i)
		}
	}
	return len(refs), nil
}

func pathID(r *http.Request, name string) (string, error) {
	id := r.PathValue(name)
	if !validID(id) {
		return "", BadRequestf("invalid %s", name)
	}
	return id, nil
}

func query(r *http.Request) (string, error) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		return "", BadRequestf("query parameter q is required")
	}
	if len(q) > 500 {
		return "", BadRequestf("query too long")
	}
	return q, nil
}

func intParam(r *http.Request, name string, def, min, max int) (int, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min || n > max {
		return 0, BadRequestf("%s must be an integer between %d and %d", name, min, max)
	}
	return n, nil
}

// ---- response helpers ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"error":"could not encode response"}`)
	}
	writeBody(w, status, b)
}

// writeBody sends b, which is JSON already.
func writeBody(w http.ResponseWriter, status int, b []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// internalErrorMsg is the only thing a client learns about an unclassified
// engine failure. The detail can carry upstream URLs (a transport error from
// the Deezer client includes the request URL with its api_token), so it goes
// to the server log only, redacted.
const internalErrorMsg = "internal error"

var (
	redactQuery  = regexp.MustCompile(`\?[^\s"'<>\\]*`)
	redactSecret = regexp.MustCompile(`(?i)\b(api_token|arl|sid|token|license_token|checkform)=[^&\s"'<>\\]+`)
)

// Redact strips URL query strings and well-known credential parameters from s
// so it is safe to write to a log.
func Redact(s string) string {
	s = redactQuery.ReplaceAllString(s, "?<redacted>")
	return redactSecret.ReplaceAllString(s, "$1=<redacted>")
}

// writeEngineError maps an engine error to a status + {"error":...} body:
// ErrNotLoggedIn 401, StatusError its code, LoginError by kind (with "kind").
// Anything else is a 500 with a generic message; its detail is logged
// server-side with query strings redacted and never sent to the client.
func (h *Handler) writeEngineError(w http.ResponseWriter, r *http.Request, err error) {
	var le *LoginError
	var se *StatusError
	switch {
	case errors.As(err, &le):
		status := http.StatusBadGateway
		switch le.Kind {
		case LoginExpired:
			status = http.StatusUnauthorized
		case LoginNetwork:
			status = http.StatusServiceUnavailable
		}
		writeJSON(w, status, map[string]string{"error": le.Msg, "kind": le.Kind})
	case errors.Is(err, ErrNotLoggedIn):
		writeError(w, http.StatusUnauthorized, ErrNotLoggedIn.Error())
	case errors.As(err, &se):
		writeError(w, se.Code, se.Error())
	default:
		h.logf("web api: %s %s: %s", r.Method, r.URL.Path, Redact(err.Error()))
		writeError(w, http.StatusInternalServerError, internalErrorMsg)
	}
}
