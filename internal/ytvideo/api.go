package ytvideo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// APIURL is the YouTube Data API v3. A variable so tests can point it at a stub.
var APIURL = "https://www.googleapis.com/youtube/v3"

const (
	maxBody       = 2 << 20
	searchResults = 8
)

// Errors of Search. Their text is fixed: it never carries the key, the URL or
// what Google answered.
var (
	ErrNoKey      = errors.New("no YouTube API key is set")
	ErrKeyInvalid = errors.New("YouTube refused the API key")
	ErrQuota      = errors.New("the YouTube API quota of this key is used up for today")
	ErrUpstream   = errors.New("YouTube did not answer")
)

// API searches YouTube with a Data API v3 key.
type API struct {
	Key    string
	Client *http.Client // nil: a client with a 15 s timeout
}

func (a *API) client() *http.Client {
	if a.Client != nil {
		return a.Client
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// Search returns the videos YouTube finds for q, with their length and
// whether they may be embedded. A search costs 100 units of the key's daily
// quota (10 000 by default), the video details 1.
func (a *API) Search(ctx context.Context, q string) ([]Candidate, error) {
	if strings.TrimSpace(a.Key) == "" {
		return nil, ErrNoKey
	}
	var found struct {
		Items []struct {
			ID struct {
				VideoID string `json:"videoId"`
			} `json:"id"`
		} `json:"items"`
	}
	v := url.Values{
		"part": {"id"}, "type": {"video"}, "videoEmbeddable": {"true"},
		"maxResults": {fmt.Sprint(searchResults)}, "q": {q},
	}
	if err := a.get(ctx, "/search", v, &found); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(found.Items))
	for _, it := range found.Items {
		if ValidID(it.ID.VideoID) {
			ids = append(ids, it.ID.VideoID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return a.Videos(ctx, ids)
}

// Videos returns the details of the given videos, in the order YouTube
// answers. Unknown ids are left out.
func (a *API) Videos(ctx context.Context, ids []string) ([]Candidate, error) {
	if strings.TrimSpace(a.Key) == "" {
		return nil, ErrNoKey
	}
	var got struct {
		Items []struct {
			ID      string `json:"id"`
			Snippet struct {
				Title                string `json:"title"`
				ChannelTitle         string `json:"channelTitle"`
				LiveBroadcastContent string `json:"liveBroadcastContent"`
			} `json:"snippet"`
			ContentDetails struct {
				Duration string `json:"duration"`
			} `json:"contentDetails"`
			Status struct {
				Embeddable bool `json:"embeddable"`
			} `json:"status"`
		} `json:"items"`
	}
	v := url.Values{"part": {"snippet,contentDetails,status"}, "id": {strings.Join(ids, ",")}}
	if err := a.get(ctx, "/videos", v, &got); err != nil {
		return nil, err
	}
	out := make([]Candidate, 0, len(got.Items))
	for _, it := range got.Items {
		if !ValidID(it.ID) {
			continue
		}
		live := it.Snippet.LiveBroadcastContent != "" && it.Snippet.LiveBroadcastContent != "none"
		out = append(out, Candidate{
			VideoID: it.ID, Title: it.Snippet.Title, Channel: it.Snippet.ChannelTitle,
			DurationSec: ParseISODuration(it.ContentDetails.Duration),
			Embeddable:  it.Status.Embeddable, Live: live,
		})
	}
	return out, nil
}

func (a *API) get(ctx context.Context, path string, v url.Values, into any) error {
	v.Set("key", a.Key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, APIURL+path+"?"+v.Encode(), nil)
	if err != nil {
		return ErrUpstream
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.client().Do(req)
	if err != nil {
		// A *url.Error names the URL, and with it the key: never pass it on.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUpstream
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return ErrUpstream
	}
	if resp.StatusCode != http.StatusOK {
		return apiError(resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return ErrUpstream
	}
	return nil
}

// apiError classifies a refusal of the Data API by its reason.
func apiError(status int, body []byte) error {
	var e struct {
		Error struct {
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
			Details []struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	reasons := []string{}
	for _, x := range e.Error.Errors {
		reasons = append(reasons, x.Reason)
	}
	for _, x := range e.Error.Details {
		reasons = append(reasons, x.Reason)
	}
	for _, r := range reasons {
		switch r {
		case "quotaExceeded", "dailyLimitExceeded", "rateLimitExceeded", "RATE_LIMIT_EXCEEDED":
			return ErrQuota
		case "keyInvalid", "API_KEY_INVALID", "accessNotConfigured", "SERVICE_DISABLED", "ipRefererBlocked", "forbidden", "API_KEY_SERVICE_BLOCKED":
			return ErrKeyInvalid
		}
	}
	if status == http.StatusBadRequest || status == http.StatusForbidden {
		return ErrKeyInvalid
	}
	return ErrUpstream
}
