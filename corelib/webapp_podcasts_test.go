//go:build webapp

package main

import (
	"errors"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/deezer"
	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// The podcast routes need a session, and a failed Pipe call is reported as an
// upstream error that names the operation, not as an anonymous 500.
func TestWebAPIPodcastRoutes(t *testing.T) {
	h := webTestHandler(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/library/podcasts"},
		{"PUT", "/api/library/podcasts/1"},
		{"DELETE", "/api/library/podcasts/1"},
		{"GET", "/api/podcast/1"},
		{"GET", "/api/podcasts/popular"},
		{"GET", "/api/podcasts/latest"},
		{"GET", "/api/podcasts/progress"},
		{"GET", "/api/podcasts/marks"},
		{"GET", "/api/podcasts/next-up"},
		{"PUT", "/api/podcasts/episodes/1/played"},
		{"DELETE", "/api/podcasts/episodes/1/played"},
	} {
		if code, body := webDo(t, h, c.method, c.path, ""); code != 401 {
			t.Fatalf("%s %s logged out: %d %v", c.method, c.path, code, body)
		}
	}
	if code, _ := webDo(t, h, "PUT", "/api/library/podcasts/not-an-id!", ""); code != 400 {
		t.Fatalf("bad id: %d", code)
	}
	pe := &deezer.PipeError{Op: "GetFavoritePodcasts", Class: "graphql", Detail: "boom"}
	var se *webapi.StatusError
	if got := podcastErr(pe); !errors.As(got, &se) || se.Code != 502 ||
		got.Error() != "deezer pipe GetFavoritePodcasts: graphql error" {
		t.Fatalf("a pipe error must become a 502 naming the operation and class: %v", got)
	}
	plain := errors.New("x")
	if podcastErr(plain) != plain || podcastErr(nil) != nil {
		t.Fatal("other errors pass through")
	}
}
