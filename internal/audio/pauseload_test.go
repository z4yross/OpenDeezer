package audio

import "testing"

// A pause asked for while a track loads is kept: the track starts Paused.
// Before, Pause did nothing outside Playing, so a pause sent right after a
// play was lost and the track started anyway.
func TestPauseWhileLoadingHoldsWhenLoaded(t *testing.T) {
	p := &Player{}
	p.state.Store(int32(Loading))
	p.Pause()
	if p.State() != Loading {
		t.Fatalf("state = %v, want still Loading", p.State())
	}
	p.loaded()
	if p.State() != Paused {
		t.Fatalf("state after load = %v, want Paused", p.State())
	}

	// Without a pause, a load ends Playing.
	p.state.Store(int32(Loading))
	p.loaded()
	if p.State() != Playing {
		t.Fatalf("state after load = %v, want Playing", p.State())
	}

	// Resume while loading takes the pause back.
	p.state.Store(int32(Loading))
	p.Pause()
	p.Resume()
	p.loaded()
	if p.State() != Playing {
		t.Fatalf("pause then resume while loading: %v, want Playing", p.State())
	}

	// Toggle while loading flips the wish.
	p.state.Store(int32(Loading))
	p.TogglePause()
	p.loaded()
	if p.State() != Paused {
		t.Fatalf("toggle while loading: %v, want Paused", p.State())
	}
	p.state.Store(int32(Loading))
	p.TogglePause()
	p.TogglePause()
	p.loaded()
	if p.State() != Playing {
		t.Fatalf("toggle twice while loading: %v, want Playing", p.State())
	}

	// A load that was replaced (Stop, an error) is not turned into Paused.
	p.state.Store(int32(Loading))
	p.Pause()
	p.state.Store(int32(Stopped))
	p.loaded()
	if p.State() != Stopped {
		t.Fatalf("stopped player became %v", p.State())
	}
}
