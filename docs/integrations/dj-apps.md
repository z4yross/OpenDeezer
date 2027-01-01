# Using OpenDeezer as the music source of another player (DJ apps)

This guide is for the developer of a separate program, such as a two-deck DJ
app, that wants to search Deezer and load whole tracks into its own audio
engine. OpenDeezer stays a separate program: your app talks to its local HTTP
API. The full reference is [web-api.md](../web-api.md); this page is the short
path through it.

What you get:

- text search over tracks, albums, artists and playlists;
- the user's own playlists and liked tracks, and the tracks of any album or
  playlist;
- each track as the file Deezer delivers it (MP3 or FLAC, decrypted, not
  transcoded), with `Range` support.

What you do not get: BPM, key, gain or ISRC. The API does not expose them, so
analyse the file yourself as you do for local files.

## The login stays in OpenDeezer

Your app never asks for a Deezer e-mail, password or ARL, and it never sees
one. The user signs in to Deezer inside OpenDeezer, and only OpenDeezer holds
that session. Your app authenticates to OpenDeezer with an **integration
token** the user creates for it. No route a token can reach returns the Deezer
credentials.

A token is scoped. Ask the user for these two scopes and nothing more:

| Scope | What it opens |
| --- | --- |
| `library` | search, browse, the user's playlists and liked tracks; read only |
| `stream` | the audio itself |

A token with these two grants nothing else: no view of what OpenDeezer is
playing, no control of its player, queue or settings, no edits to the library.
(`control`, the third scope, is for remote controls; a DJ app does not need
it.)

The scope describes what the token grants, and OpenDeezer enforces it on every
request made with the token, which is what protects the user when the token is
used from another device. It is not a sandbox for software on the user's own
computer: there OpenDeezer trusts its own desktop window by a header sent over
loopback, and any local program could send that header. So on the same machine
the limit relies on your app using only its token. Do that: never send
`X-OpenDeezer-Client`.

## Getting a token

The user creates it once, in the OpenDeezer desktop app:

1. Open **Remote** and find **Other apps**.
2. Choose **Another app**, name it (for example "DJ app"), tick
   **Play audio elsewhere** and **Search and browse** (nothing is ticked to
   begin with), then **Create connection**.
3. Copy the token (`odt_` followed by 43 characters) and the address shown
   under it. They are shown once.

Network access does not have to be on. While it is off the dialog shows the
address for an app on the same computer, `http://127.0.0.1:<port>` with the
port OpenDeezer is really using, and the token works only from that computer.
With network access on, the dialog shows the computer's address on the home
network instead; the token still works over loopback too.

The same can be done from a terminal on that computer. `scopes` is required:
there is no default.

```sh
curl -s -X POST http://127.0.0.1:7655/api/remote/tokens \
  -H "X-OpenDeezer-Client: 1" -H "Content-Type: application/json" \
  -d '{"label":"DJ app","scopes":["library","stream"]}'
# {"id":"9f2c41d07ab35e18","label":"DJ app","scopes":["library","stream"],
#  "createdAt":"2026-12-31T10:00:00Z","lastSeen":null,"token":"odt_..."}
```

That route only answers the computer OpenDeezer runs on. Your app should have
a settings field where the user pastes the token; store it like a password.
The user removes the connection in the same screen, which ends the token and
any transfer it has open at once.

## Base URL and headers

- Base URL on the same computer: `http://127.0.0.1:7655`. 7655 is the default
  port; the desktop app picks a free one when 7655 is taken, so make the base
  URL a setting. Use `127.0.0.1` or `localhost` as the host name.
- Send the token on every request: `Authorization: Bearer odt_...` (or
  `X-OpenDeezer-Session: odt_...`). A token is never accepted in the URL.
- Do not send `X-OpenDeezer-Client` (it would make your app the desktop UI
  instead of a scoped token, see above) or an `Origin` header.
- Responses are JSON, errors are `{"error":"..."}`. Ids are strings.
- From another computer the API is only reachable while the user has network
  access on, at the address the Remote screen shows, over plain HTTP. Prefer
  running both programs on one machine.

## Is OpenDeezer there, and signed in?

| What you see | Meaning | What to tell the user |
| --- | --- | --- |
| connection refused | OpenDeezer is not running (or the port is another one) | start OpenDeezer |
| `401 {"error":"invalid_token"}` | the token is wrong or was removed | create a new connection |
| `403 {"error":"forbidden_scope"}` | the token lacks the scope for this route | recreate it with both scopes |
| `401 {"error":"not logged in"}` | OpenDeezer runs but has no Deezer session | sign in to Deezer in OpenDeezer |

