package webapi

import (
	"context"
	"strings"
	"testing"
)

type videoEngine struct {
	*fakeEngine
	key     string
	patches []EpisodeVideoPatch
	forgot  []string
}

func (v *videoEngine) PodcastVideoStatus() PodcastVideoStatus {
	return PodcastVideoStatus{Configured: v.key != ""}
}
func (v *videoEngine) SetYouTubeAPIKey(key string) error { v.key = key; return nil }
func (v *videoEngine) EpisodeVideo(_ context.Context, id string) (EpisodeVideo, error) {
	return EpisodeVideo{EpisodeID: id, Configured: v.key != "", VideoID: "dQw4w9WgXcQ", Source: "search"}, nil
}
func (v *videoEngine) SetEpisodeVideo(_ context.Context, id string, p EpisodeVideoPatch) (EpisodeVideo, error) {
	v.patches = append(v.patches, p)
	return EpisodeVideo{EpisodeID: id}, nil
}
func (v *videoEngine) ForgetEpisodeVideo(id string) error { v.forgot = append(v.forgot, id); return nil }
func (v *videoEngine) StartYouTubeSignIn() error           { return ErrNoSignInWindow }

func TestPodcastVideoRoutes(t *testing.T) {
	v := &videoEngine{fakeEngine: &fakeEngine{}}
	h := New(v, Options{})

	code, _, raw := doWith(t, h, "PUT", "/api/podcasts/video", `{"apiKey":" AIzaSecret "}`, nil)
	if code != 200 || v.key != "AIzaSecret" || strings.Contains(raw, "AIza") || !strings.Contains(raw, `"configured":true`) {
		t.Fatalf("PUT key: %d %s (key %q)", code, raw, v.key)
	}
	for _, body := range []string{`{}`, `{"apiKey":"has space"}`, `{"apiKey":"` + strings.Repeat("x", 201) + `"}`} {
		if code, _, raw := doWith(t, h, "PUT", "/api/podcasts/video", body, nil); code != 400 {
			t.Errorf("PUT key %s: %d %s", body, code, raw)
		}
	}

	code, _, raw = doWith(t, h, "GET", "/api/podcasts/episodes/42/video", "", nil)
	if code != 200 || !strings.Contains(raw, `"videoId":"dQw4w9WgXcQ"`) || !strings.Contains(raw, `"episodeId":"42"`) {
		t.Fatalf("GET video: %d %s", code, raw)
	}
	if code, _, _ := doWith(t, h, "GET", "/api/podcasts/episodes/not-an-id!/video", "", nil); code != 400 {
		t.Errorf("bad id: %d", code)
	}

	if code, _, raw := doWith(t, h, "PUT", "/api/podcasts/episodes/42/video", `{}`, nil); code != 400 {
		t.Errorf("empty patch: %d %s", code, raw)
	}
	if code, _, raw := doWith(t, h, "PUT", "/api/podcasts/episodes/42/video", `{"link":"`+strings.Repeat("a", 600)+`"}`, nil); code != 400 {
		t.Errorf("long link: %d %s", code, raw)
	}
	if code, _, raw := doWith(t, h, "PUT", "/api/podcasts/episodes/42/video", `{"useAudio":true}`, nil); code != 200 || len(v.patches) != 1 || !*v.patches[0].UseAudio {
		t.Errorf("useAudio: %d %s %v", code, raw, v.patches)
	}
	if code, _, _ := doWith(t, h, "DELETE", "/api/podcasts/episodes/42/video", "", nil); code != 200 || len(v.forgot) != 1 {
		t.Errorf("DELETE: %d %v", code, v.forgot)
	}

	if code, _, raw := doWith(t, h, "POST", "/api/podcasts/video/youtube-sign-in", "", nil); code != 404 {
		t.Errorf("sign-in without a window: %d %s", code, raw)
	}

	plain := New(&fakeEngine{}, Options{})
	for _, c := range [][2]string{{"GET", "/api/podcasts/video"}, {"GET", "/api/podcasts/episodes/1/video"}, {"DELETE", "/api/podcasts/episodes/1/video"}} {
		if code, _, raw := doWith(t, plain, c[0], c[1], "", nil); code != 501 {
			t.Errorf("%s %s without the feature: %d %s", c[0], c[1], code, raw)
		}
	}
}
