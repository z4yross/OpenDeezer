// Package webapi exposes the OpenDeezer engine as a local JSON + SSE HTTP API
// for the web UI. It is transport only: every feature is delegated to an
// Engine, so the handler can be mounted on a plain loopback listener
// (corelib --serve) or inside another host's asset server, and tested with a
// fake engine.
package webapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
)

// ErrNotLoggedIn is returned by Engine methods that need a Deezer session.
// The handler maps it to 401.
var ErrNotLoggedIn = errors.New("not logged in")

// StatusError carries an explicit HTTP status for an engine error.
type StatusError struct {
	Code int
	Err  error
}

func (e *StatusError) Error() string { return e.Err.Error() }
func (e *StatusError) Unwrap() error { return e.Err }

// BadRequest marks err as a caller mistake (400).
func BadRequest(err error) error { return &StatusError{Code: http.StatusBadRequest, Err: err} }

// BadRequestf is BadRequest with a formatted message.
func BadRequestf(format string, args ...any) error { return BadRequest(fmt.Errorf(format, args...)) }

// Upstreamf marks a failure of the engine or of Deezer whose message is safe
// to show (502). Only use it with fixed, engine-authored text: anything built
// from an underlying error must stay unclassified so it is answered with a
// generic 500 and logged redacted.
func Upstreamf(format string, args ...any) error {
	return &StatusError{Code: http.StatusBadGateway, Err: fmt.Errorf(format, args...)}
}

// Login failure kinds (LoginError.Kind and AuthStatus.LoginError).
const (
	LoginExpired = "expired" // ARL invalid or expired: ask for a new one
	LoginNetwork = "network" // Deezer unreachable: offer a retry
	LoginOther   = "other"
)

// LoginError is the error type Engine.Login returns on a failed login. Its
// message never contains the ARL.
type LoginError struct {
	Kind string
	Msg  string
}

func (e *LoginError) Error() string { return e.Msg }

// AuthStatus is the body of GET /api/auth/status and the `auth` SSE event.
type AuthStatus struct {
	LoggedIn bool `json:"loggedIn"`
	// LoggingIn is true while a login (e.g. the startup auto-login from the
	// stored ARL) is in flight.
	LoggingIn bool `json:"loggingIn"`
	// Account is the engine account object
	// {userId,name,offer,canHq,canHifi,premium,loggedIn,family}, or null.
	// With a Deezer Family profile active it describes that profile.
	Account any `json:"account"`
	// LoginError is the kind of the most recent failed login ("" when none).
	LoginError string `json:"loginError"`
}

// SleepState describes the sleep timer.
type SleepState struct {
	Active      bool  `json:"active"`
	EndOfTrack  bool  `json:"endOfTrack"`
	RemainingMS int64 `json:"remainingMs"`
}

// PlayerState is the body of GET /api/player and the `state` SSE event.
type PlayerState struct {
	State       string  `json:"state"` // stopped | loading | playing | paused | error
	PositionMS  int64   `json:"positionMs"`
	DurationMS  int64   `json:"durationMs"`
	Volume      float64 `json:"volume"` // 0..1
	Format      string  `json:"format"` // raw stream format, e.g. "MP3_320"
	FormatLabel string  `json:"formatLabel"`
	IsPreview   bool    `json:"isPreview"` // 30 s preview (free-account fallback)
	Repeat      string  `json:"repeat"`    // off | all | one
	Shuffle     bool    `json:"shuffle"`
	// Track is the now-playing item in the shared track wire shape, or null.
	Track any `json:"track"`
	// Kind is "track" or "episode" ("" when nothing is loaded).
	Kind         string `json:"kind"`
	QueueIndex   int    `json:"queueIndex"` // -1 when the queue is empty
	QueueLength  int    `json:"queueLength"`
	QueueVersion uint64 `json:"queueVersion"` // bumped on queue content changes
	// QueueSource is the queue's endless source; see QueueSource.
	QueueSource QueueSource `json:"queueSource"`
	// BlocklistVersion changes whenever the "not for me" list changes (see
	// Blocklist); a client that shows the list fetches it again then. 0 while
	// logged out.
	BlocklistVersion uint64     `json:"blocklistVersion"`
	Sleep            SleepState `json:"sleep"`
	// MixesVersion changes whenever the saved mixes or the profile labels
	// change (GET /api/mixes); 0 while logged out or without the feature.
	MixesVersion uint64 `json:"mixesVersion,omitempty"`
	// Private is private mode (see PrivateState); all false without it.
	Private PrivateState `json:"private"`
	Error   string       `json:"error"` // last playback error when state == "error"
}

