package deezer

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
)

// Deezer Family profiles.
//
// The members of a Family plan that have no login of their own ("profiles")
// are reached through the ARL of the plan's admin: a profile has no credential.
// The web player's "Who's listening?" picker does this:
//
//  1. deezer.getChildAccounts lists the members (USER_ID, BLOG_NAME,
//     USER_PICTURE, IS_KID, PARENT_ID, EXTRA_FAMILY.IS_LOGGABLE_AS).
//  2. user.loginMulti {"account_id": <USER_ID>} rebinds the current gw session
//     (the sid cookie) to that member.
//  3. deezer.getUserData on the same sid then answers as the member, with the
//     member's api and license tokens.
//
// Pipe signs in as a profile with the admin's ARL plus the profile id (pipe.go).
//
// Evidence: Deezer's own web bundle (user.loginMulti / deezer.getChildAccounts
// call sites), music-assistant/server#6738 with deezer-python-gql >= 0.20, and
// Cycl0o0/OpenDeezer#73, which this follows. The list call and the
// MULTI_ACCOUNT block were checked against a live Family account.

// ErrProfileUnavailable is returned by Login when the selected Family profile
// cannot be entered with this ARL (another account, a member removed from the
// plan, a member with its own login). Nothing is committed: a client that was
// logged in keeps its session, a new one stays logged out.
var ErrProfileUnavailable = errors.New("family profile unavailable")

// Profile is one member of the Deezer Family plan the session can act as.
type Profile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Picture string `json:"picture"` // avatar URL, "" when the member has none
	Kid     bool   `json:"kid"`
	Admin   bool   `json:"admin"`   // the plan's owner
	Current bool   `json:"current"` // the profile the session is acting as
}

// looseBool decodes a gw flag that may arrive as true/false, 0/1 or "0"/"1".
type looseBool bool

func (b *looseBool) UnmarshalJSON(data []byte) error {
	switch strings.Trim(strings.TrimSpace(string(data)), `"`) {
	case "true", "1":
		*b = true
	default:
		*b = false
	}
	return nil
}

// validProfileID reports whether id is a plain numeric Deezer user id, so it
// can be embedded in a gw JSON body as a number.
func validProfileID(id string) bool {
	if id == "" || id == "0" {
		return false
	}
	_, err := strconv.ParseUint(id, 10, 64)
	return err == nil
}

func profilePictureURL(md5 string) string {
	if md5 == "" {
		return ""
	}
	for _, r := range md5 { // only ever a hex digest; never build a URL from anything else
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return ""
		}
	}
	return "https://e-cdns-images.dzcdn.net/images/user/" + md5 + "/120x120-000000-80-0-0.jpg"
}

// SetProfile selects the Family profile Login enters after signing in with the
// ARL. owner is the user id the ARL itself signs in as: a selection saved for
// another account is never applied. Empty values select the ARL's own user.
// It does not log in.
func (c *Client) SetProfile(owner, id string) error {
	owner, id = strings.TrimSpace(owner), strings.TrimSpace(id)
	if id == "" || owner == "" || id == owner {
		owner, id = "", ""
	} else if !validProfileID(id) || !validProfileID(owner) {
		return fmt.Errorf("invalid profile id")
	}
	c.mu.Lock()
	c.profileOwner, c.profileID = owner, id
	c.mu.Unlock()
	return nil
}

// ProfileSelection returns what SetProfile stored ("" , "" = the ARL's user).
func (c *Client) ProfileSelection() (owner, id string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.profileOwner, c.profileID
}

// BaseUserID is the user the ARL itself signs in as (the plan's admin when a
// profile is active). Empty before Login.
func (c *Client) BaseUserID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.baseUserID
}

// Profiles lists the Family profiles this session can switch between, as of
// the last Login, with the active one flagged. Empty for an account without
// profiles.
func (c *Client) Profiles() []Profile {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.family || len(c.profiles) < 2 {
		return []Profile{}
	}
	out := make([]Profile, len(c.profiles))
	for i, p := range c.profiles {
		p.Current = p.ID == c.userID
		out[i] = p
	}
	return out
}

// WithProfile returns a new, logged-out client for the same ARL that will enter
// the given profile on Login ("" or the ARL's own user id = no profile). The
// receiver is left untouched, so a failed switch costs nothing.
func (c *Client) WithProfile(id string) (*Client, error) {
	n := New(c.arl)
	n.http = c.http
	n.restURLOverride, n.gwURLTest = c.restURLOverride, c.gwURLTest
	n.pipeAuthURLTest, n.pipeURLTest = c.pipeAuthURLTest, c.pipeURLTest
	n.SetQuality(c.Quality())
	n.SetAdsDisabled(c.adsDisabled.Load())
	if err := n.SetProfile(c.BaseUserID(), id); err != nil {
		return nil, err
	}
	return n, nil
}

// actingProfile returns the active profile id, or "" when the session acts as
// the ARL's own user.
func (c *Client) actingProfile() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.userID == "" || c.baseUserID == "" || c.userID == c.baseUserID {
		return ""
	}
	return c.userID
}

