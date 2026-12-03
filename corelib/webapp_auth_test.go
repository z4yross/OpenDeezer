//go:build webapp

package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func queueIDs() string {
	ts, _, _ := engineQueueSnapshot()
	ids := make([]string, len(ts))
	for i, t := range ts {
		ids[i] = t.ID
	}
	return strings.Join(ids, ",")
}

// The real handler: the desktop UI needs the client header, a LAN caller a
// session, and the engine API is closed to both without them.
func TestWebServerAuthLayer(t *testing.T) {
	h := webTestHandler(t)
	do := func(remote, host string, client bool) int {
		req := httptest.NewRequest("GET", "http://"+host+"/api/player", nil)
		req.RemoteAddr = remote
		if client {
			req.Header.Set("X-OpenDeezer-Client", "1")
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code
	}
	if c := do("127.0.0.1:5000", "127.0.0.1:7655", false); c != 403 {
		t.Fatalf("loopback without the client header: %d", c)
	}
	if c := do("127.0.0.1:5000", "127.0.0.1:7655", true); c != 200 {
		t.Fatalf("loopback with the client header: %d", c)
	}
	if c := do("192.168.1.50:5000", "192.168.1.10:7655", true); c != 401 {
		t.Fatalf("LAN caller without a session: %d", c)
	}
}
