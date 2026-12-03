package webhost

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// Display metadata for callers that show a track, an album or a playlist
// without loading the page the web UI loads: an integration that browses
// media. Everything here is derived from engine calls that already exist and
// kept for metaTTL, so that a browse screen is not a call to Deezer per tile.
// A lookup the server does not hold is paid for from the caller's resolve
// budget (stream.go), like an unresolved stream.

const (
	metaTTL  = time.Minute
	metaKeep = 64
)

type metaEntry struct {
	v  any
	at time.Time
}

func (s *Server) cachedMeta(key string) (any, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.meta[key]
	if ok && s.now().Sub(e.at) >= metaTTL {
		delete(s.meta, key)
		ok = false
	}
	return e.v, ok
}

func (s *Server) storeMeta(key string, v any) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.meta == nil {
		s.meta = map[string]metaEntry{}
	}
	if len(s.meta) >= metaKeep {
		oldest := ""
		for k, e := range s.meta {
			if now.Sub(e.at) >= metaTTL {
				delete(s.meta, k)
			} else if oldest == "" || e.at.Before(s.meta[oldest].at) {
				oldest = k
			}
		}
		if len(s.meta) >= metaKeep {
			delete(s.meta, oldest)
		}
	}
	s.meta[key] = metaEntry{v: v, at: now}
}

// metaErr maps an engine failure to an answer without detail.
func (s *Server) metaErr(what string, err error) error {
	if errors.Is(err, webapi.ErrNotLoggedIn) {
		return &apiErr{status: http.StatusUnauthorized, code: webapi.ErrNotLoggedIn.Error()}
	}
	s.logf("web: %s: %s", what, webapi.Redact(err.Error()))
	return &apiErr{status: http.StatusBadGateway, code: "metadata_unavailable"}
}

// handleTrack serves GET /api/track/{id}: a NowPlayingTrack.
func (s *Server) handleTrack(r *http.Request, id websession.Identity) (any, error) {
	trackID := r.PathValue("id")
	if !validStreamID(trackID) {
		return nil, badRequest("invalid trackId")
	}
	t, ok := s.cachedTrack(trackID)
	if !ok {
		if !s.eng.AuthStatus().LoggedIn {
			return nil, &apiErr{status: http.StatusUnauthorized, code: webapi.ErrNotLoggedIn.Error()}
		}
		if err := s.spendResolve(id); err != nil {
			return nil, err
		}
		var err error
		t, err = s.eng.TrackInfo(trackID)
		if errors.Is(err, webapi.ErrNotLoggedIn) {
			return nil, s.metaErr("track lookup", err)
		}
		if err != nil || t.ID != trackID {
			if err != nil {
				s.logf("web: track lookup: %s", webapi.Redact(err.Error()))
			}
			return nil, notFound("no_such_track")
		}
		t = clipTrack(t)
		s.cacheTracks(t)
	}
	return NowPlayingTrack{
		ID: t.ID, Title: t.Title, Artist: t.Artist, Album: t.Album,
		CoverURL: t.CoverURL, DurationMS: int64(t.DurationSec) * 1000,
	}, nil
}

// Header is the body of GET /api/album/{id}/header and
// GET /api/playlist/{id}/header: what a tile or a page title shows.
type Header struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // "album" or "playlist"
	// Title is the album's name or the playlist's. Artist is the album's
	// artist (the one most of its tracks are by) or the playlist's owner.
	// For a playlist both come from the signed-in account's library and are
	// "" for a playlist that is not in it: the engine has no call that reads
	// the metadata of an arbitrary playlist.
	Title  string `json:"title"`
	Artist string `json:"artist"`
	// CoverURL is the album's cover, or the playlist's picture when it is in
	// the library and else the cover of its first track.
	CoverURL   string `json:"coverUrl"`
	TrackCount int    `json:"trackCount"`
	DurationMS int64  `json:"durationMs"` // sum over the tracks
}

type wireTracks struct {
	Tracks []struct {
		ArtistLine string `json:"artistLine"`
		AlbumName  string `json:"albumName"`
		ArtworkURL string `json:"artworkUrl"`
		DurationMS int64  `json:"durationMs"`
	} `json:"tracks"`
}

func (s *Server) handleHeader(kind string) endpoint {
	return func(r *http.Request, id websession.Identity) (any, error) {
		listID := r.PathValue("id")
		if !validStreamID(listID) {
			return nil, badRequest("invalid id")
		}
		key := kind + "\x00" + listID
		if v, ok := s.cachedMeta(key); ok {
			return v, nil
		}
		if !s.eng.AuthStatus().LoggedIn {
			return nil, &apiErr{status: http.StatusUnauthorized, code: webapi.ErrNotLoggedIn.Error()}
		}
		if err := s.spendResolve(id); err != nil {
			return nil, err
		}
		var res any
		var err error
		if kind == "album" {
			res, err = s.eng.AlbumTracks(listID)
		} else {
			res, err = s.eng.PlaylistTracks(listID)
		}
		if err != nil {
			return nil, s.metaErr(kind+" header", err)
		}
		var list wireTracks
		if b, err := json.Marshal(res); err != nil || json.Unmarshal(b, &list) != nil {
			return nil, &apiErr{status: http.StatusBadGateway, code: "metadata_unavailable"}
		}
		if len(list.Tracks) == 0 {
			return nil, notFound("no_such_" + kind)
		}
		h := Header{ID: listID, Kind: kind, TrackCount: len(list.Tracks), CoverURL: list.Tracks[0].ArtworkURL}
		by := map[string]int{}
		for _, t := range list.Tracks {
			h.DurationMS += t.DurationMS
			by[t.ArtistLine]++
		}
		if kind == "album" {
			h.Title = list.Tracks[0].AlbumName
			best := 0
			for _, t := range list.Tracks { // in track order, so ties go to the first
				if n := by[t.ArtistLine]; n > best {
					best, h.Artist = n, t.ArtistLine
				}
			}
		} else if lib, err := s.eng.Playlists(); err == nil {
			var mine struct {
				Playlists []struct {
					ID         string `json:"id"`
					Name       string `json:"name"`
					Owner      string `json:"owner"`
					ArtworkURL string `json:"artworkUrl"`
				} `json:"playlists"`
			}
			if b, err := json.Marshal(lib); err == nil && json.Unmarshal(b, &mine) == nil {
				for _, p := range mine.Playlists {
					if p.ID == listID {
						h.Title, h.Artist = p.Name, p.Owner
						if p.ArtworkURL != "" {
							h.CoverURL = p.ArtworkURL
						}
					}
				}
			}
		}
		h.Title, h.Artist = clip(h.Title, maxTitleLen), clip(h.Artist, maxArtistLen)
		s.storeMeta(key, h)
		return h, nil
	}
}

// handleSettings serves GET /api/settings. An integration does not get the
// two values that describe the owner's machine rather than the player: the
// download directory (a path, with the user name in it) and the audio device.
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	id, _ := websession.FromContext(r.Context())
	if id.Role != websession.RoleIntegration {
		s.api.ServeHTTP(w, r)
		return
	}
	var m map[string]any
	if b, err := json.Marshal(s.eng.Settings()); err != nil || json.Unmarshal(b, &m) != nil {
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	delete(m, "downloadDir")
	delete(m, "audioDevice")
	writeJSON(w, http.StatusOK, m)
}
