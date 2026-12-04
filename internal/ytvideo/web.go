package ytvideo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// The addresses of the keyless search. Variables so tests can point them at
// a stub.
var (
	// WebSearchURL is the InnerTube search endpoint youtube.com itself calls.
	WebSearchURL = "https://www.youtube.com/youtubei/v1/search?prettyPrint=false"
	// WebResultsURL is the results page, read when InnerTube fails.
	WebResultsURL = "https://www.youtube.com/results"
	// OEmbedURL answers whether a video may be embedded (401/403 when not).
	OEmbedURL = "https://www.youtube.com/oembed"
)

const (
	// webClientVersion is the public WEB client the requests present.
	// YouTube accepts older versions for a long time; when it stops, the
	// answers stop parsing and Search returns ErrLayout (never a no-match).
	webClientVersion = "2.20241126.01.00"
	webUserAgent     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	// webCookie answers the EU consent interstitial (reject all) so the
	// requests get results instead of consent.youtube.com. It identifies
	// nobody: no Google session cookie is ever sent.
	webCookie = "SOCS=CAI; CONSENT=YES+"
	// maxWebBody bounds an answer: the results page is about 1.5 MB.
	maxWebBody = 6 << 20
	// webMaxCandidates bounds what one search hands the scorer.
	webMaxCandidates = 20
	// searchVideosParam is the "Type: Video" filter of the search page.
	searchVideosParam = "EgIQAQ=="

	webBackoffMin = 30 * time.Second
	webBackoffMax = 30 * time.Minute
	// webRateLimitedBackoff: how long YouTube is left alone after a 429.
	webRateLimitedBackoff = 10 * time.Minute
)

// webMinGap is the least time between two keyless searches (a variable for tests).
var webMinGap = time.Second

// noResultsTexts is the title of YouTube's empty-search notice in each
// language a search may ask for (the key is the hl; "" is English). Only
// that notice is a real "no results": the same renderer carries others
// ("Something went wrong", "Confirm your age").
var noResultsTexts = map[string]string{
	"":   "No results found",
	"es": "No se han encontrado resultados",
	"fr": "Aucun résultat trouvé",
	"pt": "Nenhum resultado encontrado",
	"de": "Keine Ergebnisse gefunden",
}

// acceptLanguage is the Accept-Language header of each search language.
var acceptLanguage = map[string]string{
	"":   "en-US,en;q=0.9",
	"es": "es-419,es;q=0.9,en;q=0.5",
	"fr": "fr-FR,fr;q=0.9,en;q=0.5",
	"pt": "pt-BR,pt;q=0.9,en;q=0.5",
	"de": "de-DE,de;q=0.9,en;q=0.5",
}

// Errors of the keyless search. Like those of API, their text is fixed.
var (
	ErrLayout      = errors.New("YouTube answered a search page this app cannot read")
	ErrRateLimited = errors.New("YouTube is limiting searches from this computer")
	ErrBackoff     = errors.New("YouTube searches are paused after a failure")
	// ErrSignInRequired: YouTube hides the results of this query from
	// anonymous viewers ("Confirm your age", with a sign-in button). It is
	// an answer, not a failure: no backoff, and the Finder retries with the
	// show's name alone.
	ErrSignInRequired = errors.New("YouTube shows the results of this search to signed-in viewers only")
)

// LayoutError is an ErrLayout with a hint of what the answer held: its top
// level keys and the renderer and view model names in it, never a value, so
// the log says what changed without carrying the answer.
type LayoutError struct{ Hint string }

func (e *LayoutError) Error() string {
	if e.Hint == "" {
		return ErrLayout.Error()
	}
	return ErrLayout.Error() + " (" + e.Hint + ")"
}

func (e *LayoutError) Is(target error) bool { return target == ErrLayout }

// Web searches YouTube without an API key, the way youtube.com does: the
// InnerTube search endpoint with the public WEB client, and the results page
// (its ytInitialData) when that fails. The requests are anonymous: no cookie
// jar, no Google session, only the consent answer of webCookie.
//
// A Web runs one search at a time, at least webMinGap apart, and after a
// failure refuses searches (ErrBackoff) for 30 s, doubling up to 30 min. Use
// one Web for the whole process so that state is shared.
type Web struct {
	Client *http.Client // nil: a client with a 15 s timeout that follows no redirect

	now func() time.Time // nil: time.Now (tests)

	search sync.Mutex // one search at a time

	mu       sync.Mutex
	last     time.Time // when the last search started
	failures int
	until    time.Time // no search before this
}

