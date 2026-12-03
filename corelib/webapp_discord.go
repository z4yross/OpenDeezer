//go:build webapp

package main

// Discord Rich Presence switch for the web UI (GET/PATCH /api/discord). The
// presence itself runs in services.go for every GUI; this only exposes the
// persisted on/off switch (discord.json) and whether an app id is known.

import (
	"github.com/Cycl0o0/OpenDeezer/v3/internal/config"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

var _ webapi.Discord = (*webEngine)(nil)

// DiscordStatus reports the persisted switch (read from the file, so it is
// right before the first login too) and whether an app id is configured.
func (e *webEngine) DiscordStatus() webapi.DiscordStatus {
	return webapi.DiscordStatus{
		Enabled:    config.LoadDiscordSettings().Enabled,
		Configured: config.LoadDiscordAppID() != "",
	}
}

// SetDiscordEnabled persists the switch; the presence follows within a tick.
func (e *webEngine) SetDiscordEnabled(on bool) error {
	return setDiscordEnabled(on)
}
