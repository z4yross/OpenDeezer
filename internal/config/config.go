// Package config centralizes OpenDeezer's user configuration (env vars +
// ~/.config/opendeezer files) for the bits shared between the TUI and the GUI
// engine (corelib): the control API and Discord Rich Presence settings.
package config

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

var (
	baseDirMu       sync.RWMutex
	baseDirOverride string
)

// SetBaseDir overrides the directory Dir returns. Hosts whose platform
// os.UserConfigDir is not a writable, persistent path — Android and iOS, where
// it resolves outside the app sandbox — must call this once at startup with an
// app-private directory, otherwise settings (media.json, tokens) and on-disk
// caches can't be saved or don't survive a relaunch. "" restores the default.
func SetBaseDir(dir string) {
	baseDirMu.Lock()
	baseDirOverride = strings.TrimSpace(dir)
	baseDirMu.Unlock()
}

// Dir is ~/.config/opendeezer (platform UserConfigDir + "opendeezer").
func Dir() (string, error) {
	baseDirMu.RLock()
	override := baseDirOverride
	baseDirMu.RUnlock()
	if override != "" {
		return override, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "opendeezer"), nil
}

func readFile(name string) string {
	// Primary: the platform config dir (macOS: ~/Library/Application Support).
	if dir, err := Dir(); err == nil {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	// Fallback: ~/.config/opendeezer (Linux-style), so a file placed there still
	// works on macOS where UserConfigDir differs.
	if home, err := os.UserHomeDir(); err == nil {
		if b, err := os.ReadFile(filepath.Join(home, ".config", "opendeezer", name)); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return ""
}

// Control holds the control-API settings (remote control + MCP).
type Control struct {
	Enabled     bool
	Addr        string // host:port; "" -> 127.0.0.1:7654
	Token       string // bearer token ("" = no auth, localhost only)
	SameAccount bool   // require a matching Deezer account when no token (LAN)
}

// LoadControl reads the control-API config from $OPENDEEZER_CONTROL ("1"/addr) +
// $OPENDEEZER_CONTROL_TOKEN, else ~/.config/opendeezer/{control.txt,control-token.txt}.
func LoadControl() Control {
	c := Control{Addr: "127.0.0.1:7654"}
	v := strings.TrimSpace(os.Getenv("OPENDEEZER_CONTROL"))
	if v == "" {
		v = readFile("control.txt")
	}
	switch {
	case v == "":
		// Control isn't explicitly enabled — leave Enabled=false, but still fall
		// through to read a configured token below. Callers that always start a
		// LAN server regardless of this flag (the phone remote / Connect host via
		// mobileStartServer) must honor a configured token; returning here would
		// hand them an empty token and silently downgrade them to same-account
		// auth (B9). Enable-gated callers (desktop startServices, corelib) still
		// key off c.Enabled, so this only populates a field they'd otherwise skip.
	case v == "1" || strings.EqualFold(v, "on") || strings.EqualFold(v, "true"):
		c.Enabled = true
	case v == "0" || strings.EqualFold(v, "off") || strings.EqualFold(v, "false") || strings.EqualFold(v, "no"):
		c.Enabled = false
	default:
		c.Enabled = true
		c.Addr = v // an explicit host:port
	}
	c.Token = strings.TrimSpace(os.Getenv("OPENDEEZER_CONTROL_TOKEN"))
	if c.Token == "" {
		c.Token = readFile("control-token.txt")
	}
	// LAN bind + no token => default to same-account auth.
	if c.Enabled && c.Token == "" && !isLoopbackAddr(c.Addr) {
		c.SameAccount = true
	}
	if v := strings.TrimSpace(os.Getenv("OPENDEEZER_CONTROL_SAMEACCOUNT")); v != "" {
		c.SameAccount = v == "1" || strings.EqualFold(v, "on") || strings.EqualFold(v, "true")
	}
	return c
}

// writeFile writes contents to a file under Dir(), creating the directory if
// needed. Unlike readFile it only ever targets the primary (platform) config
// dir — there's exactly one place a setting should be written to.
func writeFile(name, contents string) error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// Write atomically (temp file + rename) so a crash or a concurrent reader in
	// another client never sees a truncated/torn file — an emptied
	// control-token.txt would silently downgrade the LAN control API from bearer
	// auth to same-account auth.
	tmp, err := os.CreateTemp(dir, name+".tmp*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }() // no-op after a successful rename
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(contents); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, filepath.Join(dir, name))
}

// SaveControlEnabled persists whether the control API starts automatically, so
// a Settings UI can flip it without editing env vars or config files by hand.
// addr is the bind address to remember while enabled (typically the current
// LoadControl().Addr); pass "" to disable.
func SaveControlEnabled(enabled bool, addr string) error {
	v := ""
	if enabled {
		v = strings.TrimSpace(addr)
	}
	return writeFile("control.txt", v)
}

// SaveControlToken persists the control-API bearer token. "" clears it, which
// falls back to same-account auth on a LAN bind.
func SaveControlToken(token string) error {
	return writeFile("control-token.txt", strings.TrimSpace(token))
}

// IsLoopbackAddr reports whether a host:port binds only the loopback interface.
func IsLoopbackAddr(addr string) bool { return isLoopbackAddr(addr) }

// isLoopbackAddr reports whether a host:port binds only the loopback interface.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	switch host {
	case "", "0.0.0.0", "::":
		return false // wildcard = all interfaces
	case "localhost":
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// LoadPeers returns manually-configured Connect peer addresses (host[:port]),
// from $OPENDEEZER_CONNECT_PEERS (comma-separated) and
// ~/.config/opendeezer/connect-peers.txt (one per line). These are merged into
// the device picker alongside LAN discovery, so Connect works over networks that
// carry no multicast/broadcast (e.g. Tailscale/VPN — unicast-only meshes).
func LoadPeers() []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !strings.HasPrefix(s, "#") && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	for _, p := range strings.Split(os.Getenv("OPENDEEZER_CONNECT_PEERS"), ",") {
		add(p)
	}
	for _, line := range strings.Split(readFile("connect-peers.txt"), "\n") {
		add(line)
	}
	return out
}

