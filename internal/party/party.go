// Package party implements the rules of a listening party: guests propose
// tracks into a shared pending pool, vote on them, and can vote to skip the
// current track, while the host keeps the last word.
//
// The package is pure logic. It does no I/O, knows nothing about HTTP or the
// audio engine, and has no dependency outside the standard library. The
// caller drives it:
//
//   - identities are opaque strings (the web layer passes session ids, and
//     HostID for the host). They never leave the package: everything that is
//     published (Snapshot, Entry JSON) carries a per-party public id instead,
//     see PublicID and GuestID;
//   - track metadata is supplied by the caller and stored as is;
//   - the player asks for the next track with PinNext / PopNext and reports
//     what is playing with SetNowPlaying;
//   - changes are published as Snapshot values through Subscribe, ready to
//     be forwarded over SSE;
//   - a passed skip vote is reported through Options.OnSkip.
//
// Host-only operations (Remove, Move, Promote, ResetOrder, SetRules, Kick,
// End) take no actor: authorising them is the caller's job.
//
// # Integration contract
//
//   - When a guest's session ends for any reason (left, kicked, banned,
//     expired, evicted) the web layer must call Leave or Kick with that
//     session id. Both close every subscription opened for that id, so an
//     SSE handler that ranges over the channel returns. The web layer must
//     still cancel the HTTP stream itself (websession.Manager.Watch or
//     Config.OnSessionEnd): a subscription opened with another id, or
//     re-opened after the removal, is not tied to the session.
//   - Subscriptions are capped per id (Options.MaxSubsPerGuest); opening one
//     more closes the oldest.
//   - Pass a stable device key to JoinDevice (for example the guest's remote
//     IP) so that leaving and joining again does not reset the guest's place
//     in the round-robin or their proposal allowance. Guests sharing a
//     device key share one turn, one proposal allowance and one skip vote.
//     Without a device key a guest that comes back is a newcomer: it goes to
//     the back of the line, but proposals it left behind under
//     Rules.KeepProposalsOnLeave no longer count against it.
//   - Report each play with a distinct NowPlaying.PlayID so the vote-skip
//     tally is reset even when the same track plays twice in a row.
package party

import (
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// HostID is the participant id of the host. The host may propose and vote
// without joining, is exempt from the per-guest proposal limit and does not
// count as a guest for vote-skip.
const HostID = "host"

const (
	defaultMaxPool   = 500
	maxPlayedHistory = 500
	// demoteScore is the score at or below which an entry loses its place
	// in the round-robin (see Rules.TakeTurns).
	demoteScore = -2
	// defaultMaxSubsPerGuest caps the subscriptions of one guest id.
	defaultMaxSubsPerGuest = 4
	// maxSharedSubs caps the subscriptions of HostID and of the neutral
	// viewer "", which are shared by several devices.
	maxSharedSubs = 64
	// maxIdleDevices bounds the turn state kept for device keys that have
	// neither a guest nor a proposal in the party any more.
	maxIdleDevices = 256
	// defaultVoteSkipMinVotes is the default of Rules.VoteSkipMinVotes.
	defaultVoteSkipMinVotes = 2
)

// Rules are the host-configurable rules of a party.
type Rules struct {
	// TakeTurns interleaves proposers round-robin so nobody monopolises
	// the pool.
	//
	// Combined with Votes: the round-robin decides whose turn it is and
	// votes only order each proposer's own entries, so votes cannot buy an
	// extra turn. The exception is an entry voted down to a score of -2 or
	// lower: it loses its place in the rotation and goes behind every entry
	// that is not voted down (the proposer's next entry takes the turn
	// instead). Voted-down entries are ordered by score, then age.
	TakeTurns bool `json:"takeTurns"`
	// Votes lets votes reorder the pool (higher score first).
	Votes bool `json:"votes"`
	// VoteSkip lets guests vote to skip the current track.
	VoteSkip bool `json:"voteSkip"`
	// VoteSkipThreshold is the fraction of present guests whose skip votes
	// are needed, in (0, 1]. Values outside the range select 0.5.
	VoteSkipThreshold float64 `json:"voteSkipThreshold"`
	// VoteSkipMinVotes is the least number of skip votes that can pass,
	// whatever the threshold, so that one guest out of two cannot skip
	// alone. It is capped at the number of present guests (a lone guest
	// can still skip). Values below 1 select 2.
	VoteSkipMinVotes int `json:"voteSkipMinVotes"`
	// FlowFill asks the caller to fill gaps with Flow when the pool is
	// empty (see NeedsFlow).
	FlowFill bool `json:"flowFill"`
	// MaxPendingPerGuest caps the pending proposals of one guest (of one
	// device, when device keys are used, see JoinDevice). 0 means
	// unlimited.
	MaxPendingPerGuest int `json:"maxPendingPerGuest"`
	// NoDuplicateInPool refuses a track that is already pending or
	// currently playing.
	NoDuplicateInPool bool `json:"noDuplicateInPool"`
	// NoRepeatWithin refuses a track that is among the last N played.
	// 0 disables the check.
	NoRepeatWithin int `json:"noRepeatWithin"`
	// KeepProposalsOnLeave keeps a guest's proposals in the pool when the
	// guest leaves. Otherwise they are dropped (a pinned one stays). Kept
	// proposals still count against MaxPendingPerGuest for the same device
	// key, and are handed back to the device when it joins again.
	KeepProposalsOnLeave bool `json:"keepProposalsOnLeave"`
}

// DefaultRules returns the rules a new party starts with.
func DefaultRules() Rules {
	return Rules{
		TakeTurns:          true,
		Votes:              true,
		VoteSkip:           true,
		VoteSkipThreshold:  0.5,
		VoteSkipMinVotes:   defaultVoteSkipMinVotes,
		FlowFill:           true,
		MaxPendingPerGuest: 3,
		NoDuplicateInPool:  true,
		NoRepeatWithin:     10,
	}
}

func (r Rules) normalized() Rules {
	if !(r.VoteSkipThreshold > 0 && r.VoteSkipThreshold <= 1) {
		r.VoteSkipThreshold = 0.5
	}
	if r.VoteSkipMinVotes < 1 {
		r.VoteSkipMinVotes = defaultVoteSkipMinVotes
	}
	if r.MaxPendingPerGuest < 0 {
		r.MaxPendingPerGuest = 0
	}
	if r.NoRepeatWithin < 0 {
		r.NoRepeatWithin = 0
	}
	if r.NoRepeatWithin > maxPlayedHistory {
		r.NoRepeatWithin = maxPlayedHistory
	}
	return r
}

// Track is a track id plus the display metadata supplied by the caller. The
// party never interprets it beyond comparing IDs.
type Track struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	CoverURL    string `json:"coverUrl,omitempty"`
	DurationSec int    `json:"durationSec,omitempty"`
}

