package webapi

import "testing"

// POST /api/queue/step moves the cursor without playing; only the three
// directions are accepted.
func TestQueueStepRoute(t *testing.T) {
	for _, to := range []string{StepNext, StepPrev, StepNextUnheard} {
		f := &fakeEngine{}
		code, body, _ := do(t, f, "POST", "/api/queue/step", `{"to":"`+to+`"}`)
		tr, _ := body["track"].(map[string]any)
		if code != 200 || body["moved"] != true || body["index"] != float64(1) || tr["id"] != "9" || f.lastCall() != "QueueStep "+to {
			t.Errorf("step %s: status %d body %v call %q", to, code, body, f.lastCall())
		}
	}
	for _, b := range []string{`{}`, `{"to":"last"}`} {
		f := &fakeEngine{}
		if code, _, _ := do(t, f, "POST", "/api/queue/step", b); code != 400 || f.lastCall() != "" {
			t.Errorf("step %s: status %d call %q, want 400 and no call", b, code, f.lastCall())
		}
	}
}

// queueOnly loads an episode's show without playing it, and means nothing
// for any other source.
func TestPlayQueueOnly(t *testing.T) {
	f := &fakeEngine{}
	if code, _, _ := do(t, f, "POST", "/api/player/play", `{"trackId":"5","queueOnly":true}`); code != 400 || f.lastCall() != "" {
		t.Errorf("queueOnly with a track: status %d call %q", code, f.lastCall())
	}
	if err := ValidatePlay(PlayRequest{AlbumID: "3", QueueOnly: true}); err == nil {
		t.Error("ValidatePlay accepted queueOnly with an album")
	}
	if err := ValidatePlay(PlayRequest{EpisodeID: "3", QueueOnly: true}); err != nil {
		t.Errorf("ValidatePlay refused queueOnly with an episode: %v", err)
	}
}