func (w *Web) client() *http.Client {
	if w.Client != nil {
		return w.Client
	}
	return &http.Client{
		Timeout: 15 * time.Second,
		// A redirect is the consent page or a block, never results.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (w *Web) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

// Search returns the videos YouTube lists for q, with titles in English
// (see SearchLang). Embeddable is assumed true: the results do not say. The
// Finder checks the best one with Embeddable before keeping it, and the
// player falls back to the audio when embedding is refused anyway.
func (w *Web) Search(ctx context.Context, q string) ([]Candidate, error) {
	return w.SearchLang(ctx, q, "")
}

// SearchLang is Search with the interface language lang (one of
// SearchLangs, "" for English). It matters: YouTube shows a viewer the
// creator's translated titles in the viewer's language, so a Spanish
// episode searched in English comes back with English titles that do not
// match the Deezer title.
func (w *Web) SearchLang(ctx context.Context, q, lang string) ([]Candidate, error) {
	if _, ok := noResultsTexts[lang]; !ok {
		lang = ""
	}
	w.search.Lock()
	defer w.search.Unlock()

	w.mu.Lock()
	if w.clock().Before(w.until) {
		w.mu.Unlock()
		return nil, ErrBackoff
	}
	wait := webMinGap - w.clock().Sub(w.last)
	w.mu.Unlock()
	if wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
	w.mu.Lock()
	w.last = w.clock()
	w.mu.Unlock()

	cs, err := w.innerTube(ctx, q, lang)
	if err != nil && !errors.Is(err, ErrRateLimited) && !errors.Is(err, ErrSignInRequired) && ctx.Err() == nil {
		cs, err = w.resultsPage(ctx, q, lang)
	}
	w.settle(ctx, err)
	if err != nil {
		return nil, err
	}
	return cs, nil
}

// settle records how a search ended: a success clears the backoff, a
// failure extends it. The caller giving up (context.Canceled: the UI left
// the episode) is no failure; a deadline is, since the engine's own bound on
// a search (ytSearchMax in corelib) running out means YouTube hung.
func (w *Web) settle(ctx context.Context, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	// A sign-in wall is YouTube answering, not failing.
	if err == nil || errors.Is(err, ErrSignInRequired) {
		w.failures, w.until = 0, time.Time{}
		return
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	w.extendBackoff(err)
}

// extendBackoff counts one more failure and pauses the searches. w.mu is held.
func (w *Web) extendBackoff(err error) {
	w.failures++
	d := webBackoffMin
	for i := 1; i < w.failures && d < webBackoffMax; i++ {
		d *= 2
	}
	if errors.Is(err, ErrRateLimited) && d < webRateLimitedBackoff {
		d = webRateLimitedBackoff
	}
	if d > webBackoffMax {
		d = webBackoffMax
	}
	w.until = w.clock().Add(d)
}

// setWebHeaders sets the headers of a browser; lang is a key of
// acceptLanguage ("" for English).
func setWebHeaders(req *http.Request, lang string) {
	req.Header.Set("User-Agent", webUserAgent)
	al, ok := acceptLanguage[lang]
	if !ok {
		al = acceptLanguage[""]
	}
	req.Header.Set("Accept-Language", al)
	req.Header.Set("Cookie", webCookie)
}

func (w *Web) innerTube(ctx context.Context, q, lang string) ([]Candidate, error) {
	client := map[string]any{"clientName": "WEB", "clientVersion": webClientVersion}
	if lang != "" {
		client["hl"] = lang
	}
	body, err := json.Marshal(map[string]any{
		"context": map[string]any{"client": client},
		"query":   q,
		"params":  url.QueryEscape(searchVideosParam),
	})
	if err != nil {
		return nil, ErrUpstream
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, WebSearchURL, bytes.NewReader(body))
	if err != nil {
		return nil, ErrUpstream
	}
	setWebHeaders(req, lang)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", "https://www.youtube.com")
	req.Header.Set("X-YouTube-Client-Name", "1")
	req.Header.Set("X-YouTube-Client-Version", webClientVersion)
	raw, err := w.fetch(ctx, req)
	if err != nil {
		return nil, err
	}
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, &LayoutError{Hint: "not JSON"}
	}
	return parseSearch(tree, lang)
}

func (w *Web) resultsPage(ctx context.Context, q, lang string) ([]Candidate, error) {
	v := url.Values{"search_query": {q}, "sp": {searchVideosParam}}
	if lang != "" {
		v.Set("hl", lang)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, WebResultsURL+"?"+v.Encode(), nil)
	if err != nil {
		return nil, ErrUpstream
	}
	setWebHeaders(req, lang)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	raw, err := w.fetch(ctx, req)
	if err != nil {
		return nil, err
	}
	tree, ok := initialData(raw)
	if !ok {
		return nil, &LayoutError{Hint: "no ytInitialData in the results page"}
	}
	return parseSearch(tree, lang)
}

// fetch runs req and returns the body of a 200 answer, at most maxWebBody.
func (w *Web) fetch(ctx context.Context, req *http.Request) ([]byte, error) {
	resp, err := w.client().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUpstream
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, ErrRateLimited
	case resp.StatusCode != http.StatusOK:
		return nil, ErrUpstream
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxWebBody+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrUpstream
	}
	if len(raw) > maxWebBody {
		return nil, &LayoutError{Hint: "answer too large"}
	}
	return raw, nil
}

// initialData reads the ytInitialData object of a results page.
func initialData(page []byte) (any, bool) {
	for _, marker := range []string{"var ytInitialData = ", `window["ytInitialData"] = `, "ytInitialData = "} {
		i := bytes.Index(page, []byte(marker))
		if i < 0 {
			continue
		}
		var tree any
		// The decoder stops after the object: the ";</script>" after it does not matter.
		if err := json.NewDecoder(bytes.NewReader(page[i+len(marker):])).Decode(&tree); err != nil {
			return nil, false
		}
		return tree, true
	}
	return nil, false
}

// parseSearch collects the videos of a search answer, wherever they sit in
// it, so a moved shelf does not break the search: the videoRenderer objects
// of the classic layout and the video lockupViewModel objects of the newer
// one. An answer without any is
//   - a real "no results" only when it carries YouTube's empty-search notice
//     in the language asked for (a backgroundPromoRenderer titled
//     noResultsTexts[lang], without a button);
//   - ErrSignInRequired when the notice's button leads to Google's sign-in
//     ("Confirm your age", see signInButton);
//   - otherwise a notice or a layout this code does not know, a LayoutError
//     (ErrLayout), which the Finder does not remember as a no-match.
func parseSearch(tree any, lang string) ([]Candidate, error) {
	var out []Candidate
	seen := map[string]bool{}
	empty, signIn := false, false
	add := func(c Candidate, ok bool) {
		if ok && !seen[c.VideoID] && len(out) < webMaxCandidates {
			seen[c.VideoID] = true
			out = append(out, c)
		}
	}
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 64 || len(out) >= webMaxCandidates {
			return
		}
		switch v := v.(type) {
		case map[string]any:
			for _, k := range sortedKeys(v) {
				x := v[k]
				switch k {
				case "videoRenderer":
					if r, ok := x.(map[string]any); ok {
						add(videoRenderer(r))
					}
					continue
				case "lockupViewModel":
					if r, ok := x.(map[string]any); ok {
						add(lockupViewModel(r))
					}
					continue
				case "backgroundPromoRenderer":
					switch {
					case text(field(x, "title")) == noResultsTexts[lang]:
						empty = true
					case signInButton(field(x, "ctaButton")):
						signIn = true
					}
				}
				walk(x, depth+1)
			}
		case []any:
			for _, x := range v {
				walk(x, depth+1)
			}
		}
	}
	walk(tree, 0)
	switch {
	case len(out) > 0, empty:
		return out, nil
	case signIn:
		return nil, ErrSignInRequired
	}
	return nil, &LayoutError{Hint: layoutHint(tree)}
}

