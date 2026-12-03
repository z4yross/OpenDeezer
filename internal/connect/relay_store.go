package connect

import "time"

// Relay is the relay address the owner set ("" when none: the relay is off).
func (s *Store) Relay() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doc.Relay
}

// RelaySetting is the relay address with when it was set (Unix ms; 0 for an
// address stored before the time was kept). The devices of a group share it
// (Hello.Relay): the latest setting wins.
type RelaySetting struct {
	URL string `json:"url"`
	At  int64  `json:"at"`
}

// RelayChoice is the stored relay setting.
func (s *Store) RelayChoice() RelaySetting {
	s.mu.Lock()
	defer s.mu.Unlock()
	return RelaySetting{URL: s.doc.Relay, At: s.doc.RelayAt}
}

// SetRelay stores the relay address, normalized (NormalizeRelayURL); ""
// switches the relay off. It is the owner's choice of now: it wins over
// every setting made before it on the group's devices.
func (s *Store) SetRelay(addr string) error {
	u, err := NormalizeRelayURL(addr)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.doc.Relay = u
	s.doc.RelayAt = max(time.Now().UnixMilli(), s.doc.RelayAt+1)
	return s.saveLocked()
}

// newerRelay reports whether setting a wins over b: the later one; at the
// same time, an address over none, then the larger address (so that every
// device picks the same one).
func newerRelay(a, b RelaySetting) bool {
	if a.At != b.At {
		return a.At > b.At
	}
	if (a.URL == "") != (b.URL == "") {
		return a.URL != ""
	}
	return a.URL > b.URL
}

// AdoptRelay stores a relay setting another device of the group shared, if
// it wins over the one stored. It reports whether it did; an address that
// is not valid here is refused.
func (s *Store) AdoptRelay(r RelaySetting) (bool, error) {
	u, err := NormalizeRelayURL(r.URL)
	if err != nil {
		return false, err
	}
	r.URL = u
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := RelaySetting{URL: s.doc.Relay, At: s.doc.RelayAt}
	if r == cur || !newerRelay(r, cur) {
		return false, nil
	}
	s.doc.Relay, s.doc.RelayAt = r.URL, r.At
	return true, s.saveLocked()
}