Check at startup with two calls:

```sh
curl -s http://127.0.0.1:7655/api/session -H "Authorization: Bearer $TOKEN"
# {"role":"integration","local":false,"tokenId":"9f2c41d07ab35e18","label":"DJ app",
#  "scopes":["library","stream"],"instanceId":"5c0e...32 hex characters"}

curl -s http://127.0.0.1:7655/api/auth/status -H "Authorization: Bearer $TOKEN"
# {"loggedIn":true,"loggingIn":false,
#  "account":{"userId":"...","name":"...","offer":"...","canHq":true,"canHifi":true,
#             "premium":true,"loggedIn":true,"family":false},
#  "loginError":""}
```

`loggingIn` is `true` for a moment after OpenDeezer starts, while it restores
its session: retry shortly. `canHq` and `canHifi` say whether the account gets
320 kbps MP3 and FLAC.

## Endpoints

All are `GET`. `Track`, `Album`, `Artist` and `Playlist` are:

```jsonc
Track    {"id","name","durationMs","artists":[{"id","name"}],"artistLine","artistId","albumName","artworkUrl","explicit"}
Album    {"id","name","artists":[{"id","name"}],"artworkUrl"}
Artist   {"id","name","artworkUrl","nbFans"}
Playlist {"id","name","owner","trackCount","artworkUrl"}
```

`artworkUrl` is an `https` URL on Deezer's image servers.

| Path | Scope | Response |
| --- | --- | --- |
| `/api/search?q=` | `library` | `{"tracks":[Track],"albums":[Album],"artists":[Artist],"playlists":[Playlist]}` |
| `/api/album/{id}` | `library` | `{"tracks":[Track]}` |
| `/api/playlist/{id}` | `library` | `{"tracks":[Track]}` |
| `/api/artist/{id}` | `library` | `{"artist":Artist,"top":[Track],"albums":[Album],"related":[Artist]}` |
| `/api/artist/{id}/top` | `library` | `{"tracks":[Track]}` |
| `/api/charts` | `library` | `{"tracks","albums","artists","playlists"}` |
| `/api/library/playlists` | `library` | `{"playlists":[Playlist]}`, the user's playlists |
| `/api/library/tracks` | `library` | `{"tracks":[Track]}`, the user's liked tracks |
| `/api/track/{id}` | `library` or `stream` | `{"id","title","artist","album","coverUrl","durationMs"}`; `404 {"error":"no_such_track"}` |
| `/api/album/{id}/header`, `/api/playlist/{id}/header` | `library` | `{"id","kind","title","artist","coverUrl","trackCount","durationMs"}` |
| `/api/stream/{trackId}?q=` (also `HEAD`) | `stream` | the audio file |
| `/api/session`, `/api/auth/status`, `/api/version` | `library` | see above; `{"version":"..."}` |

`q` on search is required and at most 500 characters (`400` otherwise).

### Search

```sh
curl -s "http://127.0.0.1:7655/api/search?q=daft%20punk%20harder" \
  -H "Authorization: Bearer $TOKEN"
```

```jsonc
{
  "tracks": [
    {"id":"3135556","name":"Harder, Better, Faster, Stronger","durationMs":224000,
     "artists":[{"id":"27","name":"Daft Punk"}],"artistLine":"Daft Punk","artistId":"27",
     "albumName":"Discovery","artworkUrl":"https://...","explicit":false}
  ],
  "albums": [], "artists": [], "playlists": []
}
```

### A playlist's tracks

```sh
curl -s http://127.0.0.1:7655/api/library/playlists -H "Authorization: Bearer $TOKEN"
# {"playlists":[{"id":"908622995","name":"Saturday set","owner":"...","trackCount":42,"artworkUrl":"https://..."}]}

curl -s http://127.0.0.1:7655/api/playlist/908622995 -H "Authorization: Bearer $TOKEN"
# {"tracks":[Track, ...]}
```

### The audio file

```sh
curl -s -D headers.txt -o track.mp3 \
  "http://127.0.0.1:7655/api/stream/3135556?q=mp3_320" \
  -H "Authorization: Bearer $TOKEN"
```

- **Quality.** `q` is `mp3_128`, `mp3_320` or `flac` (or `0`, `1`, `2`).
  Without it you get the quality set in OpenDeezer. If your decoder does not
  read FLAC, always ask for `mp3_320`.