// PeerHostPorts returns the configured Connect peers (LoadPeers) normalized to
// host:port form, for passing to discovery.Discover as unicast probe targets so
// static peers answer even on multicast-filtered networks.
func PeerHostPorts() []string {
	var out []string
	for _, p := range LoadPeers() {
		if _, hp := NormalizePeer(p); hp != "" {
			out = append(out, hp)
		}
	}
	return out
}

// NormalizePeer turns user input ("host", "host:port", "http://host:port") into
// a base URL + host:port, defaulting the port to 7654. Returns ("","") if empty.
func NormalizePeer(addr string) (base, hostport string) {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimRight(addr, "/")
	if addr == "" {
		return "", ""
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		// No port present. Bracket bare IPv6 literals (which themselves contain
		// colons) before appending the default port so the result stays a valid
		// host:port — Tailscale/VPN peers are commonly IPv6.
		if ip := net.ParseIP(addr); ip != nil && ip.To4() == nil {
			addr = "[" + addr + "]"
		}
		addr += ":7654"
	}
	return "http://" + addr, addr
}

// EQ is the persisted equalizer + mono-downmix state. It is loaded and saved by
// the audio engine itself (not per client), so the TUI, every GUI and the
// control API all share one set of settings through ~/.config/opendeezer.
type EQ struct {
	Enabled  bool      `json:"enabled"`
	Mono     bool      `json:"mono"`
	PreampDB float64   `json:"preampDb"`
	GainsDB  []float64 `json:"gainsDb"`
	Preset   string    `json:"preset"`
}

// LoadEQ reads eq.json from the config dir. ok is false when the file is
// missing or unparseable (caller falls back to defaults).
func LoadEQ() (eq EQ, ok bool) {
	s := readFile("eq.json")
	if s == "" {
		return EQ{}, false
	}
	if err := json.Unmarshal([]byte(s), &eq); err != nil {
		return EQ{}, false
	}
	return eq, true
}

// SaveEQ persists the equalizer state to eq.json in the config dir.
func SaveEQ(eq EQ) error {
	b, err := json.Marshal(eq)
	if err != nil {
		return err
	}
	return writeFile("eq.json", string(b))
}

// Media is the persisted media/streaming configuration (media.json in the
// config dir), shared across every client like EQ. Its zero value is the
// default behavior: no on-disk stream cache.
type Media struct {
	// MediaCacheMB is the on-disk raw-stream cache budget in megabytes
	// (see internal/mediacache). 0 — the default — disables the cache
	// entirely; negative values are clamped to 0.
	MediaCacheMB int `json:"mediaCacheMB"`
}

// LoadMedia reads media.json from the config dir. A missing or unparseable
// file yields the zero value (cache disabled). Negative cache sizes are
// clamped to 0.
func LoadMedia() Media {
	var m Media
	if s := readFile("media.json"); s != "" {
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			m = Media{}
		}
	}
	if m.MediaCacheMB < 0 {
		m.MediaCacheMB = 0
	}
	return m
}

