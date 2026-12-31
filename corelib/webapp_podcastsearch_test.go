//go:build webapp

package main

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

func podcastSearchJSON(t *testing.T, showsErr, episodesErr error) (string, error) {
	t.Helper()
	out, err := podcastSearch("ovni",
		func(q string) ([]deezer.Podcast, error) {
			if showsErr != nil {
				return nil, showsErr
			}
			return []deezer.Podcast{{ID: "914122", Name: "Leyendas Legendarias " + q}}, nil
		},
		func(q string) ([]deezer.Episode, error) {
			if episodesErr != nil {
				return nil, episodesErr
			}
			return []deezer.Episode{{ID: "827913222", Title: "Caso " + q, PodcastID: "914122"}}, nil
		})
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(b), nil
}

// The podcast search answers with shows and episodes; one of the two failing
// leaves its list empty, and only both failing is an error.
func TestPodcastSearch(t *testing.T) {
	down := errors.New("down")
	var got struct {
		Podcasts []struct{ ID, Name string }
		Episodes []struct{ ID, Title, PodcastID string }
	}
	read := func(showsErr, episodesErr error) {
		t.Helper()
		s, err := podcastSearchJSON(t, showsErr, episodesErr)
		if err != nil {
			t.Fatal(err)
		}
		got.Podcasts, got.Episodes = nil, nil
		if err := json.Unmarshal([]byte(s), &got); err != nil {
			t.Fatal(err)
		}
		// Lists are [] on the wire, never null.
		if got.Podcasts == nil || got.Episodes == nil {
			t.Fatalf("a null list in %s", s)
		}
	}

	read(nil, nil)
	if len(got.Podcasts) != 1 || got.Podcasts[0].Name != "Leyendas Legendarias ovni" ||
		len(got.Episodes) != 1 || got.Episodes[0].Title != "Caso ovni" || got.Episodes[0].PodcastID != "914122" {
		t.Fatalf("both: %+v", got)
	}
	read(nil, down)
	if len(got.Podcasts) != 1 || len(got.Episodes) != 0 {
		t.Fatalf("episodes down: %+v", got)
	}
	read(down, nil)
	if len(got.Podcasts) != 0 || len(got.Episodes) != 1 {
		t.Fatalf("shows down: %+v", got)
	}
	if _, err := podcastSearchJSON(t, down, down); !errors.Is(err, down) {
		t.Fatalf("both down: want the show search's error, got %v", err)
	}
}