func sortedKeys(m map[string]any) []string {
	// In key order, so the same answer always gives the same list.
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// layoutHint names what an unreadable answer holds: its top level keys and
// up to 12 renderer and view model names of its contents. Names only.
func layoutHint(tree any) string {
	top, ok := tree.(map[string]any)
	if !ok {
		return "not an object"
	}
	var names []string
	seen := map[string]bool{}
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 24 || len(names) >= 12 {
			return
		}
		switch v := v.(type) {
		case map[string]any:
			for _, k := range sortedKeys(v) {
				if (strings.HasSuffix(k, "Renderer") || strings.HasSuffix(k, "ViewModel")) && hintKey(k) && !seen[k] && len(names) < 12 {
					seen[k] = true
					names = append(names, k)
				}
				walk(v[k], depth+1)
			}
		case []any:
			for _, x := range v {
				walk(x, depth+1)
			}
		}
	}
	walk(top["contents"], 0)
	var keys []string
	for _, k := range sortedKeys(top) {
		if hintKey(k) && len(keys) < 16 {
			keys = append(keys, k)
		}
	}
	return "keys: " + strings.Join(keys, ",") + "; contents: " + strings.Join(names, ",")
}

// hintKey: a key plain enough to name in a log line.
func hintKey(k string) bool {
	if k == "" || len(k) > 40 {
		return false
	}
	for _, r := range k {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return false
		}
	}
	return true
}

