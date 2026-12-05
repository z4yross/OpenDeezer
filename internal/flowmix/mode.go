package flowmix

import "strings"

// Mode is how familiar a mix plays (docs/flow-modes.md).
type Mode string

const (
	// ModeDiscover plays what the lanes send, minus what the listener keeps
	// already. The default: a mix without a mode is a Discover mix.
	ModeDiscover Mode = "discover"
	// ModeComfy plays mostly familiar artists and tracks, some adjacent
	// ones, nothing totally unknown.
	ModeComfy Mode = "comfy"
)

// ParseMode reads a mode; "" is ModeDiscover. ok is false for anything else.
func ParseMode(s string) (Mode, bool) {
	switch Mode(strings.ToLower(strings.TrimSpace(s))) {
	case "", ModeDiscover:
		return ModeDiscover, true
	case ModeComfy:
		return ModeComfy, true
	}
	return ModeDiscover, false
}

// stored is the form kept in the file: Discover is left out, so the mixes
// saved before modes existed read the same.
func (m Mode) stored() Mode {
	if m == ModeDiscover {
		return ""
	}
	return m
}

// EffectiveMode is the mix's mode with the default applied.
func (m Mix) EffectiveMode() Mode {
	mode, _ := ParseMode(string(m.Mode))
	return mode
}