// QueueSource says where the queue came from when that origin is endless: the
// engine then appends more tracks before the queue runs out. Kind is "flow",
// "mix_track" or "mix_artist" (ID is the seed of a mix), or "" with Endless
// false for a finite queue (album, playlist, explicit tracks).
type QueueSource struct {
	Kind    string `json:"kind"`
	ID      string `json:"id,omitempty"`
	Endless bool   `json:"endless"`
}

// PlayRequest is the body of POST /api/player/play. Exactly one source must be
// set. Index is the start position for list sources (tracks, album, playlist).
type PlayRequest struct {
	TrackID     string `json:"trackId"`
	AlbumID     string `json:"albumId"`
	PlaylistID  string `json:"playlistId"`
	EpisodeID   string `json:"episodeId"`
	MixTrackID  string `json:"mixTrackId"`
	MixArtistID string `json:"mixArtistId"`
	// MixID plays a saved varied Flow (GET /api/mixes).
	MixID      string          `json:"mixId"`
	Flow       bool            `json:"flow"`
	Tracks     json.RawMessage `json:"tracks"` // array of wire tracks
	Index      int             `json:"index"`
	DurationMS int64           `json:"durationMs"` // episodes: known duration
	// QueueOnly (with EpisodeID only): load the episode's show as the queue,
	// the cursor on it, without starting the engine's audio. The web UI sends
	// it when the episode plays as its YouTube video.
	QueueOnly bool `json:"queueOnly,omitempty"`
}

// checkQueueOnly rejects queueOnly with anything but an episode.
func (p PlayRequest) checkQueueOnly() error {
	if p.QueueOnly && p.EpisodeID == "" {
		return BadRequestf("queueOnly needs episodeId")
	}
	return nil
}

// Where POST /api/queue/step moves the cursor.
const (
	StepNext        = "next"         // the next row
	StepPrev        = "prev"         // the previous row (as the prev button)
	StepNextUnheard = "next-unheard" // the next row, past episodes already heard
)

// QueueStepResult is the body of POST /api/queue/step. Moved is false when
// there was nowhere to go; Index and Track are then the cursor as it is.
type QueueStepResult struct {
	Moved bool            `json:"moved"`
	Index int             `json:"index"`
	Track json.RawMessage `json:"track"` // Track, or null
}

// ids returns the id-valued sources by JSON name.
func (p PlayRequest) ids() map[string]string {
	return map[string]string{
		"trackId": p.TrackID, "albumId": p.AlbumID, "playlistId": p.PlaylistID,
		"episodeId": p.EpisodeID, "mixTrackId": p.MixTrackID, "mixArtistId": p.MixArtistID,
		"mixId": p.MixID,
	}
}

// sources counts how many play sources the request names.
func (p PlayRequest) sources() int {
	n := 0
	for _, s := range []string{p.TrackID, p.AlbumID, p.PlaylistID, p.EpisodeID, p.MixTrackID, p.MixArtistID, p.MixID} {
		if s != "" {
			n++
		}
	}
	if p.Flow {
		n++
	}
	if len(p.Tracks) > 0 && string(p.Tracks) != "null" {
		n++
	}
	return n
}