// Login authenticates with the ARL and fetches api_token + license_token + sid
// + user id. When a Family profile is selected (SetProfile) the fresh session
// is then rebound to it with user.loginMulti and the user data read again on
// the same sid, so every re-login (gw's stale-token retry included) lands on
// the chosen profile, never silently on the admin.
//
// Every step works on staged values and only the final session is committed:
// concurrent readers never see the admin's identity in the middle of a switch.
// A profile that cannot be entered fails the login with ErrProfileUnavailable.
func (c *Client) Login() error {
	c.loginMu.Lock()
	defer c.loginMu.Unlock()

	base, err := c.fetchSession(c.sessionCookie(""), "")
	if err != nil {
		return err
	}
	var profiles []Profile
	listed := false
	if base.family {
		// Listed from the ARL's own session, before any switch: it is the set of
		// ids a switch is allowed to target.
		if profiles, err = c.listProfiles(base); err != nil {
			odlog.Warn("deezer: could not list the family profiles: %v", redactErr(err))
		} else {
			listed = true
		}
	}

	owner, want := c.ProfileSelection()
	s := base
	if want != "" && want != base.userID {
		if owner != base.userID {
			return fmt.Errorf("%w: it belongs to another account", ErrProfileUnavailable)
		}
		if listed && !hasProfile(profiles, want) {
			return fmt.Errorf("%w: not a profile of this account", ErrProfileUnavailable)
		}
		body, sid, err := c.gwDo(base.apiToken, c.sessionCookie(base.sid), "user.loginMulti", `{"account_id":`+want+`}`)
		if err != nil {
			return err
		}
		if gwErr := gwError(body); gwErr != "" {
			return fmt.Errorf("%w: user.loginMulti was refused", ErrProfileUnavailable)
		}
		if sid == "" {
			sid = base.sid
		}
		// The same session, now bound to the profile: read its identity and tokens.
		if s, err = c.fetchSession(c.sessionCookie(sid), sid); err != nil {
			return err
		}
		if s.userID != want {
			return fmt.Errorf("%w: the session did not switch", ErrProfileUnavailable)
		}
	}

	c.mu.Lock()
	changed := c.userID != "" && c.userID != s.userID
	c.sid = s.sid
	c.apiToken = s.apiToken
	c.userID = s.userID
	c.licenseToken = s.licenseToken
	c.userName = s.userName
	c.canHQ = s.canHQ
	c.canHiFi = s.canHiFi
	c.offerName = s.offerName
	c.baseUserID = base.userID
	c.family = base.family
	if listed || !base.family {
		c.profiles = profiles
	}
	c.mu.Unlock()
	if changed {
		// A Pipe token is issued per user: never reuse the previous one.
		c.pipeMu.Lock()
		c.pipeJWT = ""
		c.pipeMu.Unlock()
	}
	return nil
}

// redactErr keeps an error's class only: a gw error can quote a request URL,
// which carries the api token.
func redactErr(err error) string {
	switch {
	case errors.Is(err, ErrNoNetwork):
		return "network error"
	case errors.Is(err, errProfileList):
		return err.Error()
	}
	return "request failed"
}

var errProfileList = errors.New("unexpected deezer.getChildAccounts response")

func hasProfile(ps []Profile, id string) bool {
	for _, p := range ps {
		if p.ID == id {
			return true
		}
	}
	return false
}

// listProfiles reads deezer.getChildAccounts on the staged session s and keeps
// the members the session may act as. Nothing but the id, the display name,
// the avatar and the kid/admin flags leaves this function.
func (c *Client) listProfiles(s session) ([]Profile, error) {
	body, _, err := c.gwDo(s.apiToken, c.sessionCookie(s.sid), "deezer.getChildAccounts", "{}")
	if err != nil {
		return nil, err
	}
	if gwError(body) != "" {
		return nil, errProfileList
	}
	var env struct {
		Results []struct {
			UserID      json.Number `json:"USER_ID"`
			BlogName    string      `json:"BLOG_NAME"`
			Picture     string      `json:"USER_PICTURE"`
			IsKid       looseBool   `json:"IS_KID"`
			ParentID    json.Number `json:"PARENT_ID"`
			ExtraFamily struct {
				IsLoggableAs looseBool `json:"IS_LOGGABLE_AS"`
			} `json:"EXTRA_FAMILY"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, errProfileList
	}
	out := make([]Profile, 0, len(env.Results))
	for _, r := range env.Results {
		id := r.UserID.String()
		if !validProfileID(id) {
			continue
		}
		// The ARL's own user is always usable; anyone else only when Deezer says
		// so (a member with its own login is listed but not loggable).
		if id != s.userID && !bool(r.ExtraFamily.IsLoggableAs) {
			continue
		}
		parent := r.ParentID.String()
		out = append(out, Profile{
			ID:      id,
			Name:    r.BlogName,
			Picture: profilePictureURL(r.Picture),
			Kid:     bool(r.IsKid),
			Admin:   parent == "" || parent == "0",
		})
	}
	if !hasProfile(out, s.userID) {
		// Always offer the way back to the ARL's own user.
		out = append([]Profile{{ID: s.userID, Name: s.userName, Admin: true}}, out...)
	}
	return out, nil
}
