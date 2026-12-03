package discord

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFrameRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	payload := []byte(`{"hello":"world"}`)
	if err := writeFrame(&buf, opFrame, payload); err != nil {
		t.Fatal(err)
	}
	op, got, err := readFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if op != opFrame || !bytes.Equal(got, payload) {
		t.Fatalf("round-trip mismatch: op=%d got=%s", op, got)
	}
}

func TestActivityFramePlaying(t *testing.T) {
	r := &richPresence{appID: "x", pid: 42}
	b := r.activityFrame(State{
		Status: "playing", Title: "Song", Artist: "Artist", Album: "Album",
		PositionMS: 5000, DurationMS: 200000,
	})
	var p struct {
		Cmd  string `json:"cmd"`
		Args struct {
			PID      int `json:"pid"`
			Activity struct {
				Type       int            `json:"type"`
				StatusDisp int            `json:"status_display_type"`
				Details    string         `json:"details"`
				State      string         `json:"state"`
				Timestamps map[string]any `json:"timestamps"`
			} `json:"activity"`
		} `json:"args"`
		Nonce string `json:"nonce"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	if p.Cmd != "SET_ACTIVITY" || p.Args.PID != 42 {
		t.Fatalf("cmd/pid wrong: %+v", p)
	}
	a := p.Args.Activity
	if a.Type != 2 || a.Details != "Song · OpenDeezer" || a.State != "by Artist" || a.StatusDisp != statusDisplayDetails {
		t.Fatalf("activity wrong: %+v", a)
	}
	if a.Timestamps["start"] == nil || a.Timestamps["end"] == nil {
		t.Fatalf("expected timestamps when playing: %+v", a.Timestamps)
	}
	if p.Nonce == "" {
		t.Fatal("nonce must be set")
	}
}

// activityOf decodes the activity of a SET_ACTIVITY frame.
func activityOf(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var p struct {
		Args struct {
			Activity map[string]any `json:"activity"`
		} `json:"args"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return p.Args.Activity
}

func TestActivityFrameCoverAndButton(t *testing.T) {
	r := &richPresence{appID: "x", pid: 1}
	cover := "https://e-cdns-images.dzcdn.net/images/cover/abc/500x500-000000-80-0-0.jpg"
	a := activityOf(t, r.activityFrame(State{
		Status: "playing", Title: "Song", Artist: "Artist", Album: "Album",
		DurationMS: 200000, CoverURL: cover, TrackID: "3135556",
	}))
	assets, _ := a["assets"].(map[string]any)
	if assets["large_image"] != cover || assets["large_text"] != "Album" {
		t.Fatalf("assets = %v", assets)
	}
	if assets["small_image"] != "opendeezer" || assets["small_text"] != "OpenDeezer" {
		t.Fatalf("want the OpenDeezer badge over a cover, assets = %v", assets)
	}
	bs, _ := a["buttons"].([]any)
	if len(bs) != 1 {
		t.Fatalf("buttons = %v, want one", a["buttons"])
	}
	b, _ := bs[0].(map[string]any)
	if b["label"] != "Open in Deezer" || b["url"] != "https://www.deezer.com/track/3135556" {
		t.Fatalf("button = %v", b)
	}
	if l, _ := b["label"].(string); len(l) == 0 || len(l) > maxButtonLabel {
		t.Fatalf("label length %d out of Discord's 1..%d", len(l), maxButtonLabel)
	}
	if u, _ := b["url"].(string); len(u) > maxButtonURL {
		t.Fatalf("url length %d over Discord's %d", len(u), maxButtonURL)
	}
}

func TestActivityFrameFallbacks(t *testing.T) {
	r := &richPresence{appID: "x", pid: 1}
	long := "https://e-cdns-images.dzcdn.net/" + strings.Repeat("a", maxImageURL)
	cases := []struct {
		name, cover, id string
	}{
		{"no cover, no id", "", ""},
		{"http cover, episode", "http://e-cdns-images.dzcdn.net/x.jpg", ""},
		{"local file, local id", "file:///C:/Music/cover.jpg", "local:abc"},
		{"data url, negative id", "data:image/jpeg;base64,AAAA", "-12"},
		{"too long cover, zero id", long, "0"},
		{"bare scheme, spaced id", "https://", "12 3"},
		{"cover with space, overlong id", "https://e-cdns-images.dzcdn.net/a b.jpg", "123456789012345678901"},
	}
	for _, tc := range cases {
		a := activityOf(t, r.activityFrame(State{Status: "playing", Title: "Song", CoverURL: tc.cover, TrackID: tc.id}))
		assets, _ := a["assets"].(map[string]any)
		if assets["large_image"] != "opendeezer" {
			t.Errorf("%s: large_image = %v, want the app asset", tc.name, assets["large_image"])
		}
		if assets["large_text"] != "OpenDeezer" {
			t.Errorf("%s: large_text = %v, want OpenDeezer without an album", tc.name, assets["large_text"])
		}
		if _, ok := assets["small_image"]; ok {
			t.Errorf("%s: unexpected badge %v over the app asset", tc.name, assets["small_image"])
		}
		if _, ok := a["buttons"]; ok {
			t.Errorf("%s: unexpected buttons %v", tc.name, a["buttons"])
		}
	}
}

func TestThrottleKeyCoversCoverAndID(t *testing.T) {
	base := State{Status: "playing", Title: "Song", TrackID: "1"}
	withCover := base
	withCover.CoverURL = "https://e-cdns-images.dzcdn.net/x.jpg"
	otherID := base
	otherID.TrackID = "2"
	if throttleKey(base) == throttleKey(withCover) || throttleKey(base) == throttleKey(otherID) {
		t.Fatal("a late cover or a new track id must re-publish the presence")
	}
}

func TestClearFrameHasNullActivity(t *testing.T) {
	r := &richPresence{appID: "x", pid: 1}
	b := r.clearFrame()
	var p struct {
		Args struct {
			Activity json.RawMessage `json:"activity"`
		} `json:"args"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	if string(p.Args.Activity) != "null" {
		t.Fatalf("clear activity = %s, want null", p.Args.Activity)
	}
}

func TestNewEmptyIsNoop(t *testing.T) {
	if _, ok := New("").(noop); !ok {
		t.Fatal("New(\"\") should be a no-op")
	}
	// A no-op Update/Close must not panic.
	p := New("")
	p.Update(State{Status: "playing", Title: "x"})
	p.Close()
}

func TestB19CloseBounded(t *testing.T) {
	origTimeout := closeTimeout
	closeTimeout = 10 * time.Millisecond
	defer func() { closeTimeout = origTimeout }()

	r := &richPresence{
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
	}

	start := time.Now()
	r.Close()
	elapsed := time.Since(start)

	// Since r.done is never closed, Close must timeout on closeTimeout (10ms)
	if elapsed < 10*time.Millisecond {
		t.Errorf("Close returned too early: %v", elapsed)
	}
	if elapsed > 100*time.Millisecond {
		t.Errorf("Close took too long: %v, want close to %v", elapsed, closeTimeout)
	}
}

func TestTitleWithPlatform(t *testing.T) {
	if got := titleWithPlatform(""); got != "OpenDeezer" {
		t.Fatalf("empty title = %q", got)
	}
	long := strings.Repeat("é", 100) // 200 bytes
	got := titleWithPlatform(long)
	if len(got) > 128 || !utf8.ValidString(got) || !strings.HasSuffix(got, platformSuffix) {
		t.Fatalf("long title = %q (%d bytes)", got, len(got))
	}
}
