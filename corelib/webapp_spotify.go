//go:build webapp

package main

// "Import from Spotify" (/api/spotify/...): one sign-in with Spotify (OAuth
// Authorization Code with PKCE, a public client without a secret), one read
// of the listener's top artists, top tracks and recently saved tracks, a
// match of each on Deezer, and the result stored as suggested seeds lanes of
// the varied Flow (flowmix.Import). See internal/spotify.
//
// The access token lives in the import goroutine only and is dropped when it
// ends; the refresh token is never read. Nothing about the sign-in (code,
// verifier, state, token) is ever part of an answer, and the routes are the
// desktop UI's only (webhost: local_only).
//
// The redirect URI registered with the Spotify app is fixed:
// http://127.0.0.1:7655/api/spotify/callback. An engine listening on another
// port cannot receive it, so the import refuses to start there and says so.

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/flowmix"
	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/spotify"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

var _ webapi.SpotifyImport = (*webEngine)(nil)

const (
	spotifyPort        = 7655
	spotifyRedirectURI = "http://127.0.0.1:7655/api/spotify/callback"
	// spotifySignInMax: how long a started sign-in may take.
	spotifySignInMax = 10 * time.Minute
	// spotifyImportMax bounds the whole read and match.
	spotifyImportMax = 5 * time.Minute
	// spotifyRESTGap paces the Deezer public API calls of the match (its
	// quota is 50 requests per 5 s).
	spotifyRESTGap = 120 * time.Millisecond
)

// Spotify import states (webapi.SpotifyStatus.State).
const (
	spotifyIdle    = "idle"
	spotifyWaiting = "waiting"
	spotifyRunning = "running"
	spotifyDone    = "done"
	spotifyError   = "error"
)

var (
	// servePort is the loopback port the web server listens on.
	servePort atomic.Int32

	spot struct {
		mu       sync.Mutex
		state    string
		oauth    string // the state parameter of the pending sign-in
		verifier string
		started  time.Time
		userID   string // the Deezer user the import was started for
		done     int
		total    int
		err      string
		cancel   context.CancelFunc
		gen      int
	}

	// The two network steps, variables so tests need no network.
	spotifyExchange = func(ctx context.Context, clientID, code, verifier string) (spotify.Token, error) {
		return spotify.Exchange(ctx, nil, clientID, code, spotifyRedirectURI, verifier)
	}
	spotifyReadTaste = func(ctx context.Context, tok spotify.Token) (spotify.Taste, error) {
		return (&spotify.API{Token: tok}).ReadTaste(ctx)
	}
	spotifyDeezer = func(c *deezer.Client) spotify.Deezer { return &spotifyDeezerAdapter{c: c} }

	spotifyNow = time.Now
)

func spotifyStatusLocked() webapi.SpotifyStatus {
	st := webapi.SpotifyStatus{
		Configured: config.LoadSpotifyClientID() != "", State: spot.state,
		Done: spot.done, Total: spot.total, Error: spot.err, RedirectURI: spotifyRedirectURI,
	}
	if st.State == "" {
		st.State = spotifyIdle
	}
	if st.State == spotifyWaiting && spotifyNow().Sub(spot.started) > spotifySignInMax {
		st.State = spotifyIdle
	}
	return st
}

// SpotifyStatus answers GET /api/spotify/import.
func (e *webEngine) SpotifyStatus() webapi.SpotifyStatus {
	spot.mu.Lock()
	defer spot.mu.Unlock()
	return spotifyStatusLocked()
}

