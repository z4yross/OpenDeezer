package deezer

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestGwSongFactsAreDecodedLoosely(t *testing.T) {
	for _, tc := range []struct {
		name      string
		body      string
		version   string
		isrc      string
		composers []string
		known     bool
	}{
		{"absent", `{"SNG_ID":"1","SNG_TITLE":"Hurt"}`, "", "", nil, false},
		{"null", `{"SNG_ID":"1","VERSION":null,"ISRC":null,"SNG_CONTRIBUTORS":null}`, "", "", nil, false},
		{"empty array", `{"SNG_ID":"1","SNG_CONTRIBUTORS":[]}`, "", "", nil, true},
		{"object of arrays", `{"SNG_ID":"1","VERSION":"(Live)","ISRC":"USIR19400580",
			"SNG_CONTRIBUTORS":{"main_artist":["Jeff Buckley"],"composer":["Leonard Cohen"],"author":["Leonard Cohen","Someone"]}}`,
			"(Live)", "USIR19400580", []string{"Leonard Cohen", "Someone"}, true},
		{"single names and objects", `{"SNG_ID":"1","SNG_CONTRIBUTORS":{"Composer":"A","lyricist":[{"name":"B"}],"producer":["P"]}}`,
			"", "", []string{"A", "B"}, true},
		{"odd shapes", `{"SNG_ID":"1","VERSION":12,"ISRC":{"x":1},"SNG_CONTRIBUTORS":"nobody"}`, "12", "", nil, false},
		{"no songwriter role", `{"SNG_ID":"1","SNG_CONTRIBUTORS":{"main_artist":["X"]}}`, "", "", nil, true},
	} {
		var dto gwTrackDTO
		if err := json.Unmarshal([]byte(tc.body), &dto); err != nil {
			t.Fatalf("%s: the DTO did not decode: %v", tc.name, err)
		}
		got := dto.toTrack()
		if got.Version != tc.version || got.ISRC != tc.isrc || got.ComposersKnown != tc.known || !reflect.DeepEqual(got.Composers, tc.composers) {
			t.Errorf("%s: got version %q isrc %q composers %q known %v", tc.name, got.Version, got.ISRC, got.Composers, got.ComposersKnown)
		}
	}
}

func TestFlowBatchSurvivesOddSongFacts(t *testing.T) {
	body := `{"results":{"data":[{"SNG_ID":"1","SNG_TITLE":"A","SNG_CONTRIBUTORS":[]},{"SNG_ID":"2","SNG_TITLE":"B","VERSION":5,"SNG_CONTRIBUTORS":{"composer":["C"]}}]}}`
	var obj struct {
		Results struct {
			Data []gwTrackDTO `json:"data"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(body), &obj); err != nil || len(obj.Results.Data) != 2 {
		t.Fatalf("batch: %v, %d rows", err, len(obj.Results.Data))
	}
	if ts := gwTracksToTracks(obj.Results.Data); ts[1].Composers[0] != "C" || ts[1].Version != "5" {
		t.Errorf("got %+v", ts[1])
	}
}

func TestSongFactsReportsTheShape(t *testing.T) {
	f, err := songFactsFrom([]byte(`{"results":{"SNG_ID":"9","SNG_TITLE":"Hallelujah","LYRICS_ID":123,"SNG_CONTRIBUTORS":{"composer":["Leonard Cohen"]}}}`), "9")
	if err != nil {
		t.Fatal(err)
	}
	if f.ContributorsShape != "object" || f.LyricsID != "123" || !reflect.DeepEqual(f.Keys, []string{"LYRICS_ID", "SNG_CONTRIBUTORS", "SNG_ID", "SNG_TITLE"}) {
		t.Errorf("got %+v", f)
	}
	f, _ = songFactsFrom([]byte(`{"results":{"SNG_ID":"9","SNG_CONTRIBUTORS":[ ]}}`), "9")
	if f.ContributorsShape != "empty array" {
		t.Errorf("shape %q", f.ContributorsShape)
	}
	if _, err := songFactsFrom([]byte(`{"results":{}}`), "9"); err == nil {
		t.Error("an empty object is not a track")
	}
}
