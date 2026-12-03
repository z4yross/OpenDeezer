package deezer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Song facts the gw song objects may carry beside the basics: the version
// label (VERSION), the recording's ISRC and the contributors
// (SNG_CONTRIBUTORS: role -> names, e.g. {"main_artist":["X"],
// "composer":["A","B"],"author":["A"]}). None of this is documented and the
// shapes are not guaranteed: every reader here tolerates a missing key, null,
// an empty array where an object is expected, and a number where a string is.

// Limits on what is kept of the contributor list.
const (
	maxSongwriters    = 24
	maxContributorLen = 200
)

// looseString reads a JSON string or number as text. Anything else is "".
func looseString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// parseContributors reads SNG_CONTRIBUTORS. ok is false when the key is
// absent, null or of a shape not understood; an empty array or object is a
// list that names nobody (ok, no roles). A role's value may be an array of
// names, a single name, or an array of objects with a name field.
func parseContributors(raw json.RawMessage) (roles map[string][]string, ok bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, false
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) == nil {
		// Deezer sends [] when there is nothing to say.
		return map[string][]string{}, len(arr) == 0
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil, false
	}
	roles = make(map[string][]string, len(obj))
	for role, v := range obj {
		names := contributorNames(v)
		if len(names) > 0 {
			roles[role] = names
		}
	}
	return roles, true
}

func contributorNames(raw json.RawMessage) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || len(s) > maxContributorLen {
			return
		}
		out = append(out, s)
	}
	if s := looseString(raw); s != "" {
		add(s)
		return out
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	for _, it := range items {
		if s := looseString(it); s != "" {
			add(s)
			continue
		}
		var o map[string]json.RawMessage
		if json.Unmarshal(it, &o) == nil {
			for _, k := range []string{"name", "NAME", "ART_NAME"} {
				if s := looseString(o[k]); s != "" {
					add(s)
					break
				}
			}
		}
	}
	return out
}

// songwriterRole reports whether a contributor role names a songwriter.
// Roles are compared without case and without separators, so "composer",
// "Composer", "composer_author" and "ComposerAuthor" all count.
func songwriterRole(role string) bool {
	var b strings.Builder
	for _, r := range strings.ToLower(role) {
		if r >= 'a' && r <= 'z' {
			b.WriteRune(r)
		}
	}
	switch k := b.String(); k {
	case "composer", "composers", "author", "authors", "lyricist", "lyricists",
		"writer", "writers", "songwriter", "songwriters", "composerauthor",
		"authorcomposer", "composerlyricist":
		return true
	}
	return false
}

// Songwriters returns the names of the songwriter roles of a contributor
// list (composer, author, lyricist...), each once (case-insensitively), in
// a stable order: roles sorted, names in Deezer's order within a role.
func Songwriters(roles map[string][]string) []string {
	keys := make([]string, 0, len(roles))
	for role := range roles {
		if songwriterRole(role) {
			keys = append(keys, role)
		}
	}
	sort.Strings(keys)
	var out []string
	seen := map[string]bool{}
	for _, role := range keys {
		for _, name := range roles[role] {
			k := strings.ToLower(name)
			if seen[k] || len(out) >= maxSongwriters {
				continue
			}
			seen[k] = true
			out = append(out, name)
		}
	}
	return out
}

// SongFacts is what song.getData says about one track, for diagnostics: the
// track as the app reads it, and the raw facts behind version detection.
type SongFacts struct {
	Track Track
	// Keys are the field names of the gw song object, sorted: what Deezer
	// actually sends for this track.
	Keys []string
	// ContributorsShape is "object", "empty array", "absent" or "other".
	ContributorsShape string
	// Roles is SNG_CONTRIBUTORS as read: role -> names.
	Roles    map[string][]string
	Version  string
	ISRC     string
	LyricsID string
}

// SongFacts fetches one track with gw song.getData and reports the facts
// version detection reads. Read-only.
func (c *Client) SongFacts(id string) (SongFacts, error) {
	b, err := c.gw("song.getData", fmt.Sprintf(`{"sng_id":%s}`, jsonEsc(id)))
	if err != nil {
		return SongFacts{}, err
	}
	return songFactsFrom(b, id)
}

func songFactsFrom(b []byte, id string) (SongFacts, error) {
	var r struct {
		Results json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return SongFacts{}, err
	}
	var dto gwTrackDTO
	if err := json.Unmarshal(r.Results, &dto); err != nil {
		return SongFacts{}, err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(r.Results, &fields)
	out := SongFacts{Track: dto.toTrack(), Version: looseString(dto.Version), ISRC: looseString(dto.ISRC)}
	if out.Track.ID == "" {
		return SongFacts{}, fmt.Errorf("track %s: not found", id)
	}
	for k := range fields {
		out.Keys = append(out.Keys, k)
	}
	sort.Strings(out.Keys)
	out.LyricsID = looseString(fields["LYRICS_ID"])
	raw := bytes.TrimSpace(dto.Contributors)
	switch {
	case len(raw) == 0 || bytes.Equal(raw, []byte("null")):
		out.ContributorsShape = "absent"
	case raw[0] == '{':
		out.ContributorsShape = "object"
	case bytes.Equal(bytes.Join(bytes.Fields(raw), nil), []byte("[]")):
		out.ContributorsShape = "empty array"
	default:
		out.ContributorsShape = "other"
	}
	out.Roles, _ = parseContributors(dto.Contributors)
	return out, nil
}