// SaveMedia persists the media settings to media.json in the config dir,
// clamping a negative cache size to 0 (disabled) first.
func SaveMedia(m Media) error {
	if m.MediaCacheMB < 0 {
		m.MediaCacheMB = 0
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeFile("media.json", string(b))
}

// defaultDiscordAppID is the Discord application id used for Rich Presence when
// neither $OPENDEEZER_DISCORD_APP_ID nor discord-app-id.txt names one: the
// OpenDeezer Discord application, whose "opendeezer" art asset is the fallback
// presence image. A build can replace it with
//
//	-ldflags "-X github.com/Cycl0o0/OpenDeezer/v3/internal/config.defaultDiscordAppID=<id>"
//
// (an empty value turns the built-in default off). It is a var, not a const,
// because -X can only set package-level string vars.
var defaultDiscordAppID = "1578073374792486912"

// LoadDiscordAppID returns the Discord application id for Rich Presence, from
// $OPENDEEZER_DISCORD_APP_ID, else ~/.config/opendeezer/discord-app-id.txt,
// else the build-time defaultDiscordAppID. Empty disables the feature.
func LoadDiscordAppID() string {
	if v := strings.TrimSpace(os.Getenv("OPENDEEZER_DISCORD_APP_ID")); v != "" {
		return v
	}
	if v := readFile("discord-app-id.txt"); v != "" {
		return v
	}
	return strings.TrimSpace(defaultDiscordAppID)
}

// defaultSpotifyClientID is the Spotify application used by "Import from
// Spotify" when neither $OPENDEEZER_SPOTIFY_CLIENT_ID nor
// spotify-client-id.txt names one. A client id is a public value (the app
// uses PKCE, there is no secret). A build can replace it with
//
//	-ldflags "-X github.com/Cycl0o0/OpenDeezer/v3/internal/config.defaultSpotifyClientID=<id>"
//
// (an empty value turns the import off).
var defaultSpotifyClientID = "5399d68bb07b45689f68cb566696d3da"

// LoadSpotifyClientID returns the Spotify client id for the taste import, from
// $OPENDEEZER_SPOTIFY_CLIENT_ID, else ~/.config/opendeezer/spotify-client-id.txt,
// else the build-time default. Empty disables the import.
func LoadSpotifyClientID() string {
	if v := strings.TrimSpace(os.Getenv("OPENDEEZER_SPOTIFY_CLIENT_ID")); v != "" {
		return v
	}
	if v := readFile("spotify-client-id.txt"); v != "" {
		return v
	}
	return strings.TrimSpace(defaultSpotifyClientID)
}

// DiscordSettings is the persisted Discord Rich Presence switch (discord.json
// in the config dir), shared by every client like EQ.
type DiscordSettings struct {
	// Enabled publishes the now-playing track to Discord. A missing file
	// means enabled, so presence works out of the box; see LoadDiscordSettings.
	Enabled bool `json:"enabled"`
}

// LoadDiscordSettings reads discord.json (config dir, then ~/.config/opendeezer
// like readFile). No file anywhere: enabled. A file that exists but cannot be
// read or parsed, or has no boolean "enabled" (a truncated write, a hand edit):
// disabled, so a damaged switch never publishes what the owner turned off.
func LoadDiscordSettings() DiscordSettings {
	for _, dir := range configDirs() {
		b, err := os.ReadFile(filepath.Join(dir, "discord.json"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return DiscordSettings{Enabled: false}
		}
		var v struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.Unmarshal(b, &v); err != nil || v.Enabled == nil {
			return DiscordSettings{Enabled: false}
		}
		return DiscordSettings{Enabled: *v.Enabled}
	}
	return DiscordSettings{Enabled: true}
}

// configDirs are the directories readFile looks in, in order.
func configDirs() []string {
	var dirs []string
	if dir, err := Dir(); err == nil {
		dirs = append(dirs, dir)
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".config", "opendeezer"))
	}
	return dirs
}

// SaveDiscordSettings writes discord.json to the config dir, atomically
// (writeFile: temp file + rename), so a reader never sees a torn file.
func SaveDiscordSettings(d DiscordSettings) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return writeFile("discord.json", string(b))
}

// AmbientSettings is the persisted "ambient lights" switch (ambient.json in
// the config dir): while on, the engine publishes the colours of the playing
// cover for a home automation integration to put on the owner's lights.
type AmbientSettings struct {
	Enabled bool `json:"enabled"`
}