// QueueAddRequest is the body of POST /api/queue/add: either a track id (the
// engine fetches its metadata) or wire tracks. Next inserts right after the
// playing row instead of appending. Request is the addition of a listener
// who joined (a guest's pick): it goes after the playing row and behind the
// requests already waiting there, so requests play in the order they were
// made and before the rest of the queue; a track already waiting among them
// is not added again, and when the player is stopped the request plays at
// once. Next and Request exclude each other.
type QueueAddRequest struct {
	TrackID string          `json:"trackId"`
	Tracks  json.RawMessage `json:"tracks"` // one wire track object or an array
	Next    bool            `json:"next"`
	Request bool            `json:"request,omitempty"`
}

// Reasons a POST /api/queue/more added nothing (QueueMoreResult.Reason).
const (
	MoreNotEndless  = "not_endless" // the queue has no endless source (or a party took it over)
	MoreUnavailable = "unavailable" // no session, or playback is on a Connect device
	MoreFull        = "full"        // enough tracks are already waiting
	MoreWait        = "wait"        // too soon after the last fetch, or backing off
	MoreNothingNew  = "nothing_new" // the source answered with nothing new
	MoreFailed      = "failed"      // the fetch failed
	MoreChanged     = "changed"     // the queue was replaced during the fetch
)

// QueueMoreResult is the body of POST /api/queue/more. Added is the number of
// tracks appended; when it is 0, Reason says why. RetryAfterMS is how long the
// engine waits before it fetches again (0 when no wait is set). Queue is the
// fresh queue body, filled in by the handler.
type QueueMoreResult struct {
	Added        int    `json:"added"`
	Reason       string `json:"reason"`
	RetryAfterMS int64  `json:"retryAfterMs"`
	Queue        any    `json:"queue"`
}

// BlockEntry is one entry of the "not for me" list: a track, an artist or a
// genre that Flow and the mixes must not send. The list is local to
// OpenDeezer; nothing is written to the Deezer account.
type BlockEntry struct {
	Kind string `json:"kind"` // track | artist | genre
	ID   string `json:"id"`
	Name string `json:"name"`
	// Enabled: the block is in force. A disabled entry is kept and ignored,
	// so it can be switched back on.
	Enabled bool   `json:"enabled"`
	AddedAt string `json:"addedAt"` // RFC 3339, UTC
	// Subtitle is the line under the name (a track's artist) and Image the
	// artwork URL (album cover, artist or genre picture). Both are left out
	// while unknown: an entry from before they were stored gets them filled
	// in shortly after the list is read, and the version changes then.
	Subtitle string `json:"subtitle,omitempty"`
	Image    string `json:"image,omitempty"`
}

// Blocklist is the body of GET /api/blocklist and of every route that
// changes the list.
type Blocklist struct {
	Version uint64       `json:"version"`
	Entries []BlockEntry `json:"entries"` // oldest first
	// Skipped and Removed say what a change did to an endless queue: the
	// playing track was skipped, and that many upcoming rows were taken out.
	Skipped bool `json:"skipped"`
	Removed int  `json:"removed"`
}

// BlockAddRequest is the body of POST /api/blocklist.
type BlockAddRequest struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
	// Subtitle and Image: the entry's artwork, when the client has it at
	// hand. Optional; an image that is not an https URL on Deezer's image
	// hosts is ignored, and what is missing is looked up by the engine.
	Subtitle string `json:"subtitle"`
	Image    string `json:"image"`
	// Skip, when false, leaves the playing track alone even if the entry
	// blocks it. Absent means true. A client that plays the music itself
	// sends false: what the engine has loaded is not what is being heard.
	Skip *bool `json:"skip"`
}

// BlockChoice is one thing BlockOptions offers to block.
type BlockChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Blocked: it is on the list and enabled already.
	Blocked bool `json:"blocked"`
}

// BlockOptions is the body of GET /api/blocklist/options/{trackId}: what
// could be blocked for one track. GenresKnown is false when the genres could
// not be looked up; Genres is empty then, and the rest is still valid.
type BlockOptions struct {
	Track       BlockChoice   `json:"track"`
	Artists     []BlockChoice `json:"artists"`
	Genres      []BlockChoice `json:"genres"`
	GenresKnown bool          `json:"genresKnown"`
}