// signInButton reports whether a notice's button leads to Google's sign-in:
// a signInEndpoint, or a link to accounts.google.com/ServiceLogin. A notice
// with any other button ("Retry") is not a sign-in wall.
func signInButton(cta any) bool {
	end, _ := field(field(cta, "buttonRenderer"), "navigationEndpoint").(map[string]any)
	if end == nil {
		return false
	}
	if _, ok := end["signInEndpoint"]; ok {
		return true
	}
	u, _ := field(field(end, "commandMetadata"), "webCommandMetadata").(map[string]any)["url"].(string)
	parsed, err := url.Parse(u)
	return err == nil && parsed.Scheme == "https" && parsed.Host == "accounts.google.com" && strings.HasPrefix(parsed.Path, "/ServiceLogin")
}

// lockupViewModel reads a video of the newer result layout:
//
//	{"contentId": id, "contentType": "LOCKUP_CONTENT_TYPE_VIDEO",
//	 "contentImage": {"thumbnailViewModel": {"overlays": [... {"thumbnailBadgeViewModel":
//	     {"text": "50:02", "badgeStyle": "THUMBNAIL_OVERLAY_BADGE_STYLE_DEFAULT"}} ...]}},
//	 "metadata": {"lockupMetadataViewModel": {"title": {"content": title},
//	     "metadata": {"contentMetadataViewModel": {"metadataRows": [
//	         {"metadataParts": [{"text": {"content": channel}}]}, ...]}}}}}
//
// Playlists, channels and shows (other content types) are left out.
func lockupViewModel(r map[string]any) (Candidate, bool) {
	if t, _ := r["contentType"].(string); t != "" && t != "LOCKUP_CONTENT_TYPE_VIDEO" {
		return Candidate{}, false
	}
	id, _ := r["contentId"].(string)
	if !ValidID(id) {
		return Candidate{}, false
	}
	meta, _ := field(field(r, "metadata"), "lockupMetadataViewModel").(map[string]any)
	c := Candidate{VideoID: id, Title: text(meta["title"]), Embeddable: true}
	rows, _ := field(field(field(meta, "metadata"), "contentMetadataViewModel"), "metadataRows").([]any)
	for _, row := range rows {
		parts, _ := field(row, "metadataParts").([]any)
		if len(parts) > 0 {
			c.Channel = text(field(parts[0], "text"))
			break
		}
	}
	var badges func(v any, depth int)
	badges = func(v any, depth int) {
		if depth > 16 {
			return
		}
		switch v := v.(type) {
		case map[string]any:
			if b, ok := v["thumbnailBadgeViewModel"].(map[string]any); ok {
				style, _ := b["badgeStyle"].(string)
				label, _ := b["text"].(string)
				if strings.Contains(style, "LIVE") || strings.EqualFold(label, "LIVE") || strings.EqualFold(label, "UPCOMING") {
					c.Live = true
				}
				if c.DurationSec == 0 {
					c.DurationSec = parseClock(label)
				}
			}
			for _, k := range sortedKeys(v) {
				badges(v[k], depth+1)
			}
		case []any:
			for _, x := range v {
				badges(x, depth+1)
			}
		}
	}
	badges(r["contentImage"], 0)
	if c.Title == "" {
		return Candidate{}, false
	}
	return c, true
}

