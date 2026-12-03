package connect

// Relay is the relay address the owner set ("" when none: the relay is off).
func (s *Store) Relay() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doc.Relay
}

// SetRelay stores the relay address, normalized (NormalizeRelayURL); ""
// switches the relay off.
func (s *Store) SetRelay(addr string) error {
	u, err := NormalizeRelayURL(addr)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.doc.Relay = u
	return s.saveLocked()
}
