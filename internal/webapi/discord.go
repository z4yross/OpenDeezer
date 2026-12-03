package webapi

import (
	"errors"
	"net/http"
)

// Discord is the Discord Rich Presence switch ("Listening to ..." on the
// owner's Discord profile). An engine that has it implements this interface
// next to Engine; without it both /api/discord routes answer 501.
type Discord interface {
	// DiscordStatus is the body of GET /api/discord.
	DiscordStatus() DiscordStatus
	// SetDiscordEnabled persists the switch and applies it: off clears the
	// presence, on publishes the current track again.
	SetDiscordEnabled(on bool) error
}

// DiscordStatus is the body of GET and PATCH /api/discord.
type DiscordStatus struct {
	// Enabled is the owner's switch (persisted; on by default).
	Enabled bool `json:"enabled"`
	// Configured: a Discord application id is known (environment,
	// discord-app-id.txt or the build default). Without one nothing is
	// published, whatever Enabled says.
	Configured bool `json:"configured"`
}

// DiscordPatch is the body of PATCH /api/discord.
type DiscordPatch struct {
	Enabled *bool `json:"enabled"`
}

func (h *Handler) discord() (Discord, error) {
	d, ok := h.eng.(Discord)
	if !ok {
		return nil, &StatusError{Code: http.StatusNotImplemented, Err: errors.New("discord presence is not available")}
	}
	return d, nil
}

func (h *Handler) discordGet(*http.Request) (any, error) {
	d, err := h.discord()
	if err != nil {
		return nil, err
	}
	return d.DiscordStatus(), nil
}

func (h *Handler) discordPatch(r *http.Request) (any, error) {
	d, err := h.discord()
	if err != nil {
		return nil, err
	}
	var p DiscordPatch
	if err := decode(r, &p); err != nil {
		return nil, err
	}
	if p.Enabled == nil {
		return nil, BadRequestf("enabled is required")
	}
	if err := d.SetDiscordEnabled(*p.Enabled); err != nil {
		return nil, err
	}
	return d.DiscordStatus(), nil
}
