// source-client uses a running OpenDeezer as a source of music, the way
// another player (a DJ app) would: it searches through the local HTTP API with
// an integration token and saves the first track to a temporary file. It never
// sees the Deezer credentials; see docs/integrations/dj-apps.md.
//
// Usage: OPENDEEZER_TOKEN=odt_... go run ./examples/source-client <query>
//
// The token needs the scopes "library" and "stream". OPENDEEZER_URL overrides
// the base URL (default http://127.0.0.1:7655).
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	token := os.Getenv("OPENDEEZER_TOKEN")
	if token == "" {
		log.Fatal("OPENDEEZER_TOKEN environment variable is not set")
	}
	base := strings.TrimRight(os.Getenv("OPENDEEZER_URL"), "/")
	if base == "" {
		base = "http://127.0.0.1:7655"
	}
	query := strings.Join(os.Args[1:], " ")
	if query == "" {
		query = "Daft Punk"
	}
	get := func(path string) *http.Response {
		req, err := http.NewRequest(http.MethodGet, base+path, nil)
		if err != nil {
			log.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			log.Fatalf("OpenDeezer is not reachable at %s: %v", base, err)
		}
		if res.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
			log.Fatalf("GET %s: %s %s", path, res.Status, strings.TrimSpace(string(body)))
		}
		return res
	}

	res := get("/api/search?q=" + url.QueryEscape(query))
	var found struct {
		Tracks []struct {
			ID         string `json:"id"`
			Name       string `json:"name"`
			ArtistLine string `json:"artistLine"`
		} `json:"tracks"`
	}
	err := json.NewDecoder(res.Body).Decode(&found)
	_ = res.Body.Close()
	if err != nil {
		log.Fatalf("search: %v", err)
	}
	if len(found.Tracks) == 0 {
		log.Fatalf("nothing found for %q", query)
	}
	track := found.Tracks[0]
	fmt.Printf("%s — %s (%s)\n", track.ArtistLine, track.Name, track.ID)

	res = get("/api/stream/" + track.ID + "?q=mp3_320")
	format, ext := res.Header.Get("X-OpenDeezer-Format"), ".mp3"
	if res.Header.Get("Content-Type") == "audio/flac" {
		ext = ".flac"
	}
	name := filepath.Join(os.TempDir(), "od-"+track.ID+"-"+format+ext)
	out, err := os.Create(name)
	if err != nil {
		_ = res.Body.Close()
		log.Fatal(err)
	}
	n, err := io.Copy(out, res.Body)
	_ = res.Body.Close()
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(name)
		log.Fatalf("download: %v", err)
	}
	note := ""
	if res.Header.Get("X-OpenDeezer-Preview") == "1" {
		note = " (30-second preview)"
	}
	fmt.Printf("%s: %d bytes, %s%s\n", name, n, format, note)
}
