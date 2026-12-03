package deezer

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	odlog "github.com/Cycl0o0/OpenDeezer/v3/internal/log"
)

// Pipe is Deezer's GraphQL API (pipe.deezer.com), the one the current web
// player uses for the parts of the library gw-light has no known method for:
// followed podcasts and episode bookmarks. It authenticates with a short-lived
// JWT that auth.deezer.com issues for the ARL cookie.
//
// Evidence: the endpoints, the auth exchange and every operation used here
// follow the open-source music-assistant/deezer-python-gql client (its
// queries/*.graphql and recorded tests/fixtures/*.json). None of it could be
// run against a live account from this code base, so treat method names and
// shapes as needing validation; failures are logged with the operation name
// and an error class (never the ARL, the JWT or a response body).
const (
	pipeAuthURL = "https://auth.deezer.com/login/arl?jo=p&rto=c&i=c"
	pipeURL     = "https://pipe.deezer.com/api"

	pipeJWTMargin  = 30 * time.Second // refresh this long before the expiry
	pipeJWTDefault = 5 * time.Minute  // assumed lifetime when the JWT has no exp
	pipeMaxBody    = 8 << 20
)

// PipeError is a failed Pipe call. Class is one of "network", "auth", "http",
// "decode" or "graphql"; Detail is a short server-provided reason, when there
// is one. Its text never contains a credential.
type PipeError struct {
	Op     string
	Class  string
	Detail string
	err    error
}

func (e *PipeError) Error() string {
	s := "deezer pipe " + e.Op + ": " + e.Class + " error"
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	return s
}

func (e *PipeError) Unwrap() error { return e.err }

func pipeFail(op, class, detail string, err error) error {
	if len(detail) > 200 {
		detail = detail[:200]
	}
	odlog.Warn("deezer pipe %s failed: %s", op, class)
	return &PipeError{Op: op, Class: class, Detail: detail, err: err}
}

func (c *Client) pipeEndpoints() (auth, api string) {
	auth, api = pipeAuthURL, pipeURL
	if c.pipeAuthURLTest != "" {
		auth = c.pipeAuthURLTest
	}
	if c.pipeURLTest != "" {
		api = c.pipeURLTest
	}
	return auth, api
}

// pipeToken returns a valid JWT, exchanging the ARL for a new one when the
// cached one is missing, about to expire, or fresh is set.
func (c *Client) pipeToken(op string, fresh bool) (string, error) {
	c.pipeMu.Lock()
	defer c.pipeMu.Unlock()
	if !fresh && c.pipeJWT != "" && time.Now().Before(c.pipeExp.Add(-pipeJWTMargin)) {
		return c.pipeJWT, nil
	}
	c.pipeJWT = ""
	authURL, _ := c.pipeEndpoints()
	req, err := http.NewRequest(http.MethodPost, authURL, nil)
	if err != nil {
		return "", pipeFail(op, "auth", "", err)
	}
	req.Header.Set("Cookie", "arl="+c.arl) // auth.deezer.com only; never the pipe host
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		// A transport error can quote the URL, never the cookie; keep only its class.
		return "", pipeFail(op, "network", "", classifyNet(err))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", pipeFail(op, "auth", fmt.Sprintf("sign-in answered HTTP %d", resp.StatusCode), nil)
	}
	var r struct {
		JWT string `json:"jwt"`
	}
	if json.Unmarshal(body, &r) != nil || r.JWT == "" { // text/plain holding JSON
		return "", pipeFail(op, "auth", "sign-in returned no token", nil)
	}
	c.pipeJWT, c.pipeExp = r.JWT, jwtExpiry(r.JWT, time.Now().Add(pipeJWTDefault))
	return c.pipeJWT, nil
}

// jwtExpiry reads the exp claim of a JWT, or returns def when there is none.
func jwtExpiry(jwt string, def time.Time) time.Time {
	parts := strings.Split(jwt, ".")
	if len(parts) < 2 {
		return def
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return def
	}
	var claims struct {
		Exp json.Number `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return def
	}
	exp, err := claims.Exp.Float64()
	if err != nil || exp <= 0 {
		return def
	}
	return time.Unix(int64(exp), 0)
}

// pipe runs one GraphQL operation and decodes its "data" into out (which may
// be nil). A rejected token is renewed once.
func (c *Client) pipe(op, query string, vars map[string]any, out any) error {
	if !c.LoggedIn() {
		return fmt.Errorf("not logged in")
	}
	payload, err := json.Marshal(map[string]any{"operationName": op, "query": query, "variables": vars})
	if err != nil {
		return pipeFail(op, "decode", "", err)
	}
	_, apiURL := c.pipeEndpoints()
	for attempt := 0; ; attempt++ {
		jwt, err := c.pipeToken(op, attempt > 0)
		if err != nil {
			return err
		}
		req, err := http.NewRequest(http.MethodPost, apiURL, bytes.NewReader(payload))
		if err != nil {
			return pipeFail(op, "http", "", err)
		}
		req.Header.Set("Authorization", "Bearer "+jwt)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", userAgent)
		resp, err := c.http.Do(req)
		if err != nil {
			return pipeFail(op, "network", "", classifyNet(err))
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, pipeMaxBody))
		resp.Body.Close()
		if (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) && attempt == 0 {
			continue // stale token: sign in again once
		}
		if rerr != nil {
			return pipeFail(op, "network", "", classifyNet(rerr))
		}
		var env struct {
			Data   json.RawMessage `json:"data"`
			Errors []struct {
				Message    string `json:"message"`
				Extensions struct {
					Code string `json:"code"`
				} `json:"extensions"`
			} `json:"errors"`
		}
		if json.Unmarshal(body, &env) != nil {
			if resp.StatusCode < 200 || resp.StatusCode > 299 {
				return pipeFail(op, "http", fmt.Sprintf("HTTP %d", resp.StatusCode), nil)
			}
			return pipeFail(op, "decode", "the response is not JSON", nil)
		}
		if len(env.Errors) > 0 {
			detail := env.Errors[0].Message
			if code := env.Errors[0].Extensions.Code; code != "" {
				detail = code + ": " + detail
			}
			return pipeFail(op, "graphql", detail, nil)
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return pipeFail(op, "http", fmt.Sprintf("HTTP %d", resp.StatusCode), nil)
		}
		if len(env.Data) == 0 || string(env.Data) == "null" {
			return pipeFail(op, "decode", "the response has no data", nil)
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(env.Data, out); err != nil {
			return pipeFail(op, "decode", "unexpected response shape", err)
		}
		return nil
	}
}

// IsPipeError reports whether err is a failed Pipe call and returns its class.
func IsPipeError(err error) (class string, ok bool) {
	var pe *PipeError
	if errors.As(err, &pe) {
		return pe.Class, true
	}
	return "", false
}
