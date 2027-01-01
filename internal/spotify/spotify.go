// Package spotify reads a listener's Spotify taste once, to seed a varied
// Flow: OAuth Authorization Code with PKCE (a public client, no secret), then
// the top artists, the top tracks and the recently saved tracks. Nothing is
// kept: the caller drops the access token when the import is done, and the
// refresh token is never stored.
//
// Spotify's development-mode rules (2026) apply to the app the client id
// belongs to: its owner needs Premium, at most 5 users may sign in, and the
// track objects may come without their ISRC (external_ids), so nothing here
// depends on it.
package spotify

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Endpoints. Variables so tests can point them at a stub.
var (
	AuthURL  = "https://accounts.spotify.com/authorize"
	TokenURL = "https://accounts.spotify.com/api/token"
	APIURL   = "https://api.spotify.com/v1"
)

// Scopes the import needs: top items and saved tracks, read only.
const Scopes = "user-top-read user-library-read"

// maxBody bounds every response read.
const maxBody = 4 << 20

// NewVerifier returns a PKCE code verifier: 64 random bytes, base64url (86
// characters, inside the 43..128 the spec allows).
func NewVerifier() string { return randomString(64) }

// NewState returns an unguessable OAuth state value.
func NewState() string { return randomString(32) }

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Challenge is the S256 code challenge of a verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthorizeURL is the page the listener signs in on.
func AuthorizeURL(clientID, redirectURI, state, verifier string) string {
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", Scopes)
	q.Set("state", state)
	q.Set("code_challenge_method", "S256")
	q.Set("code_challenge", Challenge(verifier))
	return AuthURL + "?" + q.Encode()
}

// Token is an access token. It is only ever held in memory.
type Token struct {
	AccessToken string
	Expires     time.Time
}

// Error is a Spotify failure whose text is safe to show and log: it never
// carries a token, a code or a verifier.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

// Exchange trades the authorization code for an access token (PKCE: the
// verifier stands in for the client secret).
func Exchange(ctx context.Context, hc *http.Client, clientID, code, redirectURI, verifier string) (Token, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", clientID)
	form.Set("code_verifier", verifier)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client(hc).Do(req)
	if err != nil {
		return Token{}, &Error{Msg: "Spotify could not be reached"}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		msg := "Spotify refused the sign-in"
		if e.Error == "invalid_grant" {
			msg = "the Spotify sign-in expired or was already used; try again"
		}
		return Token{}, &Error{Status: resp.StatusCode, Msg: msg}
	}
	var t struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(b, &t); err != nil || t.AccessToken == "" {
		return Token{}, &Error{Status: resp.StatusCode, Msg: "Spotify sent no access token"}
	}
	// The refresh token in the same answer is deliberately not read.
	return Token{AccessToken: t.AccessToken, Expires: time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)}, nil
}

func client(hc *http.Client) *http.Client {
	if hc != nil {
		return hc
	}
	return &http.Client{Timeout: 20 * time.Second}
}

// Artist is a Spotify artist as the import uses it.
type Artist struct {
	Name string
}

// Track is a Spotify track as the import uses it. ISRC is "" when Spotify
// left external_ids out.
type Track struct {
	Name    string
	Artists []string
	ISRC    string
}

// Taste is what was read: artists and tracks, most important first, without
// duplicates.
type Taste struct {
	Artists []Artist
	Tracks  []Track
}

// TimeRanges of the top items, short to long.
var TimeRanges = []string{"short_term", "medium_term", "long_term"}

// API reads the listener's library with one access token.
type API struct {
	HTTP  *http.Client
	Token Token
}