// SpotifyStart answers POST /api/spotify/import: it opens a sign-in and
// returns the Spotify page to show.
func (e *webEngine) SpotifyStart() (webapi.SpotifyStart, error) {
	c, err := session()
	if err != nil {
		return webapi.SpotifyStart{}, err
	}
	clientID := config.LoadSpotifyClientID()
	if clientID == "" {
		return webapi.SpotifyStart{}, &webapi.StatusError{Code: http.StatusNotImplemented,
			Err: errors.New("no Spotify client id is configured")}
	}
	if p := int(servePort.Load()); p != spotifyPort {
		return webapi.SpotifyStart{}, &webapi.StatusError{Code: http.StatusConflict,
			Err: errors.New("Spotify sends you back to 127.0.0.1:" + strconv.Itoa(spotifyPort) +
				", but OpenDeezer is running on port " + strconv.Itoa(p) +
				". Start OpenDeezer on port " + strconv.Itoa(spotifyPort) + " (--port " + strconv.Itoa(spotifyPort) + ") to import.")}
	}
	spot.mu.Lock()
	defer spot.mu.Unlock()
	if spot.state == spotifyRunning {
		return webapi.SpotifyStart{}, &webapi.StatusError{Code: http.StatusConflict, Err: errors.New("an import is already running")}
	}
	spot.oauth, spot.verifier = spotify.NewState(), spotify.NewVerifier()
	spot.state, spot.started, spot.userID = spotifyWaiting, spotifyNow(), c.UserID()
	spot.done, spot.total, spot.err = 0, 0, ""
	return webapi.SpotifyStart{AuthorizeURL: spotify.AuthorizeURL(clientID, spotifyRedirectURI, spot.oauth, spot.verifier)}, nil
}

// SpotifyCancel answers DELETE /api/spotify/import.
func (e *webEngine) SpotifyCancel() {
	spot.mu.Lock()
	defer spot.mu.Unlock()
	if spot.cancel != nil {
		spot.cancel()
		spot.cancel = nil
	}
	spot.gen++
	spot.state, spot.oauth, spot.verifier, spot.userID = spotifyIdle, "", "", ""
	spot.done, spot.total, spot.err = 0, 0, ""
}

// SpotifyCallback finishes the sign-in Spotify redirected back from. The
// pending sign-in is used up whatever happens.
func (e *webEngine) SpotifyCallback(code, state, errCode string) (string, error) {
	invalid := &webapi.StatusError{Code: http.StatusBadRequest,
		Err: errors.New("This sign-in is not valid any more. Start the import again in OpenDeezer.")}
	spot.mu.Lock()
	if spot.state != spotifyWaiting || spot.oauth == "" || state == "" ||
		subtle.ConstantTimeCompare([]byte(state), []byte(spot.oauth)) != 1 ||
		spotifyNow().Sub(spot.started) > spotifySignInMax {
		spot.mu.Unlock()
		return "", invalid
	}
	verifier, userID := spot.verifier, spot.userID
	spot.oauth, spot.verifier = "", ""
	// The import is stored for the Deezer user it was started for: a session
	// that changed meanwhile (logout, another account or profile) ends it.
	c := curClient()
	if c == nil || c.UserID() != userID {
		spot.state, spot.err = spotifyError, "the Deezer account changed since the import started"
		spot.mu.Unlock()
		return "", &webapi.StatusError{Code: http.StatusConflict,
			Err: errors.New("The Deezer account changed since the import started. Start it again in OpenDeezer.")}
	}
	if errCode != "" || code == "" {
		spot.state, spot.err = spotifyError, "the Spotify sign-in was cancelled"
		spot.mu.Unlock()
		return "The Spotify sign-in was cancelled. Nothing was imported.", nil
	}
	spot.state = spotifyRunning
	spot.gen++
	gen := spot.gen
	ctx, cancel := context.WithTimeout(context.Background(), spotifyImportMax)
	spot.cancel = cancel
	spot.mu.Unlock()

	tok, err := spotifyExchange(ctx, config.LoadSpotifyClientID(), code, verifier)
	if err != nil {
		cancel()
		msg := "Spotify refused the sign-in"
		var se *spotify.Error
		if errors.As(err, &se) {
			msg = se.Msg
		}
		spotifyFinish(gen, msg)
		return "", &webapi.StatusError{Code: http.StatusBadGateway, Err: errors.New(msg)}
	}
	go spotifyImport(ctx, cancel, gen, c, tok)
	return "Spotify is connected. OpenDeezer is importing your taste now; you can follow it in the app.", nil
}