func videoRenderer(r map[string]any) (Candidate, bool) {
	id, _ := r["videoId"].(string)
	if !ValidID(id) {
		return Candidate{}, false
	}
	c := Candidate{VideoID: id, Title: text(r["title"]), Embeddable: true}
	for _, k := range []string{"ownerText", "longBylineText", "shortBylineText"} {
		if c.Channel = text(r[k]); c.Channel != "" {
			break
		}
	}
	c.DurationSec = parseClock(text(r["lengthText"]))
	if _, ok := r["upcomingEventData"]; ok {
		c.Live = true
	}
	if badges, ok := r["badges"].([]any); ok {
		for _, b := range badges {
			m, _ := field(b, "metadataBadgeRenderer").(map[string]any)
			style, _ := m["style"].(string)
			if strings.Contains(style, "LIVE") {
				c.Live = true
			}
		}
	}
	if overlays, ok := r["thumbnailOverlays"].([]any); ok {
		for _, o := range overlays {
			m, _ := field(o, "thumbnailOverlayTimeStatusRenderer").(map[string]any)
			if m == nil {
				continue
			}
			switch style, _ := m["style"].(string); style {
			case "LIVE", "UPCOMING":
				c.Live = true
			}
			if c.DurationSec == 0 {
				c.DurationSec = parseClock(text(m["text"]))
			}
		}
	}
	if c.Title == "" {
		return Candidate{}, false
	}
	return c, true
}

func field(v any, k string) any {
	m, _ := v.(map[string]any)
	return m[k]
}

// text reads a YouTube text object: {"simpleText": …}, {"runs": [{"text": …}]}
// or, in view models, {"content": …}.
func text(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	if s, ok := m["simpleText"].(string); ok {
		return strings.TrimSpace(s)
	}
	if s, ok := m["content"].(string); ok {
		return strings.TrimSpace(s)
	}
	runs, _ := m["runs"].([]any)
	var b strings.Builder
	for _, r := range runs {
		if s, ok := field(r, "text").(string); ok {
			b.WriteString(s)
		}
	}
	return strings.TrimSpace(b.String())
}

// parseClock reads "1:02:33", "7:01" or "45" as seconds; 0 when it cannot.
func parseClock(s string) int {
	if s == "" {
		return 0
	}
	parts := strings.Split(s, ":")
	if len(parts) > 3 {
		return 0
	}
	total := 0
	for _, p := range parts {
		if p == "" || len(p) > 4 || !isNumber(p) {
			return 0
		}
		n := 0
		for _, r := range p {
			n = n*10 + int(r-'0')
		}
		total = total*60 + n
	}
	return total
}

// Videos returns what oEmbed says of the given videos: the title and the
// channel, not the length (0). A video its owner keeps off other sites comes
// back with Embeddable false; an unknown one is left out.
func (w *Web) Videos(ctx context.Context, ids []string) ([]Candidate, error) {
	out := make([]Candidate, 0, len(ids))
	for _, id := range ids {
		if !ValidID(id) {
			continue
		}
		c, found, err := w.oEmbed(ctx, id)
		if err != nil {
			return nil, err
		}
		if found {
			out = append(out, c)
		}
	}
	return out, nil
}

// Embeddable asks oEmbed whether a video may play outside YouTube. An error
// means oEmbed did not say.
func (w *Web) Embeddable(ctx context.Context, id string) (bool, error) {
	c, found, err := w.oEmbed(ctx, id)
	if err != nil {
		return false, err
	}
	return found && c.Embeddable, nil
}

func (w *Web) oEmbed(ctx context.Context, id string) (c Candidate, found bool, err error) {
	v := url.Values{"format": {"json"}, "url": {"https://www.youtube.com/watch?v=" + id}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, OEmbedURL+"?"+v.Encode(), nil)
	if err != nil {
		return Candidate{}, false, ErrUpstream
	}
	setWebHeaders(req, "")
	req.Header.Set("Accept", "application/json")
	resp, err := w.client().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Candidate{}, false, ctx.Err()
		}
		return Candidate{}, false, ErrUpstream
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return Candidate{VideoID: id}, true, nil // exists, embedding refused (or private)
	case http.StatusNotFound, http.StatusBadRequest:
		return Candidate{}, false, nil
	case http.StatusTooManyRequests:
		// YouTube is limiting this computer: the searches pause too.
		w.mu.Lock()
		w.extendBackoff(ErrRateLimited)
		w.mu.Unlock()
		return Candidate{}, false, ErrRateLimited
	default:
		return Candidate{}, false, ErrUpstream
	}
	var got struct {
		Title      string `json:"title"`
		AuthorName string `json:"author_name"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil || json.Unmarshal(raw, &got) != nil {
		return Candidate{}, false, ErrUpstream
	}
	return Candidate{VideoID: id, Title: got.Title, Channel: got.AuthorName, Embeddable: true}, true, nil
}
