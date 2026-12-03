package webhost

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/websession"
)

// The join link and the joined devices survive a restart: the owner switches
// "let phones join" on once, and the same QR code and the same phones keep
// working until they switch it off, ask for a new link or remove a phone.
//
// What is stored (Config.StateDir/web-join.json, written atomically, 0600),
// and only while joining is on (switching it off deletes the file):
//
//   - the join key, as is. It has to be: the QR code is drawn from it again
//     after a restart, and a hash cannot be turned back into a link. The file
//     is readable by the owner's account only, like arl.txt next to it, and
//     the key is worth less than that file: it opens the device allowlist (the
//     music, never the account), on the LAN, until the owner replaces it;
//   - the address LAN access was on while joining was on, so that the listener
//     comes back on that address and on no other (see restoreLAN);
//   - one entry per joined device: the SHA-256 of its session token (never the
//     token, as for integration tokens in web-remote.json), its id, label,
//     address and times. A device keeps what was left of its 7 days.
//
// Nothing of this is ever logged.

const joinFileName = "web-join.json"

// storedDevice is a joined device in web-join.json.
type storedDevice struct {
	websession.StoredSession
	Label string `json:"label"`
}

// joinState is the content of web-join.json.
type joinState struct {
	Version int `json:"version"`
	// Enabled is whether joining is on. The file is removed when it is not, so
	// a file that says false (or holds no usable key) restores nothing.
	Enabled bool `json:"enabled"`
	// Key is the join key in clear (see above).
	Key string `json:"key"`
	// LANAddr is the address (a bare IP) LAN access was on.
	LANAddr string         `json:"lanAddr"`
	Devices []storedDevice `json:"devices"`
	// InviteSync and InviteLAN: an invite from another of the owner's
	// devices turned joining, LAN access on, and closing it turns them off
	// (invite.go). Absent in a file of an older version: the owner's.
	InviteSync bool `json:"inviteSync,omitempty"`
	InviteLAN  bool `json:"inviteLan,omitempty"`
}

// joinStore reads and writes web-join.json. mu serialises the writers: each
// takes its snapshot of the server under it, so the last write is the latest
// state.
type joinStore struct {
	path string // "" keeps everything in memory (tests, no config dir)
	mu   sync.Mutex
}

func newJoinStore(dir string) joinStore {
	if dir == "" {
		return joinStore{}
	}
	return joinStore{path: filepath.Join(dir, joinFileName)}
}

// read returns the stored state; ok is false when there is none or it cannot
// be read.
func (js *joinStore) read() (st joinState, ok bool, err error) {
	if js.path == "" {
		return joinState{}, false, nil
	}
	b, err := os.ReadFile(js.path)
	if err != nil {
		if os.IsNotExist(err) {
			err = nil
		}
		return joinState{}, false, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		// Not %v of the content: the file holds the key.
		return joinState{}, false, errUnreadableJoinState
	}
	return st, true, nil
}

var errUnreadableJoinState = errors.New("not valid JSON")

// write replaces the file atomically: a temp file in the same directory
// (created 0600), synced, renamed over the old one.
func (js *joinStore) write(st joinState) error {
	if js.path == "" {
		return nil
	}
	st.Version = 1
	if st.Devices == nil {
		st.Devices = []storedDevice{}
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(js.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, joinFileName+".tmp*") // created 0600
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(append(b, '\n'))
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(name, js.path)
	}
	if werr != nil {
		_ = os.Remove(name)
	}
	return werr
}

// remove deletes the file: joining is off, nothing is kept.
func (js *joinStore) remove() error {
	if js.path == "" {
		return nil
	}
	if err := os.Remove(js.path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// loadJoin brings the link and the joined devices back at startup. Entries
// that have expired meanwhile (or that a hand-edited file smuggled in) are
// dropped, and the file is rewritten without them. It runs before the server
// serves anything.
func (s *Server) loadJoin() {
	st, ok, err := s.join.read()
	if err != nil {
		s.logf("web: reading %s, joining stays off: %v", joinFileName, err)
		return
	}
	if !ok {
		return
	}
	if !st.Enabled || s.sessions.SetJoinKey(st.Key) != nil || !s.sessions.JoinOpen() {
		// Off, or a key the session manager refuses: nothing to restore, and
		// nothing worth leaving on disk.
		_ = s.sessions.SetJoinKey("")
		if err := s.join.remove(); err != nil {
			s.logf("web: removing %s: %v", joinFileName, err)
		}
		return
	}
	list := make([]websession.StoredSession, 0, len(st.Devices))
	labels := map[string]string{}
	for _, d := range st.Devices {
		list = append(list, d.StoredSession)
		labels[d.ID] = clip(d.Label, maxDeviceLabel)
	}
	kept := s.sessions.Restore(list)
	s.mu.Lock()
	s.syncKey = st.Key
	s.inviteSync, s.inviteLAN = st.InviteSync, st.InviteLAN
	if net.ParseIP(st.LANAddr) != nil {
		s.joinAddr = st.LANAddr
	}
	if s.labels == nil {
		s.labels = map[string]string{}
	}
	for _, sess := range kept {
		s.labels[sess.ID] = labels[sess.ID]
	}
	s.mu.Unlock()
	if len(kept) != len(st.Devices) {
		s.persistJoin()
	}
}

// persistJoin writes the link and the joined devices as they are now, or
// removes the file when joining is off. It is called after everything that
// changes them: the switch, a new link, a device joining, a session ending for
// any reason. A closed server writes nothing: Close ends every session of this
// process, and they are to come back with the next one.
//
// It must not be called with s.mu or the LAN lock held.
func (s *Server) persistJoin() {
	if s.join.path == "" {
		return
	}
	s.join.mu.Lock()
	defer s.join.mu.Unlock()
	if s.isClosed() { // Close sets it under join.mu
		return
	}
	host := s.lanInfoHost()
	devices := s.sessions.Export()
	s.mu.Lock()
	key := s.syncKey
	if key == "" {
		s.joinAddr = ""
	} else if host != "" {
		s.joinAddr = host // where the QR code points now
	}
	st := joinState{Enabled: true, Key: key, LANAddr: s.joinAddr, Devices: make([]storedDevice, 0, len(devices)),
		InviteSync: s.inviteSync, InviteLAN: s.inviteLAN}
	for _, d := range devices {
		st.Devices = append(st.Devices, storedDevice{StoredSession: d, Label: s.labels[d.ID]})
	}
	s.mu.Unlock()
	var err error
	if key == "" {
		err = s.join.remove()
	} else {
		err = s.join.write(st)
	}
	if err != nil {
		s.logf("web: writing %s: %v", joinFileName, err)
	}
}

// lanInfoHost is the address LAN access is on, "" while it is off.
func (s *Server) lanInfoHost() string {
	s.lan.mu.Lock()
	defer s.lan.mu.Unlock()
	if s.lan.srv == nil {
		return ""
	}
	return s.lan.host
}

// restoreTarget says whether LAN access is to come back at startup, and on
// which address: the one remembered with "keep LAN access on", or else the one
// it was on while joining was on. Joining needs the listener exactly as it
// does when the owner switches it on by hand, so a link that survived the
// restart brings the listener back; it is never brought back on an address it
// was not on before.
func (s *Server) restoreTarget() (want bool, addr string) {
	if keep, addr := s.tokens.keepLAN(); keep {
		return true, addr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncKey != "", s.joinAddr
}