// BlockGenre is one row of GET /api/blocklist/genres: a Deezer genre that can
// be put on the list, with its picture.
type BlockGenre struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Image string `json:"image"`
}

// Limits of the blocklist routes.
const (
	MaxBlockNameLen  = 200
	MaxBlockImageLen = 512
	MaxBlockCheckIDs = 500
)

func validBlockKind(kind string) bool { return kind == "track" || kind == "artist" || kind == "genre" }

// VersionEntry is one row of the versions list: the preference for one song
// (GET /api/versions). Mode "prefer" plays PreferID in place of the song's
// other recordings in Flow and the mixes; "noCovers" leaves out recordings by
// other artists. Composers are the song's songwriters as normalised for
// matching; empty when Deezer filed none (covers are then not recognised).
type VersionEntry struct {
	ID        string   `json:"id"`
	SongKey   string   `json:"songKey"`
	Title     string   `json:"title"`
	Mode      string   `json:"mode"`
	PreferID  string   `json:"preferId,omitempty"`
	Composers []string `json:"composers"`
	Enabled   bool     `json:"enabled"`
	AddedAt   string   `json:"addedAt"` // RFC 3339, UTC
	Subtitle  string   `json:"subtitle,omitempty"`
	Image     string   `json:"image,omitempty"`
}

// Versions is the body of GET /api/versions and of every route that changes
// the list. Swapped and Removed say what a change did to the upcoming rows
// of an endless queue.
type Versions struct {
	Version uint64         `json:"version"`
	Entries []VersionEntry `json:"entries"` // oldest first
	Swapped int            `json:"swapped"`
	Removed int            `json:"removed"`
	// Replacement (POST with "replace") is the recording the new entry plays
	// instead of the track it was made on; nil when that track stays.
	// Replaced says the engine's own playing track was swapped for it.
	Replacement *VersionTrack `json:"replacement,omitempty"`
	Replaced    bool          `json:"replaced,omitempty"`
}

// VersionAddRequest is the body of POST /api/versions. TrackID is the track
// the preference is made on; PreferID the recording to prefer (mode
// "prefer"; absent means TrackID itself). Replace asks what the entry plays
// instead of TrackID (Versions.Replacement): with ReplaceEngine the
// engine's playing track, when it is TrackID, is also swapped for it; with
// ReplaceAnswer the caller swaps it where the music plays.
type VersionAddRequest struct {
	TrackID  string `json:"trackId"`
	Mode     string `json:"mode"`
	PreferID string `json:"preferId"`
	Replace  string `json:"replace"`
}

// The values of VersionAddRequest.Replace ("" asks nothing).
const (
	ReplaceEngine = "engine"
	ReplaceAnswer = "answer"
)

// VersionTrack is a recording as GET /api/tracks/{id}/versions reports it.
type VersionTrack struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	ArtistID   string `json:"artistId"`
	Artist     string `json:"artist"`
	Album      string `json:"album"`
	Image      string `json:"image"`
	DurationMS int64  `json:"durationMs"`
	// Version is the version label as Deezer names it ("(Live)"), Label the
	// normalised label detection compares ("live"; "" for the plain take).
	Version        string   `json:"version"`
	Label          string   `json:"label"`
	ISRC           string   `json:"isrc,omitempty"`
	Composers      []string `json:"composers"`
	ComposersKnown bool     `json:"composersKnown"`
	// Relation to the asked track: "version" (same artist, another version
	// label), "cover" (another artist, a songwriter in common) or "" (only
	// the title is the same: nothing more is known).
	Relation string `json:"relation"`
	// Original: one of its artists is one of the song's songwriters.
	Original bool `json:"original"`
}

