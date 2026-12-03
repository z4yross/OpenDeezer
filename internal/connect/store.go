package connect

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// storeFile is kept in the config directory, next to arl.txt (on Android: in
// the app-private directory). It is written 0600 and holds the group secrets,
// so it is never logged and never served.
const storeFile = "connect.json"

const (
	storeVersion = 1
	maxNameLen   = 40
	maxGroups    = 32
)

type storeDoc struct {
	Version  int    `json:"version"`
	DeviceID string `json:"deviceId"`
	Name     string `json:"name"`
	Enabled  bool   `json:"enabled"`
	// Groups maps a Deezer user id to that user's group secret (base64). The
	// profiles of a Family plan are different user ids, so each has a group of
	// its own.
	Groups map[string]string `json:"groups"`
}

// Store is what Connect keeps between runs: this device's id and name, the
// "Connect to my other devices" switch, and one group secret per Deezer user.
type Store struct {
	mu   sync.Mutex
	path string // "" keeps everything in memory
	doc  storeDoc
}

// OpenStore loads the store of dir, creating the device id on first use. An
// empty dir keeps everything in memory. A file that cannot be read as a store
// is left alone and replaced on the next write.
func OpenStore(dir string) (*Store, error) {
	s := &Store{}
	if dir != "" {
		s.path = filepath.Join(dir, storeFile)
		if b, err := os.ReadFile(s.path); err == nil {
			var doc storeDoc
			if json.Unmarshal(b, &doc) == nil && doc.Version == storeVersion {
				s.doc = doc
			}
		}
	}
	s.doc.Version = storeVersion
	if s.doc.Groups == nil {
		s.doc.Groups = map[string]string{}
	}
	if _, ok := ParseDeviceID(s.doc.DeviceID); !ok {
		id, err := NewDeviceID()
		if err != nil {
			return nil, err
		}
		s.doc.DeviceID = id.String()
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// DeviceID is this device's id.
func (s *Store) DeviceID() DeviceID {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, _ := ParseDeviceID(s.doc.DeviceID)
	return id
}

// Name is the name the owner gave this device ("" when none was set).
func (s *Store) Name() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doc.Name
}

// SetName stores the device name, cleaned and clipped.
func (s *Store) SetName(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.doc.Name = CleanName(name)
	return s.saveLocked()
}

// Enabled is the "Connect to my other devices" switch.
func (s *Store) Enabled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.doc.Enabled
}

// SetEnabled stores the switch.
func (s *Store) SetEnabled(on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.doc.Enabled = on
	return s.saveLocked()
}

// Secret returns the group secret of a user. With create set, a user without
// one gets a fresh secret: a group of this device alone.
func (s *Store) Secret(uid string, create bool) ([]byte, error) {
	if !validUID(uid) {
		return nil, errNoGroup
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if enc, ok := s.doc.Groups[uid]; ok {
		if k, err := base64.StdEncoding.DecodeString(enc); err == nil && len(k) == SecretSize {
			return k, nil
		}
	}
	if !create {
		return nil, errNoGroup
	}
	k, err := NewSecret()
	if err != nil {
		return nil, err
	}
	return k, s.putLocked(uid, k)
}

// SetSecret stores the group secret of a user (after an enrolment).
func (s *Store) SetSecret(uid string, secret []byte) error {
	if !validUID(uid) || len(secret) != SecretSize {
		return ErrSecret
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putLocked(uid, secret)
}

// Forget deletes the group secret of a user.
func (s *Store) Forget(uid string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.doc.Groups[uid]; !ok {
		return nil
	}
	delete(s.doc.Groups, uid)
	return s.saveLocked()
}

func (s *Store) putLocked(uid string, secret []byte) error {
	if _, ok := s.doc.Groups[uid]; !ok && len(s.doc.Groups) >= maxGroups {
		return errors.New("connect: too many device groups")
	}
	s.doc.Groups[uid] = base64.StdEncoding.EncodeToString(secret)
	return s.saveLocked()
}

// saveLocked writes atomically: a temp file in the same directory (0600 from
// creation), synced, then renamed.
func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	b, err := json.Marshal(s.doc)
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, storeFile+".tmp*") // created 0600
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(b)
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(name, s.path)
	}
	if werr != nil {
		_ = os.Remove(name)
	}
	return werr
}

// validUID accepts the ids Deezer hands out: digits.
func validUID(uid string) bool {
	if uid == "" || uid == "0" || len(uid) > 32 {
		return false
	}
	for _, r := range uid {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// CleanName makes display text of a device name another device sent or the
// owner typed: control characters out, spaces collapsed, clipped.
func CleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > maxNameLen {
		name = strings.TrimSpace(string(r[:maxNameLen]))
	}
	return name
}