// LoadAmbientSettings reads ambient.json. Off when the file is missing,
// unreadable, unparseable or has no boolean "enabled": the lights only follow
// the music when the owner said so.
func LoadAmbientSettings() AmbientSettings {
	for _, dir := range configDirs() {
		b, err := os.ReadFile(filepath.Join(dir, "ambient.json"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return AmbientSettings{}
		}
		var v struct {
			Enabled *bool `json:"enabled"`
		}
		if err := json.Unmarshal(b, &v); err != nil || v.Enabled == nil {
			return AmbientSettings{}
		}
		return AmbientSettings{Enabled: *v.Enabled}
	}
	return AmbientSettings{}
}

// SaveAmbientSettings writes ambient.json atomically (writeFile).
func SaveAmbientSettings(a AmbientSettings) error {
	b, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return writeFile("ambient.json", string(b))
}

// LoadLanguage returns the persisted UI language code (e.g. "fr", "zh"), from
// $OPENDEEZER_LANG or ~/.config/opendeezer/language.txt. An empty result means
// "auto" — the caller should fall back to locale detection. Shared across every
// client so the language chosen in one place (TUI, GUI) applies everywhere.
func LoadLanguage() string {
	if v := strings.TrimSpace(os.Getenv("OPENDEEZER_LANG")); v != "" {
		return v
	}
	return readFile("language.txt")
}

// LanguageSetting returns ONLY the persisted language file (~/.config/opendeezer/
// language.txt), ignoring $OPENDEEZER_LANG. LoadLanguage lets the env var win so a
// forced locale applies everywhere at startup; the in-app Language menu, however,
// edits and displays its own persisted selection, so it must read the file alone —
// otherwise a set OPENDEEZER_LANG would freeze the menu on one entry and desync its
// label from the locale actually applied.
func LanguageSetting() string {
	return readFile("language.txt")
}

// SaveLanguage persists the UI language code. "" clears it (back to auto).
func SaveLanguage(code string) error {
	return writeFile("language.txt", strings.TrimSpace(code))
}

// DefaultDownloadDir is where downloaded tracks land when the user hasn't chosen
// a folder: <home>/Music/OpenDeezer, falling back to <home>/Downloads/OpenDeezer
// and finally "OpenDeezer" in the working directory. Shared across every client
// so the default is identical everywhere.
func DefaultDownloadDir() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		music := filepath.Join(home, "Music")
		if fi, err := os.Stat(music); err == nil && fi.IsDir() {
			return filepath.Join(music, "OpenDeezer")
		}
		return filepath.Join(home, "Downloads", "OpenDeezer")
	}
	return "OpenDeezer"
}

// LoadDownloadDir returns the folder downloaded tracks are saved to, from
// $OPENDEEZER_DOWNLOAD_DIR, then ~/.config/opendeezer/download-dir.txt, then
// [DefaultDownloadDir]. Shared by the TUI and every GUI so a folder chosen in
// one client applies everywhere.
func LoadDownloadDir() string {
	if v := strings.TrimSpace(os.Getenv("OPENDEEZER_DOWNLOAD_DIR")); v != "" {
		return v
	}
	if v := readFile("download-dir.txt"); v != "" {
		return v
	}
	return DefaultDownloadDir()
}

// SaveDownloadDir persists the download folder. "" clears it (back to the
// default).
func SaveDownloadDir(path string) error {
	return writeFile("download-dir.txt", strings.TrimSpace(path))
}

// LoadAdsDisabled reports whether the user has opted out of Deezer Free's
// play-reporting/ads, from $OPENDEEZER_DISABLE_ADS or
// ~/.config/opendeezer/ads-disabled.txt. Default false (ads/reporting on). This
// only affects free accounts; it is the user's explicit, at-own-risk choice
// (see deezer.SetAdsDisabled for the tradeoff). Shared across every client.
func LoadAdsDisabled() bool {
	v := strings.TrimSpace(os.Getenv("OPENDEEZER_DISABLE_ADS"))
	if v == "" {
		v = readFile("ads-disabled.txt")
	}
	return v == "1" || strings.EqualFold(v, "on") || strings.EqualFold(v, "true") || strings.EqualFold(v, "yes")
}

// LoadLyricsFallback reports whether lyrics may be looked up on LRCLIB when
// Deezer has none or only unsynced ones (lyrics-lrclib.txt; on unless it
// holds "0", "off", "false" or "no").
func LoadLyricsFallback() bool {
	v := strings.ToLower(readFile("lyrics-lrclib.txt"))
	return v != "0" && v != "off" && v != "false" && v != "no"
}