- **What you actually got.** The account's subscription can lower the format.
  Read `X-OpenDeezer-Format` (`MP3_128`, `MP3_320`, `FLAC`) and `Content-Type`
  (`audio/mpeg` or `audio/flac`) and name the temp file from them, not from
  what you asked for.
- **Previews.** An account that is not entitled to full tracks is served
  Deezer's 30-second preview, with the header `X-OpenDeezer-Preview: 1`. Show
  that in the deck instead of loading it as the full track.
- **Range.** `Accept-Ranges: bytes` and `Content-Length` are sent. One range
  per request (`bytes=a-b`, `bytes=a-`, `bytes=-n`) gets `206` with
  `Content-Range`; a range past the end gets `416`. `HEAD` gives the headers
  without a transfer. If Deezer's CDN does not declare a size the answer is
  `200` without `Content-Length` and with `Accept-Ranges: none`.
- **No side effects.** Fetching a track does not touch OpenDeezer's own
  player or queue, is not reported to Deezer as a listen and does not enter
  OpenDeezer's history. OpenDeezer writes nothing to disk for it.

## Errors and limits

| Status | Body | When |
| --- | --- | --- |
| `400` | a message | bad id, bad `q`, missing search query |
| `401` | `invalid_token` / `not logged in` | see the table above |
| `403` | `forbidden_scope` | route outside the token's scopes |
| `404` | `no_such_track` and similar | unknown id on the metadata routes |
| `429` | `rate_limited`, with `Retry-After` (seconds) | too many requests, or the lookup budget is spent |
| `502` | `stream_unavailable` | the track cannot be resolved (not available on this account or in this country, or Deezer failed) |
| `503` | `too_many_streams`, with `Retry-After` | too many transfers at once |
| `500` | `internal error` | any other failure; the detail is in OpenDeezer's log only |

- 20 requests per second per token (burst of 60).
- 4 audio transfers at once per token, 8 in total. Two decks loading at the
  same time is fine; do not prefetch a whole playlist in parallel.
- Resolving a track OpenDeezer has not resolved yet costs one unit of a
  budget of 10 that refills at one every 2 seconds. The same track and
  quality is then free for 10 minutes, so a `HEAD` followed by the `GET`, or
  several range requests, cost one unit. Preloading dozens of tracks in a
  burst will hit `429`: honour `Retry-After`.
- The same budget pays for metadata OpenDeezer has to ask Deezer for: a
  `/api/track/{id}` it has not seen yet, and an `/api/album/{id}/header` or
  `/api/playlist/{id}/header` that is not cached. Do not call those once per
  tile. The list responses (search, album, playlist, library) already carry
  the title, artist, album, duration and cover of every track, and cost
  nothing from this budget: build your browser from them, and keep the budget
  for loading decks.

## Rules of use

- **Cache per track and format, for the session only.** Download a track once
  into your temp folder, keyed by track id and the format you received, and
  reuse that file while your app runs. Delete the files when it exits. Do not
  build a permanent library out of them.
- **Do not redistribute or record.** The files are the user's Deezer stream
  for their own playback. Do not export them, share them or offer a "record
  the mix to a file" function that includes them.
- **The API is local to the user's machine.** Do not proxy it to the internet
  and do not send the token anywhere else.
- **Treat the token as a secret.** It never expires; the user ends it in
  OpenDeezer.

## A minimal client in C++ (libcurl)

It searches, takes the first track and downloads it to a temp file that a deck
can load. Error handling is reduced to the cases above. JSON parsing is left
to the library you already use; the sketch pulls the first track id out by
hand to stay self-contained.

