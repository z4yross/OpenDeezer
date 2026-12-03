package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsLoopbackAddr(t *testing.T) {
	cases := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:7654", true},
		{"localhost:7654", true},
		{"[::1]:7654", true},
		{"192.168.1.5:7654", false},
		{":7654", false},
		{"0.0.0.0:7654", false},
	}
	for _, c := range cases {
		if got := isLoopbackAddr(c.addr); got != c.want {
			t.Errorf("isLoopbackAddr(%q) = %v, want %v", c.addr, got, c.want)
		}
	}
}

func TestLoadControlEnv(t *testing.T) {
	t.Setenv("OPENDEEZER_CONTROL", ":7654")
	t.Setenv("OPENDEEZER_CONTROL_TOKEN", "")
	c := LoadControl()
	if !c.Enabled || c.Addr != ":7654" {
		t.Fatalf("LoadControl = %+v", c)
	}
	if !c.SameAccount {
		t.Fatal("LAN bind without token should default to same-account auth")
	}

	t.Setenv("OPENDEEZER_CONTROL", "1")
	c = LoadControl()
	if !c.Enabled || c.Addr != "127.0.0.1:7654" || c.SameAccount {
		t.Fatalf("localhost LoadControl = %+v", c)
	}
}

func TestLoadControlDisableValues(t *testing.T) {
	t.Setenv("OPENDEEZER_CONTROL_TOKEN", "")
	for _, v := range []string{"0", "off", "false", "no", "FALSE", "No"} {
		t.Setenv("OPENDEEZER_CONTROL", v)
		if c := LoadControl(); c.Enabled {
			t.Fatalf("OPENDEEZER_CONTROL=%q should disable, got %+v", v, c)
		}
	}
}

func TestNormalizePeer(t *testing.T) {
	cases := []struct {
		in, hostport string
	}{
		{"host", "host:7654"},
		{"host:9000", "host:9000"},
		{"http://host:9000", "host:9000"},
		{"192.168.1.5", "192.168.1.5:7654"},
		{"fd7a:115c:a1e0::42", "[fd7a:115c:a1e0::42]:7654"},
		{"[::1]", "[::1]:7654"},
		{"[::1]:7654", "[::1]:7654"},
		{"::1", "[::1]:7654"},
	}
	for _, c := range cases {
		base, hp := NormalizePeer(c.in)
		if hp != c.hostport || base != "http://"+c.hostport {
			t.Errorf("NormalizePeer(%q) = %q,%q want http://%s,%s", c.in, base, hp, c.hostport, c.hostport)
		}
	}
	if base, hp := NormalizePeer("  "); base != "" || hp != "" {
		t.Errorf("NormalizePeer(empty) = %q,%q want empty", base, hp)
	}
}

// TestMediaConfigRoundTrip verifies the media.json defaults, round-trip and the
// negative-size clamp on both save and load.
func TestMediaConfigRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	// Redirect the config dir on every platform (darwin/linux/windows).
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("AppData", filepath.Join(tmp, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, ".config"))

	if m := LoadMedia(); m.MediaCacheMB != 0 {
		t.Fatalf("default MediaCacheMB = %d, want 0 (cache disabled)", m.MediaCacheMB)
	}
	if err := SaveMedia(Media{MediaCacheMB: 512}); err != nil {
		t.Fatal(err)
	}
	if m := LoadMedia(); m.MediaCacheMB != 512 {
		t.Fatalf("MediaCacheMB after save = %d, want 512", m.MediaCacheMB)
	}
	if err := SaveMedia(Media{MediaCacheMB: -3}); err != nil {
		t.Fatal(err)
	}
	if m := LoadMedia(); m.MediaCacheMB != 0 {
		t.Fatalf("negative MediaCacheMB not clamped on save: %d", m.MediaCacheMB)
	}

	// A hand-edited negative value is clamped on load too.
	dir, err := Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "media.json"), []byte(`{"mediaCacheMB":-42}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if m := LoadMedia(); m.MediaCacheMB != 0 {
		t.Fatalf("negative MediaCacheMB not clamped on load: %d", m.MediaCacheMB)
	}
}

func TestLoadDiscordAppIDEnv(t *testing.T) {
	t.Setenv("OPENDEEZER_DISCORD_APP_ID", "12345")
	if LoadDiscordAppID() != "12345" {
		t.Fatal("env app id not read")
	}
}

// isolateConfigDir points the config dir (and its ~/.config fallback) at a
// fresh temp dir on every platform.
func isolateConfigDir(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("AppData", filepath.Join(tmp, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, ".config"))
	SetBaseDir(filepath.Join(tmp, "cfg"))
	t.Cleanup(func() { SetBaseDir("") })
	return filepath.Join(tmp, "cfg")
}

// TestLoadDiscordAppIDOrder: env beats the file, the file beats the built-in
// default, and the default is used when both are empty.
func TestLoadDiscordAppIDOrder(t *testing.T) {
	dir := isolateConfigDir(t)
	t.Setenv("OPENDEEZER_DISCORD_APP_ID", "")
	orig := defaultDiscordAppID
	t.Cleanup(func() { defaultDiscordAppID = orig })

	defaultDiscordAppID = "111"
	if got := LoadDiscordAppID(); got != "111" {
		t.Fatalf("default: got %q", got)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "discord-app-id.txt"), []byte(" 222\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LoadDiscordAppID(); got != "222" {
		t.Fatalf("file: got %q", got)
	}
	t.Setenv("OPENDEEZER_DISCORD_APP_ID", "333")
	if got := LoadDiscordAppID(); got != "333" {
		t.Fatalf("env: got %q", got)
	}
	t.Setenv("OPENDEEZER_DISCORD_APP_ID", "")
	_ = os.Remove(filepath.Join(dir, "discord-app-id.txt"))
	defaultDiscordAppID = ""
	if got := LoadDiscordAppID(); got != "" {
		t.Fatalf("nothing configured: got %q", got)
	}
}

// TestDiscordSettingsRoundTrip: on by default, the switch persists, and a
// broken file falls back to on.
func TestDiscordSettingsRoundTrip(t *testing.T) {
	dir := isolateConfigDir(t)
	if !LoadDiscordSettings().Enabled {
		t.Fatal("default must be enabled")
	}
	if err := SaveDiscordSettings(DiscordSettings{Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if LoadDiscordSettings().Enabled {
		t.Fatal("saved off, loaded on")
	}
	if err := SaveDiscordSettings(DiscordSettings{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if !LoadDiscordSettings().Enabled {
		t.Fatal("saved on, loaded off")
	}
	if err := os.WriteFile(filepath.Join(dir, "discord.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !LoadDiscordSettings().Enabled {
		t.Fatal("broken file must mean enabled")
	}
}