// ReadTaste reads the top artists and tracks of every time range (up to 50
// each) and the 50 most recently saved tracks. A range that fails is skipped;
// only a failure of everything is an error.
func (a *API) ReadTaste(ctx context.Context) (Taste, error) {
	var (
		taste   Taste
		artists = map[string]bool{}
		tracks  = map[string]bool{}
		okCalls int
		lastErr error
	)
	addTracks := func(items []trackDTO) {
		for _, t := range items {
			tr := t.track()
			key := strings.ToLower(tr.Name + "\x00" + strings.Join(tr.Artists, ","))
			if tr.Name == "" || tracks[key] {
				continue
			}
			tracks[key] = true
			taste.Tracks = append(taste.Tracks, tr)
		}
	}
	// Interleave the ranges so the strongest of each comes first.
	var perRange [][]artistDTO
	for _, r := range TimeRanges {
		var page struct {
			Items []artistDTO `json:"items"`
		}
		if err := a.get(ctx, "/me/top/artists?limit=50&time_range="+r, &page); err != nil {
			lastErr = err
			perRange = append(perRange, nil)
			continue
		}
		okCalls++
		perRange = append(perRange, page.Items)
	}
	for i := 0; ; i++ {
		more := false
		for _, items := range perRange {
			if i >= len(items) {
				continue
			}
			more = true
			name := strings.TrimSpace(items[i].Name)
			if name == "" || artists[strings.ToLower(name)] {
				continue
			}
			artists[strings.ToLower(name)] = true
			taste.Artists = append(taste.Artists, Artist{Name: name})
		}
		if !more {
			break
		}
	}
	for _, r := range TimeRanges {
		var page struct {
			Items []trackDTO `json:"items"`
		}
		if err := a.get(ctx, "/me/top/tracks?limit=50&time_range="+r, &page); err != nil {
			lastErr = err
			continue
		}
		okCalls++
		addTracks(page.Items)
	}
	var saved struct {
		Items []struct {
			Track trackDTO `json:"track"`
		} `json:"items"`
	}
	if err := a.get(ctx, "/me/tracks?limit=50", &saved); err != nil {
		lastErr = err
	} else {
		okCalls++
		items := make([]trackDTO, 0, len(saved.Items))
		for _, it := range saved.Items {
			items = append(items, it.Track)
		}
		addTracks(items)
	}
	if okCalls == 0 && lastErr != nil {
		return Taste{}, lastErr
	}
	return taste, nil
}

type artistDTO struct {
	Name string `json:"name"`
}

type trackDTO struct {
	Name    string      `json:"name"`
	Artists []artistDTO `json:"artists"`
	// ExternalIDs may be missing altogether (development mode).
	ExternalIDs *struct {
		ISRC string `json:"isrc"`
	} `json:"external_ids"`
}

func (t trackDTO) track() Track {
	out := Track{Name: strings.TrimSpace(t.Name)}
	for _, a := range t.Artists {
		if n := strings.TrimSpace(a.Name); n != "" {
			out.Artists = append(out.Artists, n)
		}
	}
	if t.ExternalIDs != nil {
		out.ISRC = strings.ToUpper(strings.TrimSpace(t.ExternalIDs.ISRC))
	}
	return out
}

// ErrUnauthorized says the token was refused (expired, or the account is not one
// of the app's allowed users in development mode).
var ErrUnauthorized = errors.New("spotify: unauthorized")

func (a *API) get(ctx context.Context, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, APIURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.Token.AccessToken)
	resp, err := client(a.HTTP).Do(req)
	if err != nil {
		return &Error{Msg: "Spotify could not be reached"}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrUnauthorized
	case resp.StatusCode == http.StatusForbidden:
		return &Error{Status: resp.StatusCode, Msg: "Spotify refused access: in development mode only the app's allowed users (at most 5, owner on Premium) can sign in"}
	case resp.StatusCode != http.StatusOK:
		return &Error{Status: resp.StatusCode, Msg: fmt.Sprintf("Spotify answered HTTP %d", resp.StatusCode)}
	}
	if err := json.Unmarshal(b, into); err != nil {
		return &Error{Status: resp.StatusCode, Msg: "Spotify sent an answer that could not be read"}
	}
	return nil
}