// Entry is a proposal in the pending pool, as returned to the caller.
type Entry struct {
	ID    string `json:"id"`
	Track Track  `json:"track"`
	// ProposerID is the proposer's public id (see PublicID), safe to send
	// to any participant.
	ProposerID string `json:"proposerId"`
	// ProposerGuestID is the id the proposer joined with (the session id).
	// It is for the caller only and is never serialised.
	ProposerGuestID string    `json:"-"`
	ProposerNick    string    `json:"proposerNick"`
	Score           int       `json:"score"`
	CreatedAt       time.Time `json:"createdAt"`
	Pinned          bool      `json:"pinned"`
}

// NowPlaying builds the now-playing record for an entry that just started.
func (e Entry) NowPlaying(startedAt time.Time) *NowPlaying {
	return &NowPlaying{EntryID: e.ID, Track: e.Track, ProposerID: e.ProposerID, ProposerNick: e.ProposerNick, StartedAt: startedAt}
}

// NowPlaying describes the current track. It is supplied by the caller.
type NowPlaying struct {
	// EntryID is the pool entry the track came from, empty for tracks
	// that did not come from the pool (Flow, host queue).
	EntryID string `json:"entryId,omitempty"`
	// PlayID identifies this play. It is an opaque nonce chosen by the
	// caller (a counter, a start timestamp): a report whose PlayID differs
	// from the current one is a new play, which resets the vote-skip tally
	// even when the track is the same. With equal PlayIDs (for example both
	// empty) a play is new when EntryID or Track.ID changes.
	PlayID string `json:"playId,omitempty"`
	Track  Track  `json:"track"`
	// ProposerID is the proposer's public id. SetNowPlaying replaces a
	// guest id found here with its public id.
	ProposerID   string    `json:"proposerId,omitempty"`
	ProposerNick string    `json:"proposerNick,omitempty"`
	FromFlow     bool      `json:"fromFlow,omitempty"`
	StartedAt    time.Time `json:"startedAt"`
}

// SkipStatus is the vote-skip tally for the current track.
type SkipStatus struct {
	Enabled bool `json:"enabled"`
	// Votes counts skip votes of guests that are present.
	Votes int `json:"votes"`
	// Needed is the number of votes that triggers the skip (0 when nobody
	// is present): the threshold share of Present, but at least
	// Rules.VoteSkipMinVotes when that many guests are present.
	Needed int `json:"needed"`
	// Present is the number of present guests. Guests sharing a device key
	// count once, here and in Votes.
	Present int `json:"present"`
	// Passed is true once the threshold was reached for the current track.
	Passed bool `json:"passed"`
}

// EntryView is an Entry as seen by one participant.
type EntryView struct {
	ID string `json:"id"`
	// Position is the 0-based place in play order.
	Position     int       `json:"position"`
	Track        Track     `json:"track"`
	ProposerID   string    `json:"proposerId"`
	ProposerNick string    `json:"proposerNick"`
	Score        int       `json:"score"`
	Upvotes      int       `json:"upvotes"`
	Downvotes    int       `json:"downvotes"`
	CreatedAt    time.Time `json:"createdAt"`
	// Pinned marks the entry locked in as next.
	Pinned bool `json:"pinned"`
	// Yours is true when the viewer proposed the entry.
	Yours bool `json:"yours"`
	// YourVote is the viewer's vote: -1, 0 or +1.
	YourVote int `json:"yourVote"`
}

// GuestView is a guest with the number of pending proposals. ID is the
// guest's public id, never the id it joined with.
type GuestView struct {
	ID      string `json:"id"`
	Nick    string `json:"nick"`
	Present bool   `json:"present"`
	Pending int    `json:"pending"`
	You     bool   `json:"you,omitempty"`
}

// You is the viewer's own standing in a Snapshot. ID is the viewer's public
// id (HostID for the host).
type You struct {
	ID         string `json:"id"`
	Nick       string `json:"nick,omitempty"`
	IsHost     bool   `json:"isHost"`
	Pending    int    `json:"pending"`
	MaxPending int    `json:"maxPending"`
	// CanPropose is false when the viewer hit the proposal limit.
	CanPropose bool `json:"canPropose"`
	SkipVoted  bool `json:"skipVoted"`
}