```cpp
// g++ -std=c++20 source.cpp -lcurl
#include <curl/curl.h>
#include <cctype>
#include <cstdio>
#include <filesystem>
#include <iostream>
#include <string>

static const std::string kBase = "http://127.0.0.1:7655"; // make this a setting

static size_t toString(char* p, size_t s, size_t n, void* out) {
    static_cast<std::string*>(out)->append(p, s * n);
    return s * n;
}
static size_t toFile(char* p, size_t s, size_t n, void* out) {
    return std::fwrite(p, s, n, static_cast<FILE*>(out));
}
// Collects the two headers that say what was served.
struct Served { std::string format; bool preview = false; };
static size_t onHeader(char* p, size_t s, size_t n, void* out) {
    std::string line(p, s * n);
    auto* served = static_cast<Served*>(out);
    auto value = [&](const char* name) -> std::string {
        std::string lower = line;
        for (auto& c : lower) c = static_cast<char>(std::tolower(static_cast<unsigned char>(c)));
        std::string key = std::string(name) + ":";
        if (lower.rfind(key, 0) != 0) return "";
        auto v = line.substr(key.size());
        v.erase(0, v.find_first_not_of(" \t"));
        v.erase(v.find_last_not_of(" \t\r\n") + 1);
        return v;
    };
    if (auto v = value("x-opendeezer-format"); !v.empty()) served->format = v;
    if (auto v = value("x-opendeezer-preview"); v == "1") served->preview = true;
    return s * n;
}

// Returns the HTTP status, or 0 when OpenDeezer cannot be reached.
static long get(const std::string& url, const std::string& token,
                curl_write_callback write, void* sink, Served* served = nullptr) {
    CURL* c = curl_easy_init();
    curl_slist* h = curl_slist_append(nullptr, ("Authorization: Bearer " + token).c_str());
    curl_easy_setopt(c, CURLOPT_URL, url.c_str());
    curl_easy_setopt(c, CURLOPT_HTTPHEADER, h);
    curl_easy_setopt(c, CURLOPT_WRITEFUNCTION, write);
    curl_easy_setopt(c, CURLOPT_WRITEDATA, sink);
    if (served) {
        curl_easy_setopt(c, CURLOPT_HEADERFUNCTION, onHeader);
        curl_easy_setopt(c, CURLOPT_HEADERDATA, served);
    }
    long status = 0;
    if (curl_easy_perform(c) == CURLE_OK) curl_easy_getinfo(c, CURLINFO_RESPONSE_CODE, &status);
    curl_slist_free_all(h);
    curl_easy_cleanup(c);
    return status;
}

int main(int argc, char** argv) {
    if (argc < 3) { std::cerr << "usage: source <token> <query>\n"; return 2; }
    const std::string token = argv[1];
    curl_global_init(CURL_GLOBAL_DEFAULT);

    // 1. Search.
    CURL* esc = curl_easy_init();
    char* q = curl_easy_escape(esc, argv[2], 0);
    std::string body;
    long status = get(kBase + "/api/search?q=" + q, token, toString, &body);
    curl_free(q);
    curl_easy_cleanup(esc);
    if (status == 0)   { std::cerr << "OpenDeezer is not running\n"; return 1; }
    if (status == 401) { std::cerr << "token refused or not signed in to Deezer: " << body << "\n"; return 1; }
    if (status != 200) { std::cerr << "search failed: " << status << " " << body << "\n"; return 1; }

    // 2. First track id: {"tracks":[{"id":"3135556",...  (use a JSON library in real code)
    const std::string mark = "\"tracks\":[{\"id\":\"";
    auto at = body.find(mark);
    if (at == std::string::npos) { std::cerr << "no track found\n"; return 1; }
    at += mark.size();
    const std::string id = body.substr(at, body.find('"', at) - at);

    // 3. Download the whole file. Ask for MP3 if the decks do not read FLAC.
    auto tmp = std::filesystem::temp_directory_path() / ("od-" + id + ".part");
    FILE* f = std::fopen(tmp.string().c_str(), "wb");
    if (!f) { std::cerr << "cannot write " << tmp << "\n"; return 1; }
    Served served;
    status = get(kBase + "/api/stream/" + id + "?q=mp3_320", token, toFile, f, &served);
    std::fclose(f);
    if (status != 200) {                      // 429 and 503 carry Retry-After
        std::filesystem::remove(tmp);
        std::cerr << "download failed: " << status << "\n";
        return 1;
    }

    // 4. Name it by what was served, and keep it as the session cache entry.
    const bool flac = served.format.find("FLAC") != std::string::npos;
    auto file = std::filesystem::temp_directory_path() /
                ("od-" + id + "-" + served.format + (flac ? ".flac" : ".mp3"));
    std::filesystem::rename(tmp, file);
    std::cout << file.string() << (served.preview ? "  (30-second preview)" : "") << "\n";
    // deck.loadFile(file);

    curl_global_cleanup();
    return 0;
}
```

In JUCE the same requests are `juce::URL(...).createInputStream(
juce::URL::InputStreamOptions(juce::URL::ParameterHandling::inAddress)
.withExtraHeaders("Authorization: Bearer " + token).withResponseHeaders(&headers)
.withStatusCode(&status))`, copied into a `juce::TemporaryFile`.