// VersionDiagnostics says where the facts behind detection came from, for
// checking what Deezer really sends. Engine is the track as the engine held
// it (a queue row or a recommended batch: what Flow sent), nil when it held
// nothing. The rest is the gw song.getData answer: its field names, the
// shape and roles of SNG_CONTRIBUTORS, LYRICS_ID. Errors are lookups that
// failed, redacted.
type VersionDiagnostics struct {
	Engine            *VersionTrack       `json:"engine"`
	SongDataFields    []string            `json:"songDataFields"`
	ContributorsShape string              `json:"contributorsShape"`
	Roles             map[string][]string `json:"roles"`
	LyricsID          string              `json:"lyricsId"`
	Searches          []string            `json:"searches"`
	Lookups           int                 `json:"lookups"`
	Errors            []string            `json:"errors"`
}

// TrackVersions is the body of GET /api/tracks/{id}/versions: what version
// detection makes of one track, its preference if one is set, and (unless
// candidates=0) the other recordings of the same title found by search.
type TrackVersions struct {
	Track   VersionTrack `json:"track"`
	SongKey string       `json:"songKey"`
	// Generic: the title names many unrelated pieces ("Intro"); nothing is
	// linked by it.
	Generic bool `json:"generic"`
	// Likely is "version" when the track carries a version label, "cover"
	// when its songwriters' own recording of the song was found, else "".
	Likely string `json:"likely"`
	// Original is that songwriter's recording, when Likely is "cover".
	Original *VersionTrack `json:"original"`
	Rule     *VersionEntry `json:"rule"`
	// Candidates are left out (null) with candidates=0.
	Candidates  []VersionTrack     `json:"candidates"`
	Diagnostics VersionDiagnostics `json:"diagnostics"`
}

func validVersionMode(mode string) bool { return mode == "prefer" || mode == "noCovers" }

// Settings is the body of GET /api/settings.
type Settings struct {
	Quality      int    `json:"quality"` // 0 = MP3 128, 1 = MP3 320, 2 = FLAC
	ReplayGain   bool   `json:"replayGain"`
	Gapless      bool   `json:"gapless"`
	CrossfadeMS  int    `json:"crossfadeMs"`
	AdsDisabled  bool   `json:"adsDisabled"`
	MediaCacheMB int    `json:"mediaCacheMb"`
	DownloadDir  string `json:"downloadDir"`
	AudioDevice  string `json:"audioDevice"` // "" = system default
	// LyricsFallback: lyrics are looked up on LRCLIB when Deezer has none or
	// only unsynced ones (on by default).
	LyricsFallback bool `json:"lyricsFallback"`
	// Automix: consecutive tracks whose tempos can be matched are blended on
	// the beat (off by default). AutomixAvailable is false where the engine
	// does not offer it (Android); automix is then always false and a patch
	// that turns it on is refused.
	Automix          bool `json:"automix"`
	AutomixAvailable bool `json:"automixAvailable"`
}

// SettingsPatch is the body of PATCH /api/settings; absent keys are untouched.
type SettingsPatch struct {
	Quality        *int    `json:"quality"`
	ReplayGain     *bool   `json:"replayGain"`
	Gapless        *bool   `json:"gapless"`
	CrossfadeMS    *int    `json:"crossfadeMs"`
	AdsDisabled    *bool   `json:"adsDisabled"`
	MediaCacheMB   *int    `json:"mediaCacheMb"`
	DownloadDir    *string `json:"downloadDir"`
	AudioDevice    *string `json:"audioDevice"`
	LyricsFallback *bool   `json:"lyricsFallback"`
	Automix        *bool   `json:"automix"`
}

// Limits enforced by SettingsPatch.Validate.
const (
	MaxCrossfadeMS  = 12_000    // 12 s
	MaxMediaCacheMB = 1_048_576 // 1 TiB
	maxPathLen      = 1024
)

