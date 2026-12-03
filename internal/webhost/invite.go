package webhost

// Inviting friends from another of the owner's devices. The owner's phone asks
// this server (over Connect, see corelib) for its join link: joining is turned
// on exactly as POST /api/remote/sync does, and the friends who scan the QR
// code join with the ordinary device role and its allowlist. There is no other
// role and no other link.
//
// The server remembers what the invite turned on, so that closing it turns
// back off only that: a link the owner switched on by hand, or LAN access he
// keeps on for integrations, stays as it was. The memory is not persisted: a
// link opened by an invite survives a restart like any other, and is then the
// owner's to switch off.

// Invite is the answer to OpenInvite and CloseInvite.
type Invite struct {
	// Enabled says whether joining is on now.
	Enabled bool `json:"enabled"`
	// URL and QR are the join link and its PNG data URL, as in SyncInfo; empty
	// while joining or LAN access is off.
	URL string `json:"url"`
	QR  string `json:"qr"`
	// Opened says the invite turned joining on (closing it turns it off).
	Opened bool `json:"opened"`
}

// OpenInvite turns joining on (and LAN access, which it needs) if it is off,
// and returns the link.
func (s *Server) OpenInvite() (Invite, error) {
	s.mu.Lock()
	syncWasOn := s.syncKey != ""
	s.mu.Unlock()
	lanWasOn := s.lanInfoHost() != ""
	if !lanWasOn {
		// On the default address; a listener that is on stays where it is.
		if err := s.EnableLAN(""); err != nil {
			return Invite{}, err
		}
	}
	if err := s.syncOn(); err != nil {
		if !lanWasOn {
			s.stopLANOnly()
		}
		return Invite{}, err
	}
	s.mu.Lock()
	if !syncWasOn {
		s.inviteSync = true
	}
	if !lanWasOn {
		s.inviteLAN = true
	}
	s.mu.Unlock()
	s.persistJoin()
	return s.invite(), nil
}

// CloseInvite turns off what OpenInvite turned on: joining (every device that
// joined since is signed out) and LAN access, unless the owner keeps it on.
func (s *Server) CloseInvite() Invite {
	s.mu.Lock()
	syncOpened, lanOpened := s.inviteSync, s.inviteLAN
	s.inviteSync, s.inviteLAN = false, false
	s.mu.Unlock()
	keep, _ := s.tokens.keepLAN()
	switch {
	case syncOpened && lanOpened && !keep:
		s.DisableLAN() // joining goes off with it
	case syncOpened:
		s.syncOff()
	case lanOpened && !keep:
		// Joining was the owner's (a link back from a restart whose
		// listener had not come back): only the listener goes.
		s.stopLANOnly()
	}
	return s.invite()
}

// forgetInvite hands joining back to the owner: he switched it (or LAN
// access) by hand, so closing an invite must not undo his choice.
func (s *Server) forgetInvite() {
	s.mu.Lock()
	s.inviteSync, s.inviteLAN = false, false
	s.mu.Unlock()
}

func (s *Server) invite() Invite {
	info := s.remoteInfo()
	s.mu.Lock()
	opened := s.inviteSync
	s.mu.Unlock()
	return Invite{Enabled: info.Sync.Enabled, URL: info.Sync.URL, QR: info.Sync.QR, Opened: opened}
}

// stopLANOnly closes the listener without touching joining or the keep
// setting: the undo of an EnableLAN that was not followed through.
func (s *Server) stopLANOnly() {
	s.lan.mu.Lock()
	s.stopLANLocked()
	s.lan.mu.Unlock()
}