// Snapshot is the full, JSON-serialisable state of a party. Participants are
// identified by public ids only, so a snapshot can be sent to any guest.
type Snapshot struct {
	PartyID   string    `json:"partyId"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
	// Version increases with every change.
	Version    uint64      `json:"version"`
	Ended      bool        `json:"ended"`
	Rules      Rules       `json:"rules"`
	NowPlaying *NowPlaying `json:"nowPlaying"`
	// Entries is the pending pool in play order.
	Entries []EntryView `json:"entries"`
	Guests  []GuestView `json:"guests"`
	Skip    SkipStatus  `json:"skip"`
	// NeedsFlow is true when the pool is empty and FlowFill is on.
	NeedsFlow bool `json:"needsFlow"`
	// You is set when the snapshot was built for a known participant.
	You *You `json:"you,omitempty"`
}

// Options are the party's hooks to the outside.
type Options struct {
	// Clock returns the current time. Default time.Now.
	Clock func() time.Time
	// OnSkip is called once per track when the skip vote passes. It runs
	// on the goroutine whose call tipped the tally, after the party lock
	// is released, so it may call back into the party.
	OnSkip func()
	// MaxPool caps the pending pool. Default 500.
	MaxPool int
	// MaxSubsPerGuest caps the live subscriptions of one guest id; opening
	// one more closes the oldest. Default 4. HostID and the neutral viewer
	// "" are shared by several devices and have a fixed cap of 64.
	MaxSubsPerGuest int
}

type entry struct {
	id       string
	seq      uint64
	track    Track
	proposer string // guest id (or HostID)
	pub      string // proposer's public id
	tkey     string // proposer's turn key, see turnKeyFor
	nick     string
	votes    map[string]int
	created  time.Time
}

func (e *entry) tally() (score, up, down int) {
	for _, v := range e.votes {
		if v > 0 {
			up++
		} else if v < 0 {
			down++
		}
	}
	return up - down, up, down
}

type guest struct {
	id      string
	pub     string // public id, "g<seq>"
	tkey    string // turn key, see turnKeyFor
	nick    string
	present bool
	seq     uint64
}

// turnKeyFor returns the key that turn state and the proposal allowance are
// accounted under: the device key when the caller supplied one, the guest id
// otherwise. The prefixes keep the two namespaces apart.
func turnKeyFor(id, deviceKey string) string {
	if deviceKey != "" {
		return "d:" + deviceKey
	}
	return "g:" + id
}

type subscriber struct {
	forID string
	ch    chan Snapshot
}

// Party is one listening party. It is safe for concurrent use.
type Party struct {
	id      string
	name    string
	created time.Time
	opts    Options

	mu       sync.Mutex
	rules    Rules
	ended    bool
	version  uint64
	entries  map[string]*entry
	entrySeq uint64
	pinned   string   // entry id locked in as next, or ""
	fixed    []string // host-arranged head of the pool, in order
	guests   map[string]*guest
	pubs     map[string]string // public id -> guest id, live guests only
	guestSeq uint64
	// served records, per turn key, when the proposer last had an entry
	// chosen as next, as a logical clock; round-robin serves the least
	// recently served. A key enters at the current serveSeq, that is at the
	// back of the line. Keys are pruned by pruneTurnsLocked.
	served   map[string]uint64
	serveSeq uint64
	played   []string // recently played track ids, oldest first
	now      *NowPlaying
	skips    map[string]bool
	skipDone bool
	subs     map[uint64]*subscriber
	subSeq   uint64
}

// New creates a party. The id is chosen by the caller.
func New(id, name string, rules Rules, opts Options) *Party {
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.MaxPool <= 0 {
		opts.MaxPool = defaultMaxPool
	}
	if opts.MaxSubsPerGuest <= 0 {
		opts.MaxSubsPerGuest = defaultMaxSubsPerGuest
	}
	return &Party{
		id:      id,
		name:    name,
		created: opts.Clock(),
		opts:    opts,
		rules:   rules.normalized(),
		entries: map[string]*entry{},
		guests:  map[string]*guest{},
		pubs:    map[string]string{},
		served:  map[string]uint64{},
		skips:   map[string]bool{},
		subs:    map[uint64]*subscriber{},
	}
}

// ID returns the party id.
func (p *Party) ID() string { return p.id }

// Name returns the party name.
func (p *Party) Name() string { return p.name }

// CreatedAt returns the creation time.
func (p *Party) CreatedAt() time.Time { return p.created }

// Rules returns the current rules.
func (p *Party) Rules() Rules {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.rules
}

// Ended reports whether End was called.
func (p *Party) Ended() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ended
}

// SetRules replaces the rules (host). Existing proposals are kept even if
// they exceed a tightened limit; the pinned entry is not affected.
func (p *Party) SetRules(r Rules) error {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return ErrEnded
	}
	p.rules = r.normalized()
	p.finish(true)
	return nil
}

// ---- guests ----

// Join adds a guest, or marks a known guest present again and updates the
// nickname. The nickname is expected to be validated by the caller. It is
// JoinDevice without a device key.
func (p *Party) Join(guestID, nick string) error { return p.JoinDevice(guestID, nick, "") }

// JoinDevice is Join with a device key: an opaque string, stable for one
// physical device across sessions (for example its remote IP), or "" for
// none. Never send it to clients.
//
// A new guest goes to the back of the round-robin. With a device key, a
// device that was in the party before keeps its previous place in the
// rotation instead, its pending-proposal count, and gets back the proposals
// it left in the pool (Rules.KeepProposalsOnLeave). Live guests with the
// same device key share one turn, one MaxPendingPerGuest allowance and one
// skip vote. The device key of a known guest is not changed.
func (p *Party) JoinDevice(guestID, nick, deviceKey string) error {
	if guestID == "" || guestID == HostID {
		return errInvalid("guest_id")
	}
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return ErrEnded
	}
	g := p.guests[guestID]
	if g == nil {
		p.guestSeq++
		g = &guest{id: guestID, seq: p.guestSeq, pub: "g" + itoa(p.guestSeq), tkey: turnKeyFor(guestID, deviceKey)}
		p.guests[guestID] = g
		p.pubs[g.pub] = guestID
		if _, ok := p.served[g.tkey]; !ok {
			p.served[g.tkey] = p.serveSeq // newcomers go to the back
		}
		if deviceKey != "" {
			// Hand back the proposals this device left behind.
			for _, e := range p.entries {
				if e.tkey != g.tkey || e.proposer == HostID || p.guests[e.proposer] != nil {
					continue
				}
				if v, ok := e.votes[e.proposer]; ok {
					delete(e.votes, e.proposer)
					e.votes[guestID] = v
				}
				e.proposer, e.pub, e.nick = guestID, g.pub, nick
			}
		}
	}
	g.nick, g.present = nick, true
	p.finish(true)
	return nil
}

// SetPresent records whether a guest is currently connected. Only present
// guests count for the vote-skip threshold.
func (p *Party) SetPresent(guestID string, present bool) error {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return ErrEnded
	}
	g := p.guests[guestID]
	if g == nil {
		p.mu.Unlock()
		return errNotFound("guest")
	}
	if g.present == present {
		p.mu.Unlock()
		return nil
	}
	g.present = present
	p.finish(true)
	return nil
}

// PublicID returns the public id of a live guest (HostID maps to itself).
// Public ids are per party, opaque ("g7") and are what snapshots carry.
func (p *Party) PublicID(guestID string) (string, bool) {
	if guestID == HostID {
		return HostID, true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if g := p.guests[guestID]; g != nil {
		return g.pub, true
	}
	return "", false
}

// GuestID resolves a public id taken from a snapshot back to the id the
// guest joined with, for host actions such as Kick. It only knows live
// guests.
func (p *Party) GuestID(publicID string) (string, bool) {
	if publicID == HostID {
		return HostID, true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	id, ok := p.pubs[publicID]
	return id, ok
}

// Leave removes a guest who left on their own. Their votes are withdrawn.
// Their proposals stay or go according to Rules.KeepProposalsOnLeave; a
// pinned proposal always stays. Every subscription opened for the guest id
// is closed.
func (p *Party) Leave(guestID string) error {
	return p.removeGuest(guestID, false)
}

// Kick removes a guest on the host's behalf, with all their proposals
// (pinned included) and votes. Every subscription opened for the guest id is
// closed, without a further snapshot.
func (p *Party) Kick(guestID string) error {
	return p.removeGuest(guestID, true)
}

func (p *Party) removeGuest(guestID string, kicked bool) error {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return ErrEnded
	}
	g := p.guests[guestID]
	if g == nil {
		p.mu.Unlock()
		return errNotFound("guest")
	}
	delete(p.guests, guestID)
	delete(p.pubs, g.pub)
	delete(p.skips, guestID)
	for _, e := range p.entries {
		if e.proposer == guestID {
			if kicked || (!p.rules.KeepProposalsOnLeave && e.id != p.pinned) {
				p.removeEntryLocked(e.id)
			}
			continue
		}
		delete(e.votes, guestID)
	}
	for key, s := range p.subs {
		if s.forID == guestID {
			p.closeSubLocked(key, true)
		}
	}
	p.pruneTurnsLocked()
	p.finish(true)
	return nil
}

// ---- proposals ----

// Propose adds a track to the pool on behalf of a guest (or HostID). The
// proposer's own +1 is recorded automatically.
func (p *Party) Propose(proposerID string, t Track) (Entry, error) {
	if t.ID == "" {
		return Entry{}, errInvalid("track_id")
	}
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return Entry{}, ErrEnded
	}
	nick, ok := p.participantLocked(proposerID)
	if !ok {
		p.mu.Unlock()
		return Entry{}, errNotAllowed("not_a_guest")
	}
	if err := p.canProposeLocked(proposerID, t.ID); err != nil {
		p.mu.Unlock()
		return Entry{}, err
	}
	p.entrySeq++
	e := &entry{
		id:       "e" + itoa(p.entrySeq),
		seq:      p.entrySeq,
		track:    t,
		proposer: proposerID,
		pub:      p.publicLocked(proposerID),
		tkey:     p.tkeyLocked(proposerID),
		nick:     nick,
		votes:    map[string]int{proposerID: 1},
		created:  p.opts.Clock(),
	}
	p.entries[e.id] = e
	if _, ok := p.served[e.tkey]; !ok {
		p.served[e.tkey] = p.serveSeq
	}
	out := p.exportLocked(e)
	p.finish(false)
	return out, nil
}

func (p *Party) canProposeLocked(proposerID, trackID string) error {
	if len(p.entries) >= p.opts.MaxPool {
		return errLimit("pool_full")
	}
	if max := p.rules.MaxPendingPerGuest; max > 0 && proposerID != HostID && p.pendingLocked(proposerID) >= max {
		return errLimit("max_pending")
	}
	if p.rules.NoDuplicateInPool {
		for _, e := range p.entries {
			if e.track.ID == trackID {
				return errDuplicate("in_pool")
			}
		}
		if p.now != nil && p.now.Track.ID == trackID {
			return errDuplicate("now_playing")
		}
	}
	if n := p.rules.NoRepeatWithin; n > 0 {
		start := len(p.played) - n
		if start < 0 {
			start = 0
		}
		for _, id := range p.played[start:] {
			if id == trackID {
				return errDuplicate("recently_played")
			}
		}
	}
	return nil
}

// Vote records a participant's vote on an entry: +1, -1, or 0 to clear it.
// One vote per participant per entry; a new vote replaces the old one. The
// proposer's automatic +1 cannot be changed. It returns the new score.
func (p *Party) Vote(voterID, entryID string, value int) (int, error) {
	if value < -1 || value > 1 {
		return 0, errInvalid("vote_value")
	}
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return 0, ErrEnded
	}
	if !p.rules.Votes {
		p.mu.Unlock()
		return 0, errNotAllowed("votes_disabled")
	}
	if _, ok := p.participantLocked(voterID); !ok {
		p.mu.Unlock()
		return 0, errNotAllowed("not_a_guest")
	}
	e := p.entries[entryID]
	if e == nil {
		p.mu.Unlock()
		return 0, errNotFound("entry")
	}
	if e.proposer == voterID {
		p.mu.Unlock()
		return 0, errNotAllowed("own_entry")
	}
	if value == 0 {
		delete(e.votes, voterID)
	} else {
		e.votes[voterID] = value
	}
	score, _, _ := e.tally()
	p.finish(false)
	return score, nil
}

// Retract removes a participant's own proposal. The pinned entry cannot be
// retracted (it may already be preloading); the host can still Remove it.
func (p *Party) Retract(proposerID, entryID string) error {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return ErrEnded
	}
	e := p.entries[entryID]
	if e == nil {
		p.mu.Unlock()
		return errNotFound("entry")
	}
	if e.proposer != proposerID {
		p.mu.Unlock()
		return errNotAllowed("not_yours")
	}
	if e.id == p.pinned {
		p.mu.Unlock()
		return errNotAllowed("pinned")
	}
	p.removeEntryLocked(entryID)
	p.pruneTurnsLocked()
	p.finish(false)
	return nil
}

// Remove deletes any entry, pinned or not (host).
func (p *Party) Remove(entryID string) error {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return ErrEnded
	}
	if p.entries[entryID] == nil {
		p.mu.Unlock()
		return errNotFound("entry")
	}
	p.removeEntryLocked(entryID)
	p.pruneTurnsLocked()
	p.finish(false)
	return nil
}

// Move puts an entry at the given 0-based position of the play order (host).
// The entry and everything above it become a host-arranged head that votes
// and turns no longer reorder; entries below stay automatic. The pinned
// entry cannot be moved and nothing can be moved above it. Out-of-range
// positions are clamped.
func (p *Party) Move(entryID string, index int) error {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return ErrEnded
	}
	if p.entries[entryID] == nil {
		p.mu.Unlock()
		return errNotFound("entry")
	}
	if entryID == p.pinned {
		p.mu.Unlock()
		return errNotAllowed("pinned")
	}
	p.moveLocked(entryID, index)
	p.finish(false)
	return nil
}

// Promote makes an entry play next: first in the pool, or right after the
// pinned entry (host).
func (p *Party) Promote(entryID string) error { return p.Move(entryID, 0) }

// ResetOrder drops the host-arranged head so the whole pool is ordered by
// the rules again (host). The pinned entry stays pinned.
func (p *Party) ResetOrder() {
	p.mu.Lock()
	if p.ended || len(p.fixed) == 0 {
		p.mu.Unlock()
		return
	}
	p.fixed = nil
	p.finish(false)
}

func (p *Party) moveLocked(entryID string, index int) {
	order := p.orderLocked()
	lo := 0
	if p.pinned != "" {
		lo = 1
	}
	if index < lo {
		index = lo
	}
	if index > len(order)-1 {
		index = len(order) - 1
	}
	from := 0
	for i, e := range order {
		if e.id == entryID {
			from = i
		}
	}
	fixedEnd := lo + len(p.fixed) // positions [lo, fixedEnd) are host-arranged
	moved := order[from]
	order = append(order[:from], order[from+1:]...)
	order = append(order[:index], append([]*entry{moved}, order[index:]...)...)

	newEnd := fixedEnd
	if from >= fixedEnd {
		newEnd++
	}
	if index+1 > newEnd {
		newEnd = index + 1
	}
	p.fixed = p.fixed[:0]
	for _, e := range order[lo:newEnd] {
		p.fixed = append(p.fixed, e.id)
	}
}

// ---- playback ----

// PinNext chooses the entry that plays next and pins it: from now on it
// keeps the first position whatever votes, turns or host moves happen, so a
// player that preloads it does not have to throw the work away. Calling it
// again returns the same entry until PopNext, Unpin, or the host removes it.
// It reports false when the pool is empty.
func (p *Party) PinNext() (Entry, bool) {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return Entry{}, false
	}
	if p.pinned != "" {
		out := p.exportLocked(p.entries[p.pinned])
		p.mu.Unlock()
		return out, true
	}
	e := p.pinLocked()
	if e == nil {
		p.mu.Unlock()
		return Entry{}, false
	}
	out := p.exportLocked(e)
	p.finish(false)
	return out, true
}

// PopNext removes and returns the next entry: the pinned one if there is
// one, the head of the pool otherwise. The track is recorded as played for
// the duplicate policy. The caller is expected to report it with
// SetNowPlaying once it actually starts. It reports false when the pool is
// empty.
func (p *Party) PopNext() (Entry, bool) {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return Entry{}, false
	}
	e := p.entries[p.pinned]
	if e == nil {
		e = p.pinLocked()
	}
	if e == nil {
		p.mu.Unlock()
		return Entry{}, false
	}
	out := p.exportLocked(e)
	p.removeEntryLocked(e.id)
	p.recordPlayedLocked(e.track.ID)
	p.pruneTurnsLocked()
	p.finish(false)
	return out, true
}

// Unpin releases the pinned entry back into the pool, for when the player
// drops its preloaded track.
func (p *Party) Unpin() {
	p.mu.Lock()
	if p.ended || p.pinned == "" {
		p.mu.Unlock()
		return
	}
	p.pinned = ""
	p.finish(false)
}

// NeedsFlow reports whether the caller should fill the gap with Flow: the
// pool is empty and Rules.FlowFill is on.
func (p *Party) NeedsFlow() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.needsFlowLocked()
}

// SetNowPlaying reports the current track (nil when nothing plays). When a
// new play starts the vote-skip tally is reset. A report is a new play when
// its PlayID differs from the current one, or when EntryID or Track.ID
// changes; reporting the same play again (progress updates) keeps the tally.
// Callers should set a distinct PlayID per play: without it the same track
// played twice in a row from outside the pool looks like one play and a
// passed skip vote stays latched. Tracks that did not come from the pool
// (empty EntryID) are recorded as played here, once per play.
func (p *Party) SetNowPlaying(np *NowPlaying) {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return
	}
	changed := (np == nil) != (p.now == nil) ||
		(np != nil && (np.PlayID != p.now.PlayID || np.EntryID != p.now.EntryID || np.Track.ID != p.now.Track.ID))
	if np != nil {
		cp := *np
		np = &cp
		if g := p.guests[np.ProposerID]; g != nil {
			np.ProposerID = g.pub // never publish a guest id
		}
		if changed && np.EntryID == "" && np.Track.ID != "" {
			p.recordPlayedLocked(np.Track.ID)
		}
	}
	p.now = np
	if changed {
		p.skips = map[string]bool{}
		p.skipDone = false
	}
	p.finish(false)
}

// VoteSkip records a guest's vote to skip the current track and returns the
// tally. Voting twice is harmless. When the vote reaches the threshold the
// returned status has Passed set and Options.OnSkip is called, once per
// track.
func (p *Party) VoteSkip(guestID string) (SkipStatus, error) {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return SkipStatus{}, ErrEnded
	}
	if !p.rules.VoteSkip {
		p.mu.Unlock()
		return SkipStatus{}, errNotAllowed("vote_skip_disabled")
	}
	if p.guests[guestID] == nil {
		p.mu.Unlock()
		return SkipStatus{}, errNotAllowed("not_a_guest")
	}
	if p.now == nil {
		p.mu.Unlock()
		return SkipStatus{}, errNotAllowed("nothing_playing")
	}
	if p.skips[guestID] {
		st := p.skipStatusLocked()
		p.mu.Unlock()
		return st, nil
	}
	p.skips[guestID] = true
	p.guests[guestID].present = true
	fire := p.checkSkipLocked()
	st := p.skipStatusLocked()
	p.publishLocked()
	p.mu.Unlock()
	if fire && p.opts.OnSkip != nil {
		p.opts.OnSkip()
	}
	return st, nil
}

// ---- snapshots ----

// Snapshot returns the state of the party as seen by forID (a guest id or
// HostID): entries proposed by the viewer are marked Yours and carry the
// viewer's own vote. An empty or unknown forID yields a neutral snapshot.
func (p *Party) Snapshot(forID string) Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshotLocked(forID)
}

// Subscribe returns a channel of snapshots built for forID. The current
// state is delivered immediately, then one snapshot per change. A slow
// reader does not block the party: the channel holds only the latest
// snapshot, older undelivered ones are replaced. The channel is closed by
// cancel, when the party ends (after a final snapshot with Ended set), when
// the guest forID is removed by Leave or Kick (any undelivered snapshot is
// discarded first), or when forID opens more than Options.MaxSubsPerGuest
// subscriptions (the oldest is closed). cancel is idempotent.
//
// Subscribe does not check that forID is a guest: an unknown id gets neutral
// snapshots. The caller must not subscribe for a session that has ended.
func (p *Party) Subscribe(forID string) (snapshots <-chan Snapshot, cancel func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := &subscriber{forID: forID, ch: make(chan Snapshot, 1)}
	s.ch <- p.snapshotLocked(forID)
	if p.ended {
		close(s.ch)
		return s.ch, func() {}
	}
	limit := p.opts.MaxSubsPerGuest
	if forID == HostID || forID == "" {
		limit = maxSharedSubs
	}
	var mine []uint64
	for key, other := range p.subs {
		if other.forID == forID {
			mine = append(mine, key)
		}
	}
	if len(mine) >= limit {
		sort.Slice(mine, func(i, j int) bool { return mine[i] < mine[j] })
		for _, key := range mine[:len(mine)-limit+1] {
			p.closeSubLocked(key, false)
		}
	}
	p.subSeq++
	key := p.subSeq
	p.subs[key] = s
	return s.ch, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if _, ok := p.subs[key]; ok {
			delete(p.subs, key)
			close(s.ch)
		}
	}
}

// End finishes the party: the pool is emptied, a final snapshot is
// published, subscriptions are closed and every later operation fails with
// ErrEnded. It is idempotent.
func (p *Party) End() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended {
		return
	}
	p.ended = true
	p.entries = map[string]*entry{}
	p.pinned, p.fixed, p.now = "", nil, nil
	p.skips = map[string]bool{}
	p.skipDone = false
	p.served = map[string]uint64{}
	p.publishLocked()
	for key := range p.subs {
		p.closeSubLocked(key, false)
	}
}

// ---- internals ----

// finish publishes the change, releases the lock and, when asked to, fires
// OnSkip if the change tipped the skip tally (a guest leaving lowers the
// threshold). The lock must be held; it is released on return.
func (p *Party) finish(checkSkip bool) {
	fire := checkSkip && p.checkSkipLocked()
	p.publishLocked()
	p.mu.Unlock()
	if fire && p.opts.OnSkip != nil {
		p.opts.OnSkip()
	}
}

func (p *Party) publishLocked() {
	p.version++
	for _, s := range p.subs {
		snap := p.snapshotLocked(s.forID)
		select { // drop the stale snapshot, if any
		case <-s.ch:
		default:
		}
		select {
		case s.ch <- snap:
		default:
		}
	}
}

// closeSubLocked ends one subscription. With drain the undelivered snapshot,
// if any, is discarded first so the reader gets nothing more.
func (p *Party) closeSubLocked(key uint64, drain bool) {
	s := p.subs[key]
	if s == nil {
		return
	}
	delete(p.subs, key)
	if drain {
		select {
		case <-s.ch:
		default:
		}
	}
	close(s.ch)
}

// publicLocked returns the public id of a participant, "" when unknown.
func (p *Party) publicLocked(id string) string {
	if id == HostID {
		return HostID
	}
	if g := p.guests[id]; g != nil {
		return g.pub
	}
	return ""
}

// tkeyLocked returns the turn key of a participant.
func (p *Party) tkeyLocked(id string) string {
	if g := p.guests[id]; g != nil {
		return g.tkey
	}
	return turnKeyFor(id, "")
}

// servedLocked returns the turn clock of a key. A key without state is
// treated as just served, so it can never jump the line.
func (p *Party) servedLocked(tkey string) uint64 {
	if v, ok := p.served[tkey]; ok {
		return v
	}
	return p.serveSeq
}

// pruneTurnsLocked drops turn state nobody needs any more: keys of guests
// that left without leaving a proposal behind, and, beyond maxIdleDevices,
// the idle device keys that were served longest ago. A device whose state
// was dropped comes back as a newcomer, at the back of the line.
func (p *Party) pruneTurnsLocked() {
	live := map[string]bool{turnKeyFor(HostID, ""): true}
	for _, g := range p.guests {
		live[g.tkey] = true
	}
	for _, e := range p.entries {
		live[e.tkey] = true
	}
	var idle []string
	for k := range p.served {
		if live[k] {
			continue
		}
		if !strings.HasPrefix(k, "d:") {
			delete(p.served, k)
			continue
		}
		idle = append(idle, k)
	}
	if len(idle) <= maxIdleDevices {
		return
	}
	sort.Slice(idle, func(i, j int) bool {
		if a, b := p.served[idle[i]], p.served[idle[j]]; a != b {
			return a < b
		}
		return idle[i] < idle[j]
	})
	for _, k := range idle[:len(idle)-maxIdleDevices] {
		delete(p.served, k)
	}
}

// participantLocked resolves a proposer/voter id to its nickname.
func (p *Party) participantLocked(id string) (nick string, ok bool) {
	if id == HostID {
		return "", true
	}
	if g := p.guests[id]; g != nil {
		return g.nick, true
	}
	return "", false
}

// pendingLocked counts the pending proposals accounted to a participant:
// everything under the same turn key, which includes proposals a previous
// session of the same device left in the pool.
func (p *Party) pendingLocked(proposerID string) int {
	n := 0
	tkey := p.tkeyLocked(proposerID)
	for _, e := range p.entries {
		if e.tkey == tkey {
			n++
		}
	}
	return n
}

func (p *Party) removeEntryLocked(id string) {
	delete(p.entries, id)
	if p.pinned == id {
		p.pinned = ""
	}
	for i, f := range p.fixed {
		if f == id {
			p.fixed = append(p.fixed[:i], p.fixed[i+1:]...)
			break
		}
	}
}

// pinLocked pins the head of the pool and returns it, or nil when empty.
func (p *Party) pinLocked() *entry {
	order := p.orderLocked()
	if len(order) == 0 {
		return nil
	}
	head := order[0]
	if len(p.fixed) > 0 && p.fixed[0] == head.id {
		p.fixed = p.fixed[1:]
	}
	p.pinned = head.id
	p.serveSeq++
	p.served[head.tkey] = p.serveSeq
	return head
}

func (p *Party) recordPlayedLocked(trackID string) {
	p.played = append(p.played, trackID)
	if over := len(p.played) - maxPlayedHistory; over > 0 {
		p.played = append(p.played[:0], p.played[over:]...)
	}
}

func (p *Party) needsFlowLocked() bool {
	return !p.ended && p.rules.FlowFill && len(p.entries) == 0
}

// orderLocked returns the pool in play order: the pinned entry, then the
// host-arranged head, then everything else ordered by the rules. The result
// is fully determined by the party state (ties are broken by proposal
// order), so repeated calls agree.
func (p *Party) orderLocked() []*entry {
	out := make([]*entry, 0, len(p.entries))
	placed := map[string]bool{}
	if e := p.entries[p.pinned]; e != nil {
		out = append(out, e)
		placed[e.id] = true
	}
	for _, id := range p.fixed {
		if e := p.entries[id]; e != nil && !placed[id] {
			out = append(out, e)
			placed[id] = true
		}
	}
	rest := make([]*entry, 0, len(p.entries)-len(out))
	for _, e := range p.entries {
		if !placed[e.id] {
			rest = append(rest, e)
		}
	}
	scores := map[string]int{}
	if p.rules.Votes {
		for _, e := range rest {
			scores[e.id], _, _ = e.tally()
		}
	}
	// Score (when votes count) then age.
	sort.Slice(rest, func(i, j int) bool {
		if si, sj := scores[rest[i].id], scores[rest[j].id]; si != sj {
			return si > sj
		}
		return rest[i].seq < rest[j].seq
	})
	if !p.rules.TakeTurns {
		return append(out, rest...)
	}

	// Round-robin: each proposer's entries keep the order above; proposers
	// (turn keys) take turns, least recently served first, then whoever has
	// waited longest (oldest pending entry). Entries voted down to
	// demoteScore or lower are left out of the rotation and go last, still
	// in the order above.
	groups := map[string][]*entry{}
	oldest := map[string]uint64{}
	var proposers []string
	var demoted []*entry
	rotating := 0
	for _, e := range rest {
		if p.rules.Votes && scores[e.id] <= demoteScore {
			demoted = append(demoted, e)
			continue
		}
		rotating++
		if _, ok := groups[e.tkey]; !ok {
			proposers = append(proposers, e.tkey)
			oldest[e.tkey] = e.seq
		}
		groups[e.tkey] = append(groups[e.tkey], e)
		if e.seq < oldest[e.tkey] {
			oldest[e.tkey] = e.seq
		}
	}
	sort.Slice(proposers, func(i, j int) bool {
		a, b := proposers[i], proposers[j]
		if sa, sb := p.servedLocked(a), p.servedLocked(b); sa != sb {
			return sa < sb
		}
		return oldest[a] < oldest[b]
	})
	for round := 0; rotating > 0; round++ {
		for _, key := range proposers {
			if g := groups[key]; round < len(g) {
				out = append(out, g[round])
				rotating--
			}
		}
	}
	return append(out, demoted...)
}

// skipStatusLocked tallies the skip vote. Guests are counted per turn key,
// so several sessions of one device are one presence and one vote.
func (p *Party) skipStatusLocked() SkipStatus {
	present, votes := map[string]bool{}, map[string]bool{}
	for _, g := range p.guests {
		if g.present {
			present[g.tkey] = true
		}
	}
	for id := range p.skips {
		if g := p.guests[id]; g != nil && g.present {
			votes[g.tkey] = true
		}
	}
	st := SkipStatus{Enabled: p.rules.VoteSkip, Present: len(present), Votes: len(votes), Passed: p.skipDone}
	if st.Present > 0 {
		st.Needed = int(math.Ceil(p.rules.VoteSkipThreshold*float64(st.Present) - 1e-9))
		floor := p.rules.VoteSkipMinVotes
		if floor > st.Present {
			floor = st.Present
		}
		if st.Needed < floor {
			st.Needed = floor
		}
		if st.Needed < 1 {
			st.Needed = 1
		}
	}
	return st
}

// checkSkipLocked reports whether the skip vote passes right now for the
// first time on this track, and latches it.
func (p *Party) checkSkipLocked() bool {
	if p.ended || p.skipDone || p.now == nil || !p.rules.VoteSkip {
		return false
	}
	st := p.skipStatusLocked()
	if st.Needed == 0 || st.Votes < st.Needed {
		return false
	}
	p.skipDone = true
	return true
}

func (p *Party) exportLocked(e *entry) Entry {
	score, _, _ := e.tally()
	return Entry{ID: e.id, Track: e.track, ProposerID: e.pub, ProposerGuestID: e.proposer, ProposerNick: e.nick, Score: score, CreatedAt: e.created, Pinned: e.id == p.pinned}
}

func (p *Party) snapshotLocked(forID string) Snapshot {
	snap := Snapshot{
		PartyID:   p.id,
		Name:      p.name,
		CreatedAt: p.created,
		Version:   p.version,
		Ended:     p.ended,
		Rules:     p.rules,
		Entries:   []EntryView{},
		Guests:    []GuestView{},
		Skip:      p.skipStatusLocked(),
		NeedsFlow: p.needsFlowLocked(),
	}
	if p.now != nil {
		cp := *p.now
		snap.NowPlaying = &cp
	}
	for i, e := range p.orderLocked() {
		score, up, down := e.tally()
		snap.Entries = append(snap.Entries, EntryView{
			ID:           e.id,
			Position:     i,
			Track:        e.track,
			ProposerID:   e.pub,
			ProposerNick: e.nick,
			Score:        score,
			Upvotes:      up,
			Downvotes:    down,
			CreatedAt:    e.created,
			Pinned:       e.id == p.pinned,
			Yours:        forID != "" && e.proposer == forID,
			YourVote:     e.votes[forID],
		})
	}
	guests := make([]*guest, 0, len(p.guests))
	for _, g := range p.guests {
		guests = append(guests, g)
	}
	sort.Slice(guests, func(i, j int) bool { return guests[i].seq < guests[j].seq })
	for _, g := range guests {
		snap.Guests = append(snap.Guests, GuestView{ID: g.pub, Nick: g.nick, Present: g.present, Pending: p.pendingLocked(g.id), You: g.id == forID})
	}
	if nick, ok := p.participantLocked(forID); ok {
		you := &You{ID: p.publicLocked(forID), Nick: nick, IsHost: forID == HostID, Pending: p.pendingLocked(forID), SkipVoted: p.skips[forID]}
		if !you.IsHost {
			you.MaxPending = p.rules.MaxPendingPerGuest
		}
		you.CanPropose = !p.ended && len(p.entries) < p.opts.MaxPool && (you.MaxPending == 0 || you.Pending < you.MaxPending)
		snap.You = you
	}
	return snap
}

func itoa(n uint64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// ---- errors ----

// Kind classifies an Error.
type Kind string

const (
	KindLimitReached Kind = "limit_reached"
	KindDuplicate    Kind = "duplicate"
	KindNotFound     Kind = "not_found"
	KindNotAllowed   Kind = "not_allowed"
	KindEnded        Kind = "ended"
	KindInvalid      Kind = "invalid"
)

// Error is the error type of this package. Kind is the category to branch
// on; Reason is a stable machine-readable detail ("max_pending",
// "recently_played", "pinned", ...) suitable for an API response.
type Error struct {
	Kind   Kind
	Reason string
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("party: ")
	b.WriteString(string(e.Kind))
	if e.Reason != "" {
		b.WriteString(" (")
		b.WriteString(e.Reason)
		b.WriteString(")")
	}
	return b.String()
}

// Is makes errors.Is match on Kind, so errors.Is(err, ErrDuplicate) is true
// for every duplicate error whatever its Reason.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Kind == e.Kind
}

// Sentinels for errors.Is.
var (
	// ErrLimitReached: the guest's proposal limit or the pool cap is hit.
	ErrLimitReached = &Error{Kind: KindLimitReached}
	// ErrDuplicate: the track is already pending, playing, or was played
	// too recently.
	ErrDuplicate = &Error{Kind: KindDuplicate}
	// ErrNotFound: no such entry or guest.
	ErrNotFound = &Error{Kind: KindNotFound}
	// ErrNotAllowed: the participant may not do this (not a guest, not
	// their entry, feature disabled, entry pinned, ...).
	ErrNotAllowed = &Error{Kind: KindNotAllowed}
	// ErrEnded: the party is over.
	ErrEnded = &Error{Kind: KindEnded}
	// ErrInvalid: malformed input.
	ErrInvalid = &Error{Kind: KindInvalid}
)

func errLimit(reason string) error      { return &Error{Kind: KindLimitReached, Reason: reason} }
func errDuplicate(reason string) error  { return &Error{Kind: KindDuplicate, Reason: reason} }
func errNotFound(reason string) error   { return &Error{Kind: KindNotFound, Reason: reason} }
func errNotAllowed(reason string) error { return &Error{Kind: KindNotAllowed, Reason: reason} }
func errInvalid(reason string) error    { return &Error{Kind: KindInvalid, Reason: reason} }