// Validate checks every field of the patch and normalizes DownloadDir to its
// cleaned form. It returns a 400 StatusError on the first invalid field, so a
// caller that validates before applying never applies half a patch.
func (p *SettingsPatch) Validate() error {
	if p.Quality != nil && (*p.Quality < 0 || *p.Quality > 2) {
		return BadRequestf("quality must be 0, 1 or 2")
	}
	if p.CrossfadeMS != nil && (*p.CrossfadeMS < 0 || *p.CrossfadeMS > MaxCrossfadeMS) {
		return BadRequestf("crossfadeMs must be between 0 and %d", MaxCrossfadeMS)
	}
	if p.MediaCacheMB != nil && (*p.MediaCacheMB < 0 || *p.MediaCacheMB > MaxMediaCacheMB) {
		return BadRequestf("mediaCacheMb must be between 0 and %d", MaxMediaCacheMB)
	}
	if p.DownloadDir != nil {
		dir := strings.TrimSpace(*p.DownloadDir)
		if dir != "" { // "" resets to the default folder
			if len(dir) > maxPathLen || strings.ContainsRune(dir, 0) || !filepath.IsAbs(dir) {
				return BadRequestf("downloadDir must be an absolute path")
			}
			dir = filepath.Clean(dir)
		}
		p.DownloadDir = &dir
	}
	if p.AudioDevice != nil && (len(*p.AudioDevice) > maxPathLen || strings.ContainsRune(*p.AudioDevice, 0)) {
		return BadRequestf("invalid audioDevice")
	}
	return nil
}

