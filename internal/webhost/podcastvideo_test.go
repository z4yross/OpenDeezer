package webhost

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webapi"
)

// videoEngine counts what reaches the podcast video methods of the engine.
type videoEngine struct {
	*fakeEngine
	calls atomic.Int32
}

func (v *videoEngine) PodcastVideoStatus() webapi.PodcastVideoStatus {
	v.calls.Add(1)
	return webapi.PodcastVideoStatus{Configured: true}
}
func (v *videoEngine) SetYouTubeAPIKey(string) error      { v.calls.Add(1); return nil }
func (v *videoEngine) SetPodcastVideosEnabled(bool) error { v.calls.Add(1); return nil }
func (v *videoEngine) EpisodeVideo(_ context.Context, id string) (webapi.EpisodeVideo, error) {
	v.calls.Add(1)
	return webapi.EpisodeVideo{EpisodeID: id, Configured: true, VideoID: "dQw4w9WgXcQ", Source: "search"}, nil
}
func (v *videoEngine) SetEpisodeVideo(_ context.Context, id string, _ webapi.EpisodeVideoPatch) (webapi.EpisodeVideo, error) {
	v.calls.Add(1)
	return webapi.EpisodeVideo{EpisodeID: id, Configured: true}, nil
}
func (v *videoEngine) ForgetEpisodeVideo(string) error { v.calls.Add(1); return nil }
func (v *videoEngine) StartYouTubeSignIn() error       { v.calls.Add(1); return nil }
func (v *videoEngine) SetEpisodeVideoPosition(string, string, float64) error {
	v.calls.Add(1)
	return nil
}

var videoCalls = []call{
	{method: "GET", path: "/api/podcasts/video"},
	{method: "PUT", path: "/api/podcasts/video", body: `{"apiKey":"AIzaTest"}`},
	{method: "PUT", path: "/api/podcasts/video", body: `{"enabled":false}`},
	{method: "POST", path: "/api/podcasts/video/youtube-sign-in"},
	{method: "GET", path: "/api/podcasts/episodes/123/video"},
	{method: "PUT", path: "/api/podcasts/episodes/123/video", body: `{"useAudio":true}`},
	{method: "DELETE", path: "/api/podcasts/episodes/123/video"},
	{method: "PUT", path: "/api/podcasts/episodes/123/video-position", body: `{"videoId":"dQw4w9WgXcQ","positionSec":12}`},
	{method: "DELETE", path: "/api/podcasts/episodes/123/video-position"},
}

// The search runs on the computer (and may spend the owner's YouTube API
// key): the desktop UI only. A joined device and an integration token are
// refused, whatever their scopes.
func TestPodcastVideoRoutesAreForTheDesktopUIOnly(t *testing.T) {
	var eng *videoEngine
	s, _ := newTestServer(t, func(c *Config) {
		eng = &videoEngine{fakeEngine: c.Engine.(*fakeEngine)}
		c.Engine = eng
	})
	for _, c := range videoCalls {
		c.client = true
		r := exec(t, s, c)
		want(t, r, 200, "desktop UI: "+c.method+" "+c.path)
		if strings.Contains(r.raw, "AIzaTest") {
			t.Fatalf("%s %s answered the key: %s", c.method, c.path, r.raw)
		}
	}
	reached := eng.calls.Load()
	// The two PUT /api/podcasts/video and the sign-in also read the status.
	if int(reached) != len(videoCalls)+3 {
		t.Fatalf("engine calls from the desktop UI: %d, want %d", reached, len(videoCalls)+3)
	}

	device := joinDevice(t, s, lanPhone)
	_, token := mintToken(t, s, "everything", "control", "stream")
	for _, who := range []struct {
		name, ip, token string
		loopback        bool
		code            int
	}{
		{name: "a joined device", ip: lanPhone, token: device, code: 403},
		{name: "a joined device on loopback", token: device, loopback: true, code: 403},
		{name: "an integration token", ip: "192.168.1.70", token: token, code: 403},
		{name: "nobody", ip: "192.168.1.80", code: 401},
		{name: "a loopback page without the client header", code: 403},
	} {
		for _, c := range videoCalls {
			c.lan, c.token, c.client = who.ip, who.token, who.loopback
			if r := exec(t, s, c); r.code != who.code {
				t.Errorf("%s: %s %s: %d %s, want %d", who.name, c.method, c.path, r.code, r.raw, who.code)
			}
		}
	}
	if eng.calls.Load() != reached {
		t.Fatalf("a refused caller reached the engine (%d calls)", eng.calls.Load()-reached)
	}
}
