package deezer

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPairingPlaylistCalls(t *testing.T) {
	var created map[string]any
	status, collab := `"1"`, `false`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Query().Get("method") {
		case "deezer.getUserData":
			fmt.Fprint(w, `{"error":[],"results":{"checkForm":"tok","USER":{"USER_ID":42,"BLOG_NAME":"Me","OPTIONS":{"license_token":"l"}}}}`)
		case "playlist.create":
			_ = json.Unmarshal(body, &created)
			fmt.Fprint(w, `{"error":[],"results":"987"}`)
		case "deezer.pagePlaylist":
			var in struct {
				ID json.Number `json:"playlist_id"`
			}
			_ = json.Unmarshal(body, &in)
			fmt.Fprintf(w, `{"error":[],"results":{"DATA":{"PLAYLIST_ID":"%s","TITLE":"t","DESCRIPTION":"odc2-pair x","PARENT_USER_ID":"42","STATUS":%s,"COLLABORATIVE":%s}}}`, in.ID, status, collab)
		default:
			t.Errorf("unexpected call %s", r.URL.Query().Get("method"))
		}
	}))
	defer ts.Close()
	c := New("arl-value")
	c.gwURLTest = ts.URL
	if err := c.Login(); err != nil {
		t.Fatal(err)
	}

	id, err := c.CreatePrivatePlaylist("OpenDeezer pairing (temporary)", `say "hi"`)
	if err != nil || id != "987" {
		t.Fatalf("create: %q %v", id, err)
	}
	if created["status"] != float64(playlistPrivate) || created["description"] != `say "hi"` || created["title"] != "OpenDeezer pairing (temporary)" {
		t.Fatalf("create body: %v", created)
	}
	if s, _ := json.Marshal(created); strings.Contains(string(s), "arl") {
		t.Fatal("the ARL in a request body")
	}

	m, err := c.PlaylistInfo("987")
	if err != nil || m.OwnerID != "42" || !m.Private || m.Description != "odc2-pair x" {
		t.Fatalf("info: %+v %v", m, err)
	}
	status = "0"
	if m, _ := c.PlaylistInfo("987"); m.Private {
		t.Fatal("a public playlist read as private")
	}
	status, collab = "1", "true"
	if m, _ := c.PlaylistInfo("987"); m.Private {
		t.Fatal("a collaborative playlist read as private")
	}
	status = "2"
	collab = "false"
	if m, _ := c.PlaylistInfo("987"); m.Private {
		t.Fatal("status 2 read as private")
	}
	if _, err := c.PlaylistInfo("1 OR 1"); err == nil {
		t.Fatal("an invalid id was sent")
	}
}