// Engine is everything the HTTP layer needs from the playback engine. Methods
// returning `any` yield a JSON-marshalable value in the engine's own wire
// shape (see docs/web-api.md); the handler passes it through unchanged.
// Methods that need a session return ErrNotLoggedIn without one.
type Engine interface {
	// Auth. Login must never log, return or echo the ARL.
	AuthStatus() AuthStatus
	Login(arl string) error
	Logout() error
	// Deezer Family profiles. Profiles yields {"profiles":[Profile...]} (empty
	// for an account without profiles); SwitchProfile makes one of the listed
	// ids the session, as an account change, and returns a StatusError 404
	// for any other id or a LoginError when Deezer cannot be reached.
	Profiles() (any, error)
	SwitchProfile(id string) error

	// Browse.
	Home() (any, error)
	Flow() (any, error)
	Charts() (any, error)
	Search(query string) (any, error)
	SearchPodcasts(query string) (any, error)
	AlbumTracks(id string) (any, error)
	PlaylistTracks(id string) (any, error)
	Artist(id string) (any, error)
	ArtistTop(id string) (any, error)
	TrackMix(id string) (any, error)
	ArtistMix(id string) (any, error)
	PodcastEpisodes(id string) (any, error)
	Lyrics(trackID string) (any, error)

	// Library.
	Favorites() (any, error)
	FavoriteIDs() (any, error)
	Playlists() (any, error)
	SetFavorite(trackID string, liked bool) error
	CreatePlaylist(title string) (any, error)
	RenamePlaylist(id, title string) error
	DeletePlaylist(id string) error
	SetPlaylistTrack(playlistID, trackID string, present bool) error

	// Podcasts. FollowedPodcasts and PopularPodcasts return
	// {"podcasts":[Podcast]}, LatestPodcastEpisodes {"episodes":[Episode]}
	// (newest episodes of the followed shows) and PodcastProgress
	// {"progress":[{"episode":Episode,"positionMs":N,"played":bool}]}.
	// Podcast returns {"podcast":Podcast,"available":bool}, one show by id.
	// PodcastMarks returns {"marks":[Mark]}, where this machine stands in
	// episodes (internal/podmarks); SetEpisodePlayed marks one played or
	// unplayed there, never on the Deezer account. PodcastNextUp returns
	// {"nextUp":[NextUp]}, the episode to go on with in each followed show.
	FollowedPodcasts() (any, error)
	Podcast(id string) (any, error)
	SetPodcastFollowed(podcastID string, followed bool) error
	PopularPodcasts() (any, error)
	LatestPodcastEpisodes() (any, error)
	PodcastProgress() (any, error)
	PodcastMarks() (any, error)
	SetEpisodePlayed(episodeID string, played bool) error
	PodcastNextUp(ctx context.Context) (any, error)

	// Local listening history.
	HistoryRecent(limit int) (any, error)
	HistoryStats(sinceDays int) (any, error)

	// Downloads. kind is "track", "album", "playlist" (decoded files in the
	// download folder) or "offline" (encrypted media-cache entry). Blocking.
	Download(kind, id string) (any, error)

	// Player.
	PlayerState() PlayerState
	Play(req PlayRequest) error
	// Commands that act on the audio player return ErrNotLoggedIn while it
	// does not exist yet (it is created by the first login) instead of
	// silently doing nothing. Shuffle and repeat live on the queue and always
	// apply.
	Pause() error
	Resume() error
	TogglePause() error
	Stop() error
	Next() error
	Prev() error
	SeekTo(positionMS int64) error
	SetVolume(v float64) error
	SetShuffle(on bool)
	SetRepeat(mode string) // off | all | one
	SetSleepTimer(minutes int, endOfTrack bool) error
	CancelSleepTimer() error

	// Queue.
	Queue() (any, error)
	QueueSet(tracks json.RawMessage, index int) error
	QueueAdd(req QueueAddRequest) error
	QueueRemove(index int) error
	QueueMove(from, to int) error
	QueueJump(index int) error
	QueueClear() error
	// QueueMore asks the queue's endless source for its next batch now,
	// through the engine's one refill path, and waits for it. A request that
	// adds nothing is not an error: the result carries the reason.
	QueueMore() (QueueMoreResult, error)
	// QueueStep moves the queue cursor (StepNext, StepPrev, StepNextUnheard)
	// without playing anything: the web UI then starts the row itself, as a
	// podcast episode's video or through the engine.
	QueueStep(to string) (QueueStepResult, error)

	// Blocklist: the local "not for me" list applied to Flow and the mixes
	// (see BlockEntry). Every method needs a session. Kinds and ids arrive
	// validated. The methods that change the list return it afterwards.
	Blocklist() (Blocklist, error)
	// BlocklistAdd adds an entry, or switches an existing one back on. When
	// the queue is endless, the upcoming rows the entry blocks are removed
	// and, if it blocks the playing track, that track is skipped.
	BlocklistAdd(req BlockAddRequest) (Blocklist, error)
	BlocklistRemove(kind, id string) (Blocklist, error)
	// BlocklistSetEnabled switches one entry; BlocklistSetAllEnabled every
	// entry of a kind ("" = all kinds). Switching on removes the upcoming
	// rows of an endless queue that are now blocked; nothing is skipped.
	BlocklistSetEnabled(kind, id string, on bool) (Blocklist, error)
	BlocklistSetAllEnabled(kind string, on bool) (Blocklist, error)
	// BlocklistOptions says what could be blocked for a track: the track,
	// its credited artists and the genres of its album.
	BlocklistOptions(trackID string) (BlockOptions, error)
	// BlocklistCheck returns the ids among trackIDs that are blocked now. It
	// is for a client that keeps a queue of its own (browser playback).
	BlocklistCheck(trackIDs []string) ([]string, error)
	// BlocklistGenres lists Deezer's genres, to pick from (cached).
	BlocklistGenres() ([]BlockGenre, error)

	// Versions: the local preference, per song, of which recording Flow and
	// the mixes send (see VersionEntry). Every method needs a session. The
	// methods that change the list return it afterwards; a change applies to
	// the upcoming rows of an endless queue (never the playing track).
	Versions() (Versions, error)
	VersionsAdd(req VersionAddRequest) (Versions, error)
	VersionsRemove(id string) (Versions, error)
	VersionsSetEnabled(id string, on bool) (Versions, error)
	// TrackVersions reports what detection makes of a track, and with
	// candidates its other recordings found by search. Read-only.
	TrackVersions(trackID string, candidates bool) (TrackVersions, error)

	// Audio and settings. UpdateSettings receives a patch that already passed
	// SettingsPatch.Validate; it must apply all of it or none of it.
	AudioDevices() (any, error)
	Settings() Settings
	UpdateSettings(patch SettingsPatch) error
	EQ() (any, error)
	SetEQ(patch json.RawMessage) error

	// Misc.
	Version() string
	CheckUpdate() (any, error)
}