// SaveLyricsFallback persists the LRCLIB lyrics fallback switch.
func SaveLyricsFallback(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return writeFile("lyrics-lrclib.txt", v)
}

// LoadAutomix reports whether Automix (beat-matched transitions between
// consecutive tracks) is switched on (automix.txt; off unless it holds "1",
// "on", "true" or "yes").
func LoadAutomix() bool {
	v := strings.ToLower(readFile("automix.txt"))
	return v == "1" || v == "on" || v == "true" || v == "yes"
}

// SaveAutomix persists the Automix switch.
func SaveAutomix(on bool) error {
	v := "0"
	if on {
		v = "1"
	}
	return writeFile("automix.txt", v)
}

// LoadProfile returns the Deezer Family profile to enter after login, from
// <config dir>/profile.txt: the user id the ARL signs in as (owner) and the
// profile's user id. Both are empty when no profile is selected. The owner is
// stored so that a selection made under one account is never applied to
// another. The file holds two user ids and no credential.
func LoadProfile() (owner, id string) {
	f := strings.Fields(readFile("profile.txt"))
	if len(f) != 2 {
		return "", ""
	}
	return f[0], f[1]
}

// SaveProfile persists the selected Family profile; empty values clear it.
func SaveProfile(owner, id string) error {
	owner, id = strings.TrimSpace(owner), strings.TrimSpace(id)
	if owner == "" || id == "" {
		return writeFile("profile.txt", "")
	}
	return writeFile("profile.txt", owner+" "+id)
}

// SaveAdsDisabled persists the free-tier ads opt-out.
func SaveAdsDisabled(disabled bool) error {
	v := "0"
	if disabled {
		v = "1"
	}
	return writeFile("ads-disabled.txt", v)
}

// LoadQuality returns the saved stream quality preference (0 = MP3 128,
// 1 = MP3 320, 2 = FLAC) from ~/.config/opendeezer/quality.txt. ok is false
// when nothing valid was saved, so the caller can pick a default that fits
// the account.
func LoadQuality() (q int, ok bool) {
	switch strings.TrimSpace(readFile("quality.txt")) {
	case "0":
		return 0, true
	case "1":
		return 1, true
	case "2":
		return 2, true
	}
	return 0, false
}

// SaveQuality persists the stream quality preference (clamped to 0..2).
func SaveQuality(q int) error {
	if q < 0 {
		q = 0
	} else if q > 2 {
		q = 2
	}
	return writeFile("quality.txt", string(rune('0'+q)))
}

// podcastVideosOffFile marks the podcast episode videos as turned off.
const podcastVideosOffFile = "youtube-videos-off.txt"

// LoadPodcastVideosOff reports whether the owner turned the podcast episode
// videos off. They are on by default: no key is needed.
func LoadPodcastVideosOff() bool {
	return strings.TrimSpace(readFile(podcastVideosOffFile)) == "1"
}

// SavePodcastVideosOff turns the podcast episode videos off (true) or on.
func SavePodcastVideosOff(off bool) error {
	v := "0"
	if off {
		v = "1"
	}
	return writeFile(podcastVideosOffFile, v)
}

// youTubeKeyFile holds the YouTube Data API key (see LoadYouTubeAPIKey).
const youTubeKeyFile = "youtube-api-key.txt"

// LoadYouTubeAPIKey returns the optional YouTube Data API v3 key used to find
// the video of a podcast episode, from $OPENDEEZER_YOUTUBE_API_KEY, else
// youtube-api-key.txt in the config dir. There is no build default: without a
// key the engine searches YouTube's web search anonymously (ytvideo.Web). The
// key belongs to the owner's Google Cloud project; it is never logged and
// never sent to a browser.
func LoadYouTubeAPIKey() string {
	if v := strings.TrimSpace(os.Getenv("OPENDEEZER_YOUTUBE_API_KEY")); v != "" {
		return v
	}
	return readFile(youTubeKeyFile)
}

// YouTubeAPIKeyFromEnv reports whether the key comes from the environment,
// which SaveYouTubeAPIKey cannot override.
func YouTubeAPIKeyFromEnv() bool {
	return strings.TrimSpace(os.Getenv("OPENDEEZER_YOUTUBE_API_KEY")) != ""
}

// SaveYouTubeAPIKey writes youtube-api-key.txt (0600, atomically). An empty
// key removes the file.
func SaveYouTubeAPIKey(key string) error {
	key = strings.TrimSpace(key)
	if key != "" {
		return writeFile(youTubeKeyFile, key+"\n")
	}
	dir, err := Dir()
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, youTubeKeyFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
