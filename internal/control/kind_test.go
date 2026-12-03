package control

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestTrackKindWireCompat: Track.Kind is optional on the wire. An unknown
// kind is left out of the JSON (older readers see the old shape) and a track
// from an older peer decodes with an empty Kind.
func TestTrackKindWireCompat(t *testing.T) {
	b, err := json.Marshal(Track{ID: "1", Title: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"kind"`) {
		t.Fatalf("empty kind on the wire: %s", b)
	}
	b, _ = json.Marshal(Track{ID: "1", Kind: KindEpisode})
	if !strings.Contains(string(b), `"kind":"episode"`) {
		t.Fatalf("episode kind missing: %s", b)
	}
	var old Track
	if err := json.Unmarshal([]byte(`{"id":"1","title":"x","artist":"a","album":"b","explicit":false,"durationMs":1}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Kind != "" || old.ID != "1" {
		t.Fatalf("old payload decoded as %+v", old)
	}
}
