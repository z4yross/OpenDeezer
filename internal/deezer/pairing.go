package deezer

import (
	"encoding/json"
	"fmt"
	"strings"
)

// The calls Connect's automatic pairing makes (internal/connect, autopair.go):
// a device proves that it holds a live session of the account by writing a
// one-time tag into a private playlist of that account, and the other device
// reads it back with its own session. Nothing here sends or returns the ARL,
// the sid or a token; errors are the gw error class only.
//
//	playlist.create      {"title","description","songs":[],"status":1}
//	deezer.pagePlaylist  {"playlist_id","lang":"en","header":true,"tab":0,"nb":0,"start":0}
//	playlist.delete      {"playlist_id"}
//	deezer.pageProfile   (Playlists: the list a stale-proof cleanup reads)

// Playlist statuses as gw reports them (STATUS).
const (
	playlistPublic        = 0
	playlistPrivate       = 1
	playlistCollaborative = 2
)

// PlaylistMeta is the header of a playlist: who owns it and who may see it.
type PlaylistMeta struct {
	ID          string
	Title       string
	Description string
	// OwnerID is the creator (gw PARENT_USER_ID).
	OwnerID string
	// Private is true only for a private playlist that is not collaborative.
	Private bool
}

// CreatePrivatePlaylist creates an empty private playlist and returns its id.
func (c *Client) CreatePrivatePlaylist(title, description string) (string, error) {
	t, _ := json.Marshal(title)
	d, _ := json.Marshal(description)
	b, err := c.gw("playlist.create", fmt.Sprintf(`{"title":%s,"description":%s,"songs":[],"status":%d}`, t, d, playlistPrivate))
	if err != nil {
		return "", err
	}
	var r struct {
		Results json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return "", err
	}
	id := strings.Trim(strings.TrimSpace(string(r.Results)), `"`)
	if !validProfileID(id) { // a playlist id is a plain number too
		return "", fmt.Errorf("playlist.create: no id returned")
	}
	return id, nil
}

// PlaylistInfo reads a playlist's header with this session (gw
// deezer.pagePlaylist, which also answers for the account's private ones).
func (c *Client) PlaylistInfo(id string) (PlaylistMeta, error) {
	if !validProfileID(id) {
		return PlaylistMeta{}, fmt.Errorf("invalid playlist id")
	}
	b, err := c.gw("deezer.pagePlaylist", fmt.Sprintf(`{"playlist_id":%s,"lang":"en","header":true,"tab":0,"nb":0,"start":0}`, jsonEsc(id)))
	if err != nil {
		return PlaylistMeta{}, err
	}
	var r struct {
		Results struct {
			Data struct {
				PlaylistID    json.Number `json:"PLAYLIST_ID"`
				Title         string      `json:"TITLE"`
				Description   string      `json:"DESCRIPTION"`
				ParentUserID  json.Number `json:"PARENT_USER_ID"`
				Status        json.Number `json:"STATUS"`
				Collaborative looseBool   `json:"COLLABORATIVE"`
			} `json:"DATA"`
		} `json:"results"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return PlaylistMeta{}, fmt.Errorf("parse deezer.pagePlaylist")
	}
	d := r.Results.Data
	if d.PlaylistID.String() != id {
		return PlaylistMeta{}, fmt.Errorf("deezer.pagePlaylist: another playlist")
	}
	status, err := d.Status.Int64()
	if err != nil {
		status = -1
	}
	return PlaylistMeta{
		ID:          id,
		Title:       d.Title,
		Description: d.Description,
		OwnerID:     d.ParentUserID.String(),
		Private:     status == playlistPrivate && !bool(d.Collaborative),
	}, nil
}
