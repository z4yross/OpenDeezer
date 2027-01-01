package webhost

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// errReached is what every engine method a fake does not define panics with:
// a request that gets that far was let through every gate. It is a value a
// test can recognise, not a fault through a nil interface.
var errReached = errors.New("the request reached the engine")

// reachedEngine is a webapi.Engine whose every method panics with errReached.
// fakeEngine embeds it, so only the methods a test defines answer.
type reachedEngine struct{}

var _ webapi.Engine = reachedEngine{}

func (reachedEngine) AuthStatus() webapi.AuthStatus                      { panic(errReached) }
func (reachedEngine) Login(_ string) error                               { panic(errReached) }
func (reachedEngine) Logout() error                                      { panic(errReached) }
func (reachedEngine) Profiles() (any, error)                             { panic(errReached) }
func (reachedEngine) SwitchProfile(_ string) error                       { panic(errReached) }
func (reachedEngine) Home() (any, error)                                 { panic(errReached) }
func (reachedEngine) Flow() (any, error)                                 { panic(errReached) }
func (reachedEngine) Charts() (any, error)                               { panic(errReached) }
func (reachedEngine) Search(_ string) (any, error)                       { panic(errReached) }
func (reachedEngine) SearchPodcasts(_ string) (any, error)               { panic(errReached) }
func (reachedEngine) AlbumTracks(_ string) (any, error)                  { panic(errReached) }
func (reachedEngine) PlaylistTracks(_ string) (any, error)               { panic(errReached) }
func (reachedEngine) Artist(_ string) (any, error)                       { panic(errReached) }
func (reachedEngine) ArtistTop(_ string) (any, error)                    { panic(errReached) }
func (reachedEngine) TrackMix(_ string) (any, error)                     { panic(errReached) }
func (reachedEngine) ArtistMix(_ string) (any, error)                    { panic(errReached) }
func (reachedEngine) PodcastEpisodes(_ string) (any, error)              { panic(errReached) }
func (reachedEngine) Lyrics(_ string) (any, error)                       { panic(errReached) }
func (reachedEngine) Favorites() (any, error)                            { panic(errReached) }
func (reachedEngine) FavoriteIDs() (any, error)                          { panic(errReached) }
func (reachedEngine) Playlists() (any, error)                            { panic(errReached) }
func (reachedEngine) SetFavorite(_ string, _ bool) error                 { panic(errReached) }
func (reachedEngine) CreatePlaylist(_ string) (any, error)               { panic(errReached) }
func (reachedEngine) RenamePlaylist(_, _ string) error                   { panic(errReached) }
func (reachedEngine) DeletePlaylist(_ string) error                      { panic(errReached) }
func (reachedEngine) SetPlaylistTrack(_, _ string, _ bool) error         { panic(errReached) }
func (reachedEngine) FollowedPodcasts() (any, error)                     { panic(errReached) }
func (reachedEngine) Podcast(_ string) (any, error)                      { panic(errReached) }
func (reachedEngine) SetPodcastFollowed(_ string, _ bool) error          { panic(errReached) }
func (reachedEngine) PopularPodcasts() (any, error)                      { panic(errReached) }
func (reachedEngine) LatestPodcastEpisodes() (any, error)                { panic(errReached) }
func (reachedEngine) PodcastProgress() (any, error)                      { panic(errReached) }
func (reachedEngine) PodcastMarks() (any, error)                         { panic(errReached) }
func (reachedEngine) SetEpisodePlayed(_ string, _ bool) error            { panic(errReached) }
func (reachedEngine) PodcastNextUp(_ context.Context) (any, error)       { panic(errReached) }
func (reachedEngine) HistoryRecent(_ int) (any, error)                   { panic(errReached) }
func (reachedEngine) HistoryStats(_ int) (any, error)                    { panic(errReached) }
func (reachedEngine) Download(_, _ string) (any, error)                  { panic(errReached) }
func (reachedEngine) PlayerState() webapi.PlayerState                    { panic(errReached) }
func (reachedEngine) Play(_ webapi.PlayRequest) error                    { panic(errReached) }
func (reachedEngine) Pause() error                                       { panic(errReached) }
func (reachedEngine) Resume() error                                      { panic(errReached) }
func (reachedEngine) TogglePause() error                                 { panic(errReached) }
func (reachedEngine) Stop() error                                        { panic(errReached) }
func (reachedEngine) Next() error                                        { panic(errReached) }
func (reachedEngine) Prev() error                                        { panic(errReached) }
func (reachedEngine) SeekTo(_ int64) error                               { panic(errReached) }
func (reachedEngine) SetVolume(_ float64) error                          { panic(errReached) }
func (reachedEngine) SetShuffle(_ bool)                                  { panic(errReached) }
func (reachedEngine) SetRepeat(_ string)                                 { panic(errReached) }
func (reachedEngine) SetSleepTimer(_ int, _ bool) error                  { panic(errReached) }
func (reachedEngine) CancelSleepTimer() error                            { panic(errReached) }
func (reachedEngine) Queue() (any, error)                                { panic(errReached) }
func (reachedEngine) QueueSet(_ json.RawMessage, _ int) error            { panic(errReached) }
func (reachedEngine) QueueAdd(_ webapi.QueueAddRequest) error            { panic(errReached) }
func (reachedEngine) QueueRemove(_ int) error                            { panic(errReached) }
func (reachedEngine) QueueMove(_, _ int) error                           { panic(errReached) }
func (reachedEngine) QueueJump(_ int) error                              { panic(errReached) }
func (reachedEngine) QueueClear() error                                  { panic(errReached) }
func (reachedEngine) QueueMore() (webapi.QueueMoreResult, error)         { panic(errReached) }
func (reachedEngine) QueueStep(_ string) (webapi.QueueStepResult, error) { panic(errReached) }
func (reachedEngine) Blocklist() (webapi.Blocklist, error)               { panic(errReached) }
func (reachedEngine) BlocklistAdd(_ webapi.BlockAddRequest) (webapi.Blocklist, error) {
	panic(errReached)
}
func (reachedEngine) BlocklistRemove(_, _ string) (webapi.Blocklist, error) { panic(errReached) }
func (reachedEngine) BlocklistSetEnabled(_, _ string, _ bool) (webapi.Blocklist, error) {
	panic(errReached)
}
func (reachedEngine) BlocklistSetAllEnabled(_ string, _ bool) (webapi.Blocklist, error) {
	panic(errReached)
}
func (reachedEngine) BlocklistOptions(_ string) (webapi.BlockOptions, error) { panic(errReached) }
func (reachedEngine) BlocklistCheck(_ []string) ([]string, error)            { panic(errReached) }
func (reachedEngine) BlocklistGenres() ([]webapi.BlockGenre, error)          { panic(errReached) }
func (reachedEngine) Versions() (webapi.Versions, error)                     { panic(errReached) }
func (reachedEngine) VersionsAdd(_ webapi.VersionAddRequest) (webapi.Versions, error) {
	panic(errReached)
}
func (reachedEngine) VersionsRemove(_ string) (webapi.Versions, error)             { panic(errReached) }
func (reachedEngine) VersionsSetEnabled(_ string, _ bool) (webapi.Versions, error) { panic(errReached) }
func (reachedEngine) TrackVersions(_ string, _ bool) (webapi.TrackVersions, error) { panic(errReached) }
func (reachedEngine) AudioDevices() (any, error)                                   { panic(errReached) }
func (reachedEngine) Settings() webapi.Settings                                    { panic(errReached) }
func (reachedEngine) UpdateSettings(_ webapi.SettingsPatch) error                  { panic(errReached) }
func (reachedEngine) EQ() (any, error)                                             { panic(errReached) }
func (reachedEngine) SetEQ(_ json.RawMessage) error                                { panic(errReached) }
func (reachedEngine) Version() string                                              { panic(errReached) }
func (reachedEngine) CheckUpdate() (any, error)                                    { panic(errReached) }
