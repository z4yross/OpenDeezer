//go:build webapp

package main

// A replacement for a show Deezer has disabled. A show that moves to a new
// feed often gets a new id on Deezer: the old one stays followed but answers
// "available": false and has no episodes, and the new one carries the same
// title. GET /api/podcast/{id} names that new show as "replacement" so the
// web UI can offer it; nothing is followed or unfollowed here.

import (
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
)

// replacementTTL is how long an answer (a match or none) is kept per show.
const replacementTTL = 6 * time.Hour

type replacementEntry struct {
	show *deezer.Podcast // nil: no replacement was found
	at   time.Time
}

var (
	replacementMu    sync.Mutex
	replacementCache = map[string]replacementEntry{}
)

// podcastReplacement returns the available show that replaces the disabled
// show p, or nil when there is none. search is the podcast search (the Deezer
// client's in production). An answer is kept for replacementTTL; a failed
// search is not kept, so the next look asks again.
func podcastReplacement(p deezer.Podcast, search func(string) ([]deezer.Podcast, error)) *deezer.Podcast {
	if !p.Unavailable || foldTitle(p.Name) == "" {
		return nil
	}
	replacementMu.Lock()
	e, ok := replacementCache[p.ID]
	replacementMu.Unlock()
	if ok && time.Since(e.at) < replacementTTL {
		return e.show
	}
	found, err := search(p.Name)
	if err != nil {
		return nil
	}
	show := matchReplacement(p, found)
	replacementMu.Lock()
	replacementCache[p.ID] = replacementEntry{show: show, at: time.Now()}
	replacementMu.Unlock()
	return show
}

// matchReplacement picks, in search order, the first available show other
// than p whose title is p's, ignoring case, accents and spacing.
func matchReplacement(p deezer.Podcast, found []deezer.Podcast) *deezer.Podcast {
	want := foldTitle(p.Name)
	for i := range found {
		c := found[i]
		if c.ID == "" || c.ID == p.ID || c.Unavailable || foldTitle(c.Name) != want {
			continue
		}
		return &c
	}
	return nil
}

// foldTitle lowers a title, strips its accents and collapses its spacing, so
// "Tipos  Míticos" and "tipos miticos" compare equal.
func foldTitle(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return strings.Join(strings.Fields(b.String()), " ")
}