// spotifyImport reads, matches and stores. tok is dropped when it returns.
func spotifyImport(ctx context.Context, cancel context.CancelFunc, gen int, c *deezer.Client, tok spotify.Token) {
	defer cancel()
	taste, err := spotifyReadTaste(ctx, tok)
	tok = spotify.Token{}
	if err != nil {
		msg := "could not read your Spotify taste"
		var se *spotify.Error
		switch {
		case errors.As(err, &se):
			msg = se.Msg
		case errors.Is(err, spotify.ErrUnauthorized):
			msg = "Spotify did not accept the sign-in; is your account one of the app's users?"
		}
		spotifyFinish(gen, msg)
		return
	}
	res, err := spotify.Resolve(ctx, spotifyDeezer(c), taste, func(done, total int) {
		spot.mu.Lock()
		if spot.gen == gen {
			spot.done, spot.total = done, total
		}
		spot.mu.Unlock()
	})
	if err != nil {
		spotifyFinish(gen, "the import was stopped")
		return
	}
	if len(res.Lanes) == 0 {
		spotifyFinish(gen, "nothing from your Spotify taste matched on Deezer")
		return
	}
	imp := flowmix.Import{Source: "spotify", Lanes: res.Lanes, Artists: res.Artists, Tracks: res.Tracks, Unmatched: res.Unmatched}
	if err := mixStore(c).SetImport(imp); err != nil {
		odlog.Warn("spotify import: could not save: %v", err)
		spotifyFinish(gen, "the import could not be saved")
		return
	}
	odlog.Info("spotify import: %d artists, %d tracks matched, %d not", res.Artists, res.Tracks, res.Unmatched)
	spotifyFinish(gen, "")
	notifyWebState()
}

// spotifyFinish ends the import of generation gen: done, or an error.
func spotifyFinish(gen int, errMsg string) {
	spot.mu.Lock()
	defer spot.mu.Unlock()
	if spot.gen != gen {
		return // cancelled or replaced meanwhile
	}
	spot.cancel = nil
	if errMsg != "" {
		spot.state, spot.err = spotifyError, errMsg
		return
	}
	spot.state, spot.err = spotifyDone, ""
}

// spotifyDeezerAdapter is the Deezer side of the match, on the public API,
// paced, with the album genres from the shared cache.
type spotifyDeezerAdapter struct {
	c    *deezer.Client
	mu   sync.Mutex
	last time.Time
}

func (a *spotifyDeezerAdapter) pace() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if wait := spotifyRESTGap - time.Since(a.last); wait > 0 {
		time.Sleep(wait)
	}
	a.last = time.Now()
}

func (a *spotifyDeezerAdapter) ByISRC(isrc string) (deezer.Track, error) {
	a.pace()
	return a.c.TrackByISRC(isrc)
}

func (a *spotifyDeezerAdapter) Search(artist, title string) ([]deezer.Track, error) {
	a.pace()
	return a.c.SearchTracks(artist, title)
}

func (a *spotifyDeezerAdapter) SearchArtists(name string) ([]deezer.ArtistInfo, error) {
	a.pace()
	return a.c.SearchArtists(name, 10)
}

func (a *spotifyDeezerAdapter) ArtistTop(id string) ([]deezer.Track, error) {
	a.pace()
	return a.c.ArtistTop(id)
}

func (a *spotifyDeezerAdapter) AlbumGenres(albumID string) ([]deezer.Genre, error) {
	if g, ok := blockGenres.Get(albumID); ok {
		return g, nil
	}
	a.pace()
	got := blockGenres.Resolve([]string{albumID}, func(id string) ([]deezer.Genre, error) {
		return blockAlbumGenres(a.c, id)
	}, blockGenreBudget)
	return got[albumID], nil
}
