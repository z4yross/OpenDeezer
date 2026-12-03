package webapi

import (
	"encoding/json"
	"errors"
	"testing"
)

type discordEngine struct {
	*fakeEngine
	enabled    bool
	configured bool
	fail       error
	calls      []bool
}

func (d *discordEngine) DiscordStatus() DiscordStatus {
	return DiscordStatus{Enabled: d.enabled, Configured: d.configured}
}

func (d *discordEngine) SetDiscordEnabled(on bool) error {
	d.calls = append(d.calls, on)
	if d.fail != nil {
		return d.fail
	}
	d.enabled = on
	return nil
}

func TestDiscordRoutes(t *testing.T) {
	d := &discordEngine{fakeEngine: &fakeEngine{}, enabled: true}
	h := New(d, Options{})
	status := func(raw string) DiscordStatus {
		t.Helper()
		var s DiscordStatus
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatalf("decode %q: %v", raw, err)
		}
		return s
	}

	code, _, raw := doWith(t, h, "GET", "/api/discord", "", nil)
	if code != 200 || status(raw) != (DiscordStatus{Enabled: true, Configured: false}) {
		t.Fatalf("GET: %d %s", code, raw)
	}

	code, _, raw = doWith(t, h, "PATCH", "/api/discord", `{"enabled":false}`, nil)
	if code != 200 || status(raw).Enabled || len(d.calls) != 1 || d.calls[0] {
		t.Fatalf("PATCH off: %d %s calls=%v", code, raw, d.calls)
	}
	d.configured = true
	code, _, raw = doWith(t, h, "PATCH", "/api/discord", `{"enabled":true}`, nil)
	if code != 200 || status(raw) != (DiscordStatus{Enabled: true, Configured: true}) {
		t.Fatalf("PATCH on: %d %s", code, raw)
	}

	// Without "enabled", or with the wrong type, nothing reaches the engine.
	n := len(d.calls)
	for _, body := range []string{`{}`, `{"enabled":"yes"}`, `[]`} {
		if code, _, raw := doWith(t, h, "PATCH", "/api/discord", body, nil); code != 400 {
			t.Errorf("PATCH %s: %d %s, want 400", body, code, raw)
		}
	}
	if len(d.calls) != n {
		t.Errorf("a bad request reached the engine: %v", d.calls[n:])
	}

	// An engine error is an error answer, not a stale 200.
	d.fail = errors.New("disk full")
	if code, _, raw := doWith(t, h, "PATCH", "/api/discord", `{"enabled":false}`, nil); code < 400 {
		t.Errorf("failing save: %d %s", code, raw)
	}

	// An engine without the switch answers 501.
	plain := New(&fakeEngine{}, Options{})
	for _, m := range []string{"GET", "PATCH"} {
		if code, _, raw := doWith(t, plain, m, "/api/discord", `{"enabled":true}`, nil); code != 501 {
			t.Errorf("%s without Discord: %d %s", m, code, raw)
		}
	}
}
