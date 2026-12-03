# Web API

A local JSON + SSE HTTP API over the OpenDeezer engine, consumed by the web UI
(`gui/web`). The engine routes live in `internal/webapi`. `internal/webhost`
puts the session layer (`internal/websession`) in front of them and adds remote
control, party mode (`internal/party`) and the static web bundle. The engine
adapter and the standalone entry point live in `corelib` behind the `webapp`
build tag, so the default c-archive / c-shared library build is unaffected.

## Build and run

```sh
# cgo is required (the audio layer uses malgo)
go build -tags webapp -o opendeezer-web ./corelib
./opendeezer-web --serve --web-dir gui/web/dist     # http://127.0.0.1:7655/
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--serve` | off | Serve the UI and the API. Required; without it the binary prints usage and exits 2. |
| `--port N` | `7655` | TCP port. `0` picks a free port (logged on stderr). |
| `--web-dir DIR` | none | Directory with the built web UI (`index.html`, `assets/`). Without it only `/api` is served. |
| `--lan-addr IP[:PORT]` | primary IPv4, same port | Address the LAN listener binds when remote access is turned on. |
| `--allow-origin a,b` | none | Desktop shell extras: bare hostnames accepted as `Host`, full origins allowed to call the API (see below). |
| `--dev` | off | Development only: also allow the dev server origins `http://localhost:5173` and `http://127.0.0.1:5173`. Prints a warning on stderr. |
| `--no-auto-login` | off | Do not restore the stored session at startup. |

The process always listens on `127.0.0.1`. LAN access is off at startup and
there is no flag to turn it on: the owner enables it at runtime
(`POST /api/remote/lan`), which opens a second listener on the LAN address.
Nothing about sessions or parties is stored: a restart signs every device out
and ends the party. Two things are stored, in
`<config dir>/opendeezer/web-remote.json`: the integration tokens (their
SHA-256, never the token) and the "keep LAN access on" setting, which is the
one way LAN access comes back by itself after a restart (see Integration
tokens).

Tests: `go test ./internal/webapi ./internal/websession ./internal/party
./internal/webhost` (fake engine, no cgo) and `go test -tags webapp ./corelib`
(real engine, logged out).

## Security model

One layer, `websession.Middleware`, decides who the caller is for every `/api`
request, on both listeners:

| Caller | Becomes | May call |
| --- | --- | --- |
| Loopback socket, local `Host`, header `X-OpenDeezer-Client: 1` | implicit host | everything |
| Valid token of a paired device | host | everything |
| Valid token of a party guest | guest | the guest routes only, anything else is `403` |
| Integration token (`odt_...`) | integration | the routes of its scopes only, anything else is `403 forbidden_scope` |
| Signed stream URL | integration | `GET`/`HEAD /api/stream/{trackId}` of the one track it was signed for, while whoever signed it (token, paired device) still exists |
| No session | anonymous | `POST /api/pair`, `POST /api/party/join` |

- **Client header.** The desktop UI must send `X-OpenDeezer-Client: 1` (any
  non-empty value) on every API call. A page on another site cannot add a
  custom header without a CORS preflight, which only the configured origins
  pass. Without the header a loopback request gets
  `403 {"error":"client_header_required"}`. There is no exception for the
  event streams: `EventSource` cannot send the header, so the desktop UI opens
  them with a ticket like every other client.
- **Session token.** A paired device or a guest sends its token in
  `X-OpenDeezer-Session` (or `Authorization: Bearer`). Tokens are returned
  once, by `POST /api/pair` or `POST /api/party/join`; only their hash is kept.
  An unknown token is `401 {"error":"invalid_session"}`; a missing one from a
  non-loopback caller is `401 {"error":"session_required"}`.
- **Event stream tickets.** Every client, the desktop UI included, calls
  `POST /api/sse-ticket` (with its client header or session token) and opens
  the stream with `?ticket=...`. A ticket works once and for 30 s; a new
  connection, a reconnect included, needs a new one. A ticket minted for the
  desktop UI only works over a loopback socket.
- **Credentials in URLs.** Two things are accepted in a query string, because
  the clients that need them cannot send headers: the event stream ticket
  above (single use, 30 s) and the signature of a signed stream URL (one
  track, 6 h, see "Audio stream"). A signed stream URL is a credential in a
  URL in the full sense: it is reusable until it expires and it ends up in the
  logs of whatever plays it. Session tokens and integration tokens are never
  accepted in a URL.
- **No reverse proxy on the same machine.** The desktop UI is recognised by
  its loopback socket. A reverse proxy running on the same host connects over
  loopback for every caller, so every caller would look local: this setup is
  unsupported. Do not put one in front of the API.
- **Plain HTTP on the LAN.** LAN traffic is not encrypted: session tokens,
  integration tokens, signed stream URLs, pairing and join codes cross the
  network in clear, and so does the audio. Anyone who can capture traffic on
  the network can replay an integration token until it is revoked. Turn LAN
  access on only on a network you trust (home Wi-Fi), never on a public or
  shared one.
- **Integration tokens are scoped, not hosts.** A token never expires and
  survives restarts, so it gets less than a paired device: `control` drives
  the player and reads the library, `stream` fetches audio, and neither can
  sign the Deezer account in or out, change the stored settings, start
  downloads, pair devices, run a party, or mint, list or revoke tokens.
  `control` is still real control of what the owner hears: it starts and
  stops playback, replaces the queue, and sets the volume, shuffle, repeat
  and the sleep timer (`POST /api/player/volume`, `shuffle`, `repeat`,
  `sleep`). What it cannot touch is `PATCH /api/settings` (quality, download
  folder, audio device, ...) and the equaliser. Only the desktop UI
  itself manages tokens. A token is useless from the network while LAN
  access is off; it does not turn LAN access on.
- **Who can fetch audio.** The desktop UI, a paired device, a token with the
  `stream` scope, and whoever holds a signed stream URL (for that one track,
  until it expires). Guests and anonymous callers never. Audio served this way
  is the decrypted file: treat a `stream` token like the account's music.
- **A paired device is a full host.** It can do everything the desktop UI can:
  control playback, change settings, sign the Deezer account in or out, start
  downloads, pair further devices. Pair only your own devices, and revoke them
  (`DELETE /api/remote/sessions/{id}`) when they are lost.
- **`--dev` is for development.** It lets any page served from
  `localhost:5173` or `127.0.0.1:5173` act as the desktop UI. Never ship or
  run a release build with it.
- **LAN listener limits.** 128 connections at most; a request other than an
  event stream or an audio stream must arrive within 15 s and be answered
  within 30 s. Those two bound each write instead (10 s and 60 s).
- **No framing.** The bundle is sent with `X-Frame-Options: DENY` and
  `Content-Security-Policy: frame-ancestors 'none'`; every response carries
  `X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`.
- **Host guard (DNS rebinding).** `Host` must be `localhost`, `*.localhost`,
  a `--allow-origin` hostname or an IP literal; any other name is
  `403 {"error":"forbidden_host"}`. Only a loopback socket talking to a local
  name is the desktop UI; a request whose `Host` is the LAN address needs a
  session.
- **Origin guard.** `Origin`, when present, must be the request's own origin.
  On loopback it may also be an exact `--allow-origin` origin
  (`wails://wails`) or, with `--dev`, the dev server; only those get CORS
  headers. Anything else is `403 {"error":"forbidden_origin"}`. A request
  without `Origin` that the browser's fetch metadata marks as cross-site is
  rejected unless it is a plain navigation with a safe method.
- **`--allow-origin` syntax.** A bare hostname (`wails.localhost`) is accepted
  as `Host` on loopback. An entry with a scheme (`wails://wails`,
  `http://wails.localhost`) is accepted as that exact `Origin`. Unlike before,
  a bare hostname does not also allow origins on that host: list the origin.
- **Paths.** Routes are matched on the escaped path, exactly: no trailing
  slash, no percent-encoded letters. A path with an encoded slash or backslash
  is `400 {"error":"bad_path"}`.
- **Rate limits.** Guests: 5 requests/s (burst 20) per session, and 1 search/s
  (burst 3). Anonymous callers: 1 request/s (burst 10) per address. Integration
  tokens: 20 requests/s (burst 60) per token, and a budget of 10 lookups that
  have to ask Deezer (a track not resolved yet on `/api/stream`, `HEAD`
  included; an uncached `/api/track/{id}` or header), refilled at one every
  2 s, per token or paired device. Wrong pairing or join codes lock the
  address out (see `internal/websession`), and so do wrong integration tokens
  and tickets, and forged stream signatures, counted apart: 10 of a kind
  within 5 minutes lock the address (IPv6: its /64) out of further guesses of
  that kind for 5 minutes. The lockout only refuses credentials that do not
  check out: a valid token, ticket or signed URL is accepted from a locked-out
  address, so bad requests from the integration's address cannot take the
  integration offline. Loopback is never locked out. Limited requests get
  `429` with `Retry-After`. The desktop UI is never limited.
- **Bodies.** Remote and party routes accept 16 KiB at most (`413`). The engine
  routes accept 8 MiB from a host and 1 MiB from an integration token (a
  `control` token reaches `PUT /api/queue` and `POST /api/player/play`, which
  take track lists): over that, `413 {"error":"body_too_large"}` when
  `Content-Length` says so, `400` when only reading the body does.
- **Guests never reach** auth, settings, library, history, downloads, the
  queue, player control (other than the skip vote) or the engine search. They
  never receive a session id, an address or the join code: participants are
  identified by per-party public ids (`g3`).
- **Static files** are public and read-only. Nothing under `/api` is ever
  served from the bundle.
- **ARL handling.** The ARL is accepted only in the `POST /api/auth/login`
  body. It is never logged and never returned by any endpoint, and malformed
  request bodies are not echoed back. It is stored only where the TUI and
  the native GUIs already keep it: `<config dir>/opendeezer/arl.txt` (mode
  0600), written on a successful login and deleted on logout. The write is
  atomic (a temp file in the same directory, renamed over `arl.txt`).
- **`DEEZER_ARL`.** When the environment variable is set it takes precedence
  over `arl.txt` at startup, and logout cannot clear it: logout ends the
  session for the running process, but the next start (without
  `--no-auto-login`) logs in again from the variable. Unset it to stay logged
  out.
- **Error detail.** Unclassified engine and Deezer failures are answered with
  a generic `500 {"error":"internal error"}`. The detail goes to the server
  log only, with URL query strings and credential parameters redacted (a
  transport error from Deezer carries the request URL, `api_token` included).
  The same redaction applies to `PlayerState.error` and to the `error` field
  of download summaries.

## Conventions

- Bodies are JSON. Errors are `{"error":"message"}` with a status:
  `400` invalid request, `401` no Deezer session (`"not logged in"`) or no
  valid web session (`session_required`, `invalid_session`, `invalid_token`,
  `invalid_ticket`, `invalid_signature`, `invalid_code`), `403` guard, role,
  guest allowlist or token scope (`forbidden_scope`), `404` unknown route or
  wrong method, `409` conflict, `413` body too large, `429` rate limited, `501` event streaming
  unavailable on this host, `502` the engine could not start playback (fixed
  message), `500` any other engine/Deezer failure, always with the generic
  message `"internal error"` (see Error detail above).
- Mutations with nothing to return answer `{"ok":true}`.
- Ids are Deezer ids as strings (`[A-Za-z0-9_]`, optional leading `-`, at most
  64 characters). This is enforced everywhere an id is accepted: path
  segments, the id fields of `PlayRequest`, `trackId` in queue-add, and the
  `id` of every track object in a `tracks` array. An invalid or missing id is
  a `400`.
- Wire shapes are the engine's own (`internal/bridge`), identical to what the
  native GUIs receive:

```jsonc
Track    {"id","name","durationMs","artists":[{"id","name"}],"artistLine","artistId","albumName","artworkUrl","explicit"}
Album    {"id","name","artists":[{"id","name"}],"artworkUrl"}
Artist   {"id","name","artworkUrl","nbFans"}
Playlist {"id","name","owner","trackCount","artworkUrl"}
Podcast  {"id","name","description","artworkUrl","episodeCount"}
Episode  {"id","title","description","artworkUrl","durationMs","releaseDate","podcastName",
          "podcastId"}   // podcastId only where the source names the show (latest, progress)
```

## Endpoints

### Auth

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/auth/status` | | `AuthStatus` |
| POST | `/api/auth/login` | `{"arl":"..."}` | `AuthStatus`; on failure `{"error","kind"}` with `401` (`kind:"expired"`), `503` (`"network"`) or `502` (`"other"`) |
| GET | `/api/auth/web-login` | | `WebLoginStatus` (desktop app; see below) |
| POST | `/api/auth/web-login` | | Opens the Deezer sign-in window. `WebLoginStatus`; `404 web_login_unavailable` when the server has no window, `403 local_only` for a paired device, `409 web_login_active` while one is open |
| DELETE | `/api/auth/web-login` | | Closes the window (no-op when none is open). `WebLoginStatus`; `404` and `403` as above |
| POST | `/api/auth/logout` | | `AuthStatus`. Stops playback, clears the queue, deletes `arl.txt`, disconnects an OpenDeezer Connect device and closes the control server (remote control, MCP, phone remote; its pairing sessions are dropped). The next login restarts the control server on the same address. Discord presence clears within a second. |

```jsonc
AuthStatus {
  "loggedIn": true,
  "loggingIn": false,          // a login (e.g. startup auto-login) is in flight
  "account": {"userId","name","offer","canHq","canHifi","premium","loggedIn"},  // or null
  "loginError": ""             // kind of the last failed login: "" | expired | network | other
}
```

`loginError` is only ever set while `loggedIn` is false. A failed login while
a session is active (a re-login with a bad ARL) leaves that session untouched:
the login call answers with its error and `kind`, and the status keeps
reporting `loggedIn: true` with an empty `loginError`. `other` covers a
failure before Deezer was contacted (the audio output could not be opened).

#### Sign-in window (desktop app)

The desktop app can sign in without an ARL being pasted: it shows Deezer's own
sign-in page (`https://www.deezer.com/login`) in a window of its own, the
user signs in there, and the app reads the `arl` cookie of `.deezer.com` from
that window's cookie store and logs the engine in with it, exactly as
`POST /api/auth/login` would. The password is typed into Deezer's page; the
app and this API never see it.

```jsonc
WebLoginStatus {
  "available": true,   // this caller may open the window
  "state": "idle",     // idle | open (window showing) | signing_in (cookie captured, engine logging in)
  "error": ""          // why the last attempt ended without a session:
                       // "" | timeout | failed (no window) | expired | network | other
}
```

- **Who.** Only the desktop UI itself (the implicit local host). The server
  has a window only in the desktop app on Windows: under `--serve` `available`
  is `false` and `POST`/`DELETE` answer `404`. A paired phone is a host, but
  it gets `available: false` and `403 local_only`: it cannot open a window on
  the computer. Guests never reach the routes.
- **Flow.** `POST` returns at once with `state: "open"`. A successful sign-in
  arrives like any other, as an `auth` event (`loggingIn`, then `loggedIn`).
  Anything else is read with `GET` while `state` is not `idle`: the user
  closing the window or `DELETE` end it with `error: ""`; after 10 minutes the
  window closes with `error: "timeout"`. One window at a time. `DELETE`
  cannot stop a login the engine has already started (`signing_in`).
- **Navigation.** The window's top-level page may only be an `https` page on
  `deezer.com` or a subdomain; any other navigation is cancelled, and the
  page cannot open further windows (a Deezer link that asks for one opens in
  the same window). Frames are not restricted (Deezer's captcha runs in one).
  The Google, Apple and Facebook buttons of Deezer's page therefore do not
  work there: those flows need a pop-up tied to the page that opened it, and
  Google refuses embedded web views. Such accounts use the ARL field.
- **Secrets.** The ARL goes from the window's cookie store to the engine's
  login in memory. It is never logged, never part of a URL and never returned
  by any endpoint, `WebLoginStatus` included; it is persisted only by the
  engine, in `arl.txt`, as for `POST /api/auth/login`. The window uses a
  throwaway web profile (`<config dir>/opendeezer/webview-login/p-*`), apart
  from the profile of the app's own UI: its cookies are cleared and the
  directory deleted when the window closes, whatever the outcome, and
  leftovers are swept when the app starts and stops. Only the host of a
  blocked navigation is logged, never a page URL.

### Browse

| Method | Path | Response |
| --- | --- | --- |
| GET | `/api/home` | `{"topTracks":[Track],"topAlbums":[Album],"playlists":[Playlist]}` (global charts + the user's playlists) |
| GET | `/api/flow` | `{"tracks":[Track]}` |
| GET | `/api/charts` | `{"tracks","albums","artists","playlists"}` (global) |
| GET | `/api/search?q=` | `{"tracks":[Track],"albums":[Album],"artists":[Artist],"playlists":[Playlist]}` |
| GET | `/api/search/podcasts?q=` | `{"podcasts":[Podcast]}` |
| GET | `/api/album/{id}` | `{"tracks":[Track]}` |
| GET | `/api/playlist/{id}` | `{"tracks":[Track]}` |
| GET | `/api/artist/{id}` | `{"artist":Artist,"top":[Track],"albums":[Album],"related":[Artist]}` |
| GET | `/api/artist/{id}/top` | `{"tracks":[Track]}` |
| GET | `/api/mix/track/{id}` | `{"tracks":[Track]}` (song radio; the seed is first) |
| GET | `/api/mix/artist/{id}` | `{"tracks":[Track]}` (artist radio) |
| GET | `/api/podcast/{id}` | `{"podcast":Podcast,"available":bool}`, one show by id (`episodeCount` is 0 here); `available` is `false` for a show Deezer has disabled |
| GET | `/api/podcast/{id}/episodes` | `{"episodes":[Episode]}`, the whole list, newest first; `podcastName` and often `artworkUrl` are empty here, take them from the show. Empty for a disabled show |
| GET | `/api/podcasts/popular` | `{"podcasts":[Podcast]}`, Deezer's podcast chart (up to 50; `episodeCount` is 0 here) |
| GET | `/api/podcasts/latest` | `{"episodes":[Episode]}`, the newest episodes of the followed shows, newest first (up to 20); episodes Deezer no longer serves are left out |
| GET | `/api/podcasts/progress` | `{"progress":[{"episode":Episode,"positionMs":N,"played":bool}]}`, where the account stopped in each episode it started (up to 100 bookmarks read; those of episodes Deezer no longer serves are left out) |
| GET | `/api/lyrics/{trackId}` | `{"plain":"...","synced":[{"timeMs","text"}],"isSynced":bool}` |
| GET | `/api/track/{id}` | `{"id","title","artist","album","coverUrl","durationMs"}` (the `track` of `NowPlaying`); `404 {"error":"no_such_track"}` |
| GET | `/api/album/{id}/header` | `Header`; `404 {"error":"no_such_album"}` |
| GET | `/api/playlist/{id}/header` | `Header`; `404 {"error":"no_such_playlist"}` |

```jsonc
Header {
  "id": "302127", "kind": "album",      // or "playlist"
  "title": "Discovery",                 // album name / playlist name
  "artist": "Daft Punk",                // album: the artist most tracks are by; playlist: its owner
  "coverUrl": "https://...",
  "trackCount": 14,
  "durationMs": 3660000                 // sum over the tracks
}
```

The three metadata routes are for clients that show a tile or a title without
loading a page: hosts and `control` tokens, and `stream` tokens for
`/api/track/{id}` only. They are derived from calls the engine already has
(the track lookup, the album and playlist track lists, the library's
playlists), not from a metadata call of their own, which sets their limits:
an album's `artist` is read off its tracks; a playlist's `title`, `artist`
(owner) and picture are only known when the playlist is in the signed-in
account's library, and are `""` (cover: the first track's) for any other
playlist; `durationMs` of a track is whole seconds. Answers are kept for a
minute; a lookup that is not held costs one unit of the caller's lookup budget
(see "Rate limits": `429` when it is spent). `401 "not logged in"` without a
Deezer session, `502 {"error":"metadata_unavailable"}` when Deezer cannot be
asked.

### Library

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/library/tracks` | | `{"tracks":[Track]}` (liked tracks) |
| GET | `/api/library/track-ids` | | `{"ids":["123",...]}` (for heart state) |
| GET | `/api/library/playlists` | | `{"playlists":[Playlist]}` |
| PUT / DELETE | `/api/library/tracks/{id}` | | like / unlike |
| GET | `/api/library/podcasts` | | `{"podcasts":[Podcast]}` (followed shows; `episodeCount` is 0 here) |
| PUT / DELETE | `/api/library/podcasts/{id}` | | follow / unfollow a show |
| POST | `/api/playlists` | `{"title"}` | `{"id":"..."}` |
| PATCH | `/api/playlists/{id}` | `{"title"}` | rename |
| DELETE | `/api/playlists/{id}` | | delete |
| PUT / DELETE | `/api/playlists/{id}/tracks/{trackId}` | | add / remove a track |

**Podcast library.** The podcast routes (`/api/library/podcasts`,
`/api/podcasts/*`, `/api/podcast/{id}`) need a session. Where they get their data:

- `GET /api/podcasts/popular`: Deezer's public API (`/chart/0/podcasts`).
- `GET /api/podcast/{id}`: Deezer's public API (`/podcast/{id}`). It needs a
  session like the others; an id Deezer does not know is answered with the
  generic `500`.
- `GET /api/podcast/{id}/episodes`: Deezer's public API
  (`/podcast/{id}/episodes`). If that list is empty while it reports a
  non-zero `total`, the GraphQL API is asked (`GetPodcastEpisodes`) for the
  newest 900 episodes in one request: its cursors do not work, so it cannot
  be paged.
- `GET /api/library/podcasts`: Deezer's GraphQL API (`pipe.deezer.com`,
  operation `GetFavoritePodcasts`); if that fails or cannot describe every
  followed show, the public API (`/user/{id}/podcasts`), which only answers
  for a public profile. If the public API fails too, the shows the GraphQL
  API did describe are returned.
- follow / unfollow, `latest` and `progress`: the GraphQL API only
  (`AddPodcastToFavorite`, `RemovePodcastFromFavorite`,
  `GetLatestPodcastEpisodes`, `GetPodcastEpisodeBookmarks`). `latest` then
  describes the episodes in one more GraphQL call
  (`GetPodcastEpisodesByIds`), or one public lookup per episode if that call
  fails; an episode that cannot be described is left out.

**Disabled shows.** Deezer can disable a show and leave it in the account's
followed list, latest episodes and bookmarks. For such a show the public API
answers `"available": false` and an empty episode list with a non-zero
`total`, and the GraphQL API answers `Podcast does not exist`; its episodes
cannot be listed or played through any API. The GraphQL API returns the
entries that point at it as `null` next to an error for each one. Those
entries are skipped and the rest of the list is returned (before, one such
bookmark made `progress` answer `502`). The show itself stays in
`GET /api/library/podcasts` when the public API can list it, so that it can
be unfollowed; `GET /api/podcast/{id}` reports it with `"available": false`.

The GraphQL API is signed in to with a short-lived token that
`auth.deezer.com` issues for the session cookie; the cookie is sent to that
host only. A failed GraphQL call answers
`502 {"error":"deezer pipe <Operation>: <class> error"}`, where the class is
`network`, `auth`, `http`, `decode` or `graphql`, and the server's own reason
is written to the log. These operations are not part of a documented API.
The queries were checked against a live account; the two follow mutations
were only checked against the schema. The 502 text and the log say which one
fails if Deezer changes them.

`progress` is read-only: playing an episode through this API neither resumes
at `positionMs` nor updates it on Deezer. A client can resume by itself:
play the episode, then `POST /api/player/seek` to `positionMs`. Writing the
position back would use the GraphQL mutations `bookmarkPodcastEpisode`
(`episodeId`, `offset` in seconds) and `markAsPlayedPodcastEpisode`
(`episodeId`), which exist in the schema and are not called by the engine.

### History (machine-local listening log)

| Method | Path | Response |
| --- | --- | --- |
| GET | `/api/history?limit=50` | `{"entries":[{"trackId","title","artist","album","kind","startedAt","durationPlayedSec"}]}` newest first; `limit=0` returns all; `kind` is absent/`"track"` or `"episode"`; `startedAt` is unix seconds |
| GET | `/api/history/stats?days=0` | `{"topTracks":[{"trackId","title","artist","plays","totalSec"}],"topArtists":[{"artist","plays","totalSec"}],"totalSeconds":N}`; `days=0` is all time |

Works without a session.

### Downloads

Blocking: each request returns when the download has finished. Paid plans only.

| Method | Path | Response |
| --- | --- | --- |
| POST | `/api/downloads/track/{id}` | `{"path":"..."}` |
| POST | `/api/downloads/album/{id}` | `{"saved":N,"failed":N,"dir":"...","error":""}` (`200` even on partial failure; check `error`) |
| POST | `/api/downloads/playlist/{id}` | same summary |
| POST | `/api/downloads/offline/{id}` | `{"status":"downloaded"|"cached","key":"..."}`; caches the encrypted stream for zero-network playback; requires `mediaCacheMb > 0` |

The download folder is `downloadDir` in `/api/settings`.

### Player

| Method | Path | Body | Notes |
| --- | --- | --- | --- |
| GET | `/api/player` | | `PlayerState` |
| POST | `/api/player/play` | `PlayRequest` | Replaces the queue with the source and starts it |
| POST | `/api/player/pause` `resume` `toggle` `stop` | | |
| POST | `/api/player/next` `prev` | | Walk the queue (honours shuffle/repeat) |
| POST | `/api/player/seek` | `{"positionMs":N}` | |
| POST | `/api/player/volume` | `{"volume":0..1}` | |
| POST | `/api/player/shuffle` | `{"on":bool}` | |
| POST | `/api/player/repeat` | `{"mode":"off"|"all"|"one"}` | |
| POST | `/api/player/sleep` | `{"minutes":N}` or `{"endOfTrack":true}` | Arms the sleep timer |
| DELETE | `/api/player/sleep` | | Cancels it |

Every player command answers with the fresh `PlayerState`.

The audio player is created by the first login. Until then `pause`, `resume`,
`toggle`, `stop`, `next`, `prev`, `seek`, `volume` and both `sleep` calls
answer `401 {"error":"not logged in"}` instead of `200`. `next` and `prev`
also need the session, so they answer `401` after a logout. `shuffle` and
`repeat` are queue state and work at any time.

`play` validates every id it is given. With `tracks`, the value must be a
non-empty array and `index` must be inside it (`400` otherwise).

```jsonc
PlayRequest {                  // exactly one source
  "trackId": "…", "albumId": "…", "playlistId": "…",
  "mixTrackId": "…", "mixArtistId": "…", "flow": true,
  "tracks": [Track, …],        // only "id" is required; send durationMs when known
  "episodeId": "…", "durationMs": 0,   // podcast episode; does not touch the queue
  "index": 0                   // start position for tracks / album / playlist
}

PlayerState {
  "state": "stopped|loading|playing|paused|error",
  "positionMs": 0, "durationMs": 0, "volume": 1,
  "format": "MP3_320", "formatLabel": "MP3 · 320 kbps",
  "isPreview": false,          // 30 s preview (free-account fallback)
  "repeat": "off|all|one", "shuffle": false,
  "track": Track | null, "kind": "track|episode|",
  "queueIndex": -1, "queueLength": 0, "queueVersion": 0,
  "queueSource": QueueSource,  // see Queue: where the queue came from
  "sleep": {"active": false, "endOfTrack": false, "remainingMs": 0},
  "error": ""                  // last playback error when state == "error"
}
```

The engine owns the queue and auto-advance: when a track ends it plays the
next one itself. With `gapless` on or `crossfadeMs > 0` it also preloads the
next track so the transition is gapless or crossfaded (see Playback
behaviour). Each track it starts is reported to Deezer as a listen.

### Queue

All mutations answer with the fresh queue body
`{"version":N,"index":I,"tracks":[Track],"source":QueueSource}`. `version` is
bumped on content changes (including a change of `source`), not on cursor
moves. `index` is `-1` when the queue is empty.

```jsonc
QueueSource {
  "kind": "flow|mix_track|mix_artist|",  // "" for a finite queue
  "id": "…",                             // seed of a mix; omitted otherwise
  "endless": true                        // false exactly when kind is ""
}
```

**Endless sources.** A queue started with `play` from `flow`, `mixTrackId` or
`mixArtistId` remembers that source, and the engine keeps it going: whenever
fewer than 10 tracks are left to play it fetches another batch and appends it.
This happens in the engine, so it works with no UI open and for every
controller. A client that shows the queue can ask for the next batch earlier
with `POST /api/queue/more` (below), for a list that grows as it is scrolled.

- Tracks already in the queue or recently trimmed from it are skipped. If
  the source returns nothing new three times in a row, older tracks are
  allowed back (never the playing or upcoming ones), so it repeats rather
  than stops.
- Flow asks for a new batch. A track mix is continued from the last queued
  track; an artist mix asks the artist again and falls back to the last
  queued track when that brings nothing new.
- The source ends when the queue is replaced or cleared: `play` with a
  finite source (`trackId`, `albumId`, `playlistId`, `tracks`), `PUT` or
  `DELETE /api/queue`, logout. A party also ends it (at the latest when it queues an
  entry or fills from Flow); the party's own `flowFill` rule decides from
  then on, and the source does not come back when the party ends. Editing
  the queue (`add`, `remove`, `move`, `jump`) keeps it, and added rows stay
  where they were put: batches go to the end.
- `repeat: all` has no effect while the source is endless (the queue never
  reaches its end, so it never wraps). `repeat: one` repeats the track as
  usual. With `shuffle` the new tracks join the part of the cycle not yet
  played.
- Above 600 rows the oldest already-played rows are removed, down to 400.
  `index` shifts accordingly and `version` is bumped; `prev` cannot go back
  past the removed rows.
- A failed fetch is retried after 5 s, doubling up to 2 min, for as long as
  the queue is still low. Nothing is fetched while logged out or while
  playback is on a Connect device. If the queue does run out during a long
  outage, playback stops; once a batch arrives, `next` continues.
- The source lives in memory with the queue: neither survives a restart.

A player that keeps its own queue (audio in the browser) continues Flow
with `GET /api/flow`: every call asks Deezer for a new batch and does not
read or change the engine queue or its source. Drop the ids it already has.
`GET /api/mix/track/{id}` and `/api/mix/artist/{id}` are read-only too.

| Method | Path | Body | Notes |
| --- | --- | --- | --- |
| GET | `/api/queue` | | |
| PUT | `/api/queue` | `{"tracks":[Track],"index":N}` | Replace without touching playback. `tracks` must be an array (missing, `null` or an object is `400`; use `DELETE` to clear) and `index` must be inside it (`0` for an empty array); it is never clamped |
| DELETE | `/api/queue` | | Clear; the audible row, if any, is kept |
| POST | `/api/queue/add` | `{"trackId"}` or `{"tracks": Track or [Track]}`, plus `"next":bool` | Append, or insert after the playing row |
| POST | `/api/queue/remove` | `{"index"}` | `400` for the playing row |
| POST | `/api/queue/move` | `{"from","to"}` | Reorder; the cursor follows |
| POST | `/api/queue/jump` | `{"index"}` | Play that row |
| POST | `/api/queue/more` | | Ask the endless source for its next batch now; answers `QueueMore`, not the bare queue |

**`POST /api/queue/more`** is for a queue view scrolled near its end. It runs
the engine's own refill once, without waiting for the queue to be low, and
answers when that is done (the request lasts as long as the fetch):

```jsonc
QueueMore {
  "added": 12,          // tracks appended
  "reason": "",         // why nothing was added; "" when added > 0
  "retryAfterMs": 2000, // the engine does not fetch again before this; 0 when no wait is set
  "queue": Queue        // the fresh queue body
}
```

| `reason` | Meaning | What a client does |
| --- | --- | --- |
| `not_endless` | The queue has no endless source, or a party owns the queue (which ends the source) | Stop asking |
| `unavailable` | Playback is on a Connect device | Stop asking |
| `full` | 300 or more tracks are already waiting | Stop until the queue or its cursor changes |
| `wait` | Less than 2 s since the last fetch, or the engine is backing off after a failure or an empty batch | Ask again after `retryAfterMs`, or when the queue changes |
| `nothing_new` | The source answered, with nothing that is not already queued | Stop until the queue or its cursor changes |
| `failed` | The fetch failed (logged by the engine, redacted) | The same |
| `changed` | The queue was replaced while the batch was being fetched | Read `queue` and decide again |

All of these are `200`: asking when there is nothing more is not an error.
Logged out is `401` as everywhere. The request shares everything with the
automatic refill: one fetch at a time, the same skipping of known tracks, the
same 2 s gap and back-off (a request that fails or brings nothing new counts
towards it), the same trim above 600 rows. It never changes what is playing.
A `control` token may call it; a party guest may not (no queue route is on
the guest allowlist).

### Audio and settings

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/audio/devices` | | `{"devices":[{"id","name","isDefault"}],"current":"id"}` (`""` = system default) |
| GET | `/api/settings` | | `Settings`; without `downloadDir` and `audioDevice` for an integration token |
| PATCH | `/api/settings` | any subset of `Settings` | `Settings`. Needs a session (`401` otherwise). All or nothing, see below |
| GET | `/api/eq` | | `{"enabled","mono","preampDb","gainsDb":[10],"preset","bands":[10],"presets":[...]}` |
| PATCH | `/api/eq` | any of `enabled`, `mono`, `preampDb`, `gainsDb` (10 numbers), `preset`, `band:{"index","gainDb"}` | the EQ state |

```jsonc
Settings {
  "quality": 0,        // 0 = MP3 128, 1 = MP3 320, 2 = FLAC; applies from the next track
  "replayGain": false,
  "gapless": true,
  "crossfadeMs": 0,       // 0..12000
  "adsDisabled": false,   // free accounts: stop play reporting/ads (persisted)
  "mediaCacheMb": 0,      // 0..1048576; on-disk stream cache budget (persisted; applies at next launch)
  "downloadDir": "…",     // absolute path, stored cleaned; "" resets to the default (persisted)
  "audioDevice": ""       // an id from /api/audio/devices; "" = system default
}
```

`PATCH /api/settings` validates the whole patch before applying any of it:
`quality` 0..2, `crossfadeMs` 0..12000, `mediaCacheMb` 0..1048576,
`downloadDir` an absolute path (relative paths are rejected; the path is
cleaned before it is stored) and `audioDevice` an id the device list knows.
Any invalid field is a `400` and nothing is changed. If a step fails while
applying (a config file cannot be written, the device cannot be opened) the
steps already done are undone, so a patch is applied completely or not at
all. It is refused with `401` while logged out, whatever fields it carries.

The audio device list, EQ and the player-level settings exist only once the
player has been created, which happens on the first login attempt; before
that they answer `401`.

### Misc

| Method | Path | Response |
| --- | --- | --- |
| GET | `/api/version` | `{"version":"x.y.z"}` |
| GET | `/api/update` | `{"current","latest","hasUpdate","url","notes"}` |

### Session

| Method | Path | Who | Body | Response |
| --- | --- | --- | --- | --- |
| POST | `/api/pair` | public | `{"code":"123456","name":"Juli's phone"}` (`name` optional) | `{"token","role":"host","expiresAt","label"}` |
| GET | `/api/session` | host, guest, token | | `{"role","local"}`, plus `nick`, `partyId` for a guest and `tokenId`, `label`, `scopes`, `instanceId` for a token |
| DELETE | `/api/session` | host, guest | | ends the caller's own session (a guest leaves the party); `400` for the desktop UI, which has none |
| POST | `/api/sse-ticket` | host, guest, token (`control`) | | `{"ticket","expiresAt"}`: single use, 30 s, for `GET /api/events?ticket=` or `GET /api/party/events?ticket=` |

### Remote control (host)

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/remote` | | `RemoteInfo` |
| POST | `/api/remote/lan` | `{"enabled":true,"addr":"192.168.1.20","keep":true}` (`addr`, `keep` optional) | `RemoteInfo`; `403 local_only` when a paired device sends `keep` |
| POST | `/api/remote/pairing` | | `RemoteInfo` with a fresh 6-digit code (5 min, single use) |
| DELETE | `/api/remote/pairing` | | `RemoteInfo` |
| GET | `/api/remote/sessions` | | `{"sessions":[{"id","role","label","nick","partyId","createdAt","expiresAt","lastSeen","remoteIp","current"}]}` |
| DELETE | `/api/remote/sessions/{id}` | | `{"ok":true}`, `404` if unknown |
| DELETE | `/api/remote/sessions` | | `{"revoked":n}` (every paired device) |

```jsonc
RemoteInfo {
  "lan":     {"enabled",
              "addr": "192.168.1.20:7655",   // what the listener is bound to, ip:port ("" when off)
              "host": "192.168.1.20",        // the advertised address, a bare IP ("" when off)
              "port": 7655,                  // 0 when off
              "url":  "http://192.168.1.20:7655",   // http://host:port
              "candidates": ["192.168.1.20", ...],  // bare IPs
              "keep", "keepAddr": "192.168.1.20",   // bare IP remembered with keep ("" when keep is off)
              "restore", "error"},           // both absent unless there is something to say
  "pairing": {"active", "code", "expiresAt", "url", "qr"},
  "devices": 1,           // paired host sessions
  "tokens": 0             // integration tokens
}
```

**Keep LAN access on.** `lan.keep` is a persisted setting, off by default.
While it is on, LAN access is turned on again when the app starts. It exists
because an integration token is durable and LAN access otherwise is not: an
integration would lose the player at every restart. Only the desktop UI can
set it (`"enabled":true,"keep":true`; `"keep":false` clears it and leaves LAN
access on). Turning LAN access off, by any host, clears it: what was turned
off stays off. The port is the one the app listens on (`--port`, or
`--lan-addr IP:PORT`); if that port is taken at startup the desktop app picks
a free one and the LAN URL changes with it.

What is remembered with `keep` is the address LAN access is on at that moment
(`lan.keepAddr`, the same value as `lan.host`), whether the request named an
`addr` or not; it is never empty. The desktop UI moving the listener to
another `addr` while `keep` is on moves the remembered address too; a paired
device moving it does not. At startup LAN access comes back **only on that
address**:

- the machine has it (it is one of `lan.candidates`, or the one `--lan-addr`
  pins): LAN access is on before the app accepts requests, on that address
  even when another adapter is now the default;
- the machine does not have it (a laptop started on another network, a cafe
  or hotel Wi-Fi): nothing listens. The attempt is repeated for a few minutes
  in case the network is only late (`"restore":"pending"`), then given up
  (`"restore":"address_missing"`). No other address is ever used in its place;
- nothing was remembered (a `web-remote.json` written before this rule):
  `"restore":"address_unknown"`, nothing listens;
- the address is there but cannot be listened on: `"restore":"failed"`.

In each of these `lan.enabled` is `false`, `lan.keep` stays `true` and
`lan.error` holds a sentence for the owner; turning LAN access on again
(with `keep`) settles it. The rule compares addresses, nothing more: two
networks that hand this machine the very same private address cannot be told
apart, so on such a network LAN access does come back. Do not keep LAN access
on with a machine that joins networks you do not trust.

A session's `label` names a paired device. It is the `name` sent with
`POST /api/pair`, or else read off the `User-Agent` (`"Chrome on Android"`,
`"Unknown device"`); either way whitespace is collapsed, control and format
characters are dropped and it is cut to 40 characters. It is text chosen by
the device: escape it like any user input. Guests have `label: ""` and a
`nick`. `lastSeen` is the time of the session's latest authenticated request
(RFC 3339).

`addr` in the request is optional and must be one of `lan.candidates` (this
machine's IPv4 addresses, the default first); use it when the default points
at the wrong network. The request `addr`, the candidates, `lan.host` and
`lan.keepAddr` are bare IPs; `lan.addr` in the response is the bound socket,
`ip:port`, and is not something to send back (with `--lan-addr 0.0.0.0` it is
`0.0.0.0:port`; read `lan.host` and `lan.port` instead of parsing `lan.url`). Turning LAN access off closes the LAN listener and its connections,
cancels pairing, signs out every paired device and invalidates every signed
stream URL; guests keep their sessions but cannot reach the server until it is
back on. `DELETE /api/remote/sessions` (every paired device) invalidates every
signed stream URL as well, those signed by tokens and by the desktop UI
included: mint new ones. `pairing.url` is
`<lan.url>/remote#code=<code>` and `pairing.qr` the same URL as a PNG data
URL; both are empty while LAN access is off. The code is in the fragment, so
it never reaches a server log or a `Referer`.

### Integration tokens

A long-lived credential for a program acting for the owner, such as a Home
Assistant integration. Managed by the desktop UI only (the implicit local
host): a paired device gets `403 local_only`, a token `403 forbidden_scope`.

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/remote/tokens` | | `{"tokens":[Token]}` |
| POST | `/api/remote/tokens` | `{"label":"Home Assistant","scopes":["control","stream"]}` (both optional) | `Token` plus `"token":"odt_..."`; `400` unknown scope, `409 too_many_tokens` (16) |
| DELETE | `/api/remote/tokens/{id}` | | `{"ok":true}`; `404 no_such_token` |

```jsonc
Token {"id":"9f2c41d07ab35e18","label":"Home Assistant","scopes":["control","stream"],
       "createdAt":"2026-12-02T10:00:00Z","lastSeen":null}   // lastSeen: RFC 3339 once used
```

- **The secret** is `odt_` followed by 43 base64url characters (256 random
  bits). It is in the answer to `POST` and nowhere else, ever: the file keeps
  its SHA-256. `label` is cleaned like a device label (40 characters).
  `scopes` defaults to `["control"]`.
- **Sending it.** `X-OpenDeezer-Session: odt_...` (or
  `Authorization: Bearer odt_...`), over the LAN or loopback. No
  `X-OpenDeezer-Client` header is needed. An unknown or revoked token is
  `401 {"error":"invalid_token"}`; a route outside its scopes is
  `403 {"error":"forbidden_scope"}`. A Deezer account that is signed out still
  answers `401 {"error":"not logged in"}` on engine routes: tell the two apart
  by the string.
- **Introspection.** `GET /api/session` with a token answers
  `{"role":"integration","local":false,"tokenId","label","scopes","instanceId"}`.
  `instanceId` (32 hex characters) is drawn once per installation and stored
  with the tokens: a stable id for the integration to key on.
- **Event stream.** A client that can send headers opens `GET /api/events`
  with the token directly. Otherwise `POST /api/sse-ticket` gives a ticket
  (`odtk_...`, single use, 30 s) for `/api/events?ticket=`.
- **Revocation** takes effect at once: the token's open event streams and
  audio streams are closed, its tickets and the stream URLs it signed stop
  working.
- **Storage.** `<config dir>/opendeezer/web-remote.json`, written atomically
  (temp file in the same directory, renamed) with mode 0600 in a 0700
  directory. On Windows the mode bits mean nothing and the file is protected
  by the ACL of the user's `%APPDATA%`. `lastSeen` is written at most every
  5 minutes and at shutdown.

| Scope | Reaches |
| --- | --- |
| `control` | `GET /api/session`, `POST /api/sse-ticket`, `GET /api/events`, `GET /api/state`, `/api/player`, `/api/queue`, `/api/now-playing`, `/api/auth/status`, `/api/settings`, `/api/version`; every `POST /api/player/*` and `DELETE /api/player/sleep`; `PUT`/`DELETE /api/queue`, `POST /api/queue/add`, `remove`, `move`, `jump`, `more`; `GET /api/search`, `/api/search/podcasts`, `/api/home`, `/api/flow`, `/api/charts`, `/api/album/{id}`, `/api/playlist/{id}`, `/api/artist/{id}`, `/api/artist/{id}/top`, `/api/mix/track/{id}`, `/api/mix/artist/{id}`, `/api/podcast/{id}`, `/api/podcast/{id}/episodes`, `/api/lyrics/{id}`, `/api/track/{id}`, `/api/album/{id}/header`, `/api/playlist/{id}/header`; `GET /api/library/tracks`, `/api/library/track-ids`, `/api/library/playlists`, `/api/library/podcasts`; `GET /api/podcasts/popular`, `/api/podcasts/latest`, `/api/podcasts/progress` |
| `stream` | `GET /api/session`, `GET /api/now-playing`, `GET`/`HEAD /api/stream/{trackId}`, `POST /api/stream-url`, `GET /api/track/{id}` |
| neither, ever | `POST /api/auth/login`, `logout`, the sign-in window; `PATCH /api/settings`, `/api/eq`, `/api/audio/devices`; library writes (likes, playlists); history; downloads; `/api/update`; everything under `/api/remote` and `/api/party`; `DELETE /api/session`; `POST /api/pair` |

The lists are an allowlist: a route that is not named is closed to tokens,
including any route added later.

### Audio stream

| Method | Path | Who | Body | Response |
| --- | --- | --- | --- | --- |
| GET, HEAD | `/api/stream/{trackId}?q=` | host, `stream` token, signed URL | | the audio file |
| POST | `/api/stream-url` | host, `stream` token | `{"trackId":"3135556","q":"flac"}` (`q` optional) | `StreamURL` |
| GET | `/api/now-playing` | host, `control` or `stream` token | | `NowPlaying` |

`GET /api/stream/{trackId}` serves the track as the file Deezer delivers it,
decrypted and otherwise untouched (no transcoding), so any player that plays
an MP3 or FLAC URL can play it.

- **Quality.** `q` is `0`, `1`, `2` or `mp3_128`, `mp3_320`, `flac`; without
  it, the player's current `quality` setting. The account's entitlement caps
  it exactly as it caps playback, so the file can be a lower format than asked
  for: read `X-OpenDeezer-Format` (`MP3_128`, `MP3_320`, `FLAC`, ...) and
  `Content-Type` (`audio/mpeg` or `audio/flac`). An account that only gets
  Deezer's 30-second preview is served that, with `X-OpenDeezer-Preview: 1`.
- **Headers.** `Content-Length`, `Accept-Ranges: bytes`,
  `Cache-Control: no-store`. A single byte range (`bytes=a-b`, `bytes=a-`,
  `bytes=-n`) is answered `206` with `Content-Range`; a range outside the file
  `416` with `Content-Range: bytes */<size>`; a malformed header, several
  ranges or an `If-Range` (there is no validator to compare) get the whole
  file with `200`. If the CDN does not declare a size the answer is `200`
  without `Content-Length` and with `Accept-Ranges: none`.
- **Errors.** `400` invalid id or `q`; `401 "not logged in"` without a Deezer
  session; `429 {"error":"rate_limited"}` with `Retry-After` when the caller's
  lookup budget is spent (below); `502 {"error":"stream_unavailable"}` when
  the track cannot be resolved (detail in the server log, redacted; the same
  answer is repeated for 15 s without asking Deezer again); `503
  {"error":"too_many_streams"}` with `Retry-After` over the limits below.
- **Limits.** 8 transfers at once in total and 4 per credential (a token
  together with the URLs it signed, a paired device with the URLs it signed,
  the desktop UI; the URLs the desktop UI signed share one allowance). `HEAD`
  takes no slot. A transfer ends when the client disconnects, when it stops
  reading for 60 s, when the token or session behind it (or behind its signed
  URL) is revoked, and when the app closes.
- **Resolving is rationed.** Finding a track's file is calls to Deezer on the
  owner's account, so: a track that is not resolved yet costs the caller one
  unit of its lookup budget, on `GET` and on `HEAD` (10, refilled at one every
  2 s, per token with its URLs or per paired device; the desktop UI is not
  limited; `429` when spent), while a resolved one is free, which covers the
  probe and the range requests a player makes for one track. Behind that, the
  engine resolves a given track and quality once however many requests wait
  for it, runs 2 resolves at a time with 8 more queued (`503
  too_many_streams` beyond), and stops waiting as soon as the request is over
  (client gone, credential revoked): a resolve nobody waits for is dropped
  before it starts.
- **Memory and disk.** Bytes go from Deezer's CDN through the decryptor to the
  client in 64 KiB pieces; a range starts at the CDN with a range request, so
  nothing before it is downloaded. Nothing is written to disk and the media
  cache is neither read nor filled. The resolved stream and its size are kept
  in memory for 10 minutes so the several requests a player makes for one
  track do not each call Deezer.
- **No side effects.** The player, the queue and the `quality` setting are not
  touched, and a track fetched this way is not reported to Deezer as a listen
  and does not enter the local history.

```jsonc
StreamURL {
  "url": "http://192.168.1.20:7655/api/stream/3135556?exp=1796241600&q=2&sig=...&t=9f2c41d07ab35e18",
  "path": "/api/stream/3135556?exp=1796241600&q=2&sig=...&t=9f2c41d07ab35e18",
  "expiresAt": "2026-12-02T16:00:00Z",   // RFC 3339, 6 h from now
  "trackId": "3135556",
  "format": "FLAC",                      // MP3_128 | MP3_320 | FLAC
  "mime": "audio/flac",                  // audio/mpeg | audio/flac
  "formatSource": "requested"            // or "resolved"
}
NowPlaying {
  "state": "stopped|loading|playing|paused|error", "positionMs": 0, "durationMs": 0,
  "track": {"id","title","artist","album","coverUrl","durationMs"}   // or null
}
```

**Signed stream URLs.** A cast device, a DLNA renderer or a Sonos fetches the
URL itself and cannot send a header, so `POST /api/stream-url` signs one. The
signature (HMAC-SHA256) covers the track, `q`, the expiry and who asked: the
id of the token (`t=`) or of the paired device's session (`s=`); a URL signed
by the desktop UI carries neither. It is valid for `GET` and `HEAD` on that
track only; changing any of those values, or using it on another route, is
refused (`401 {"error":"invalid_signature"}` on the stream route). Treat the
query string as opaque and pass it on whole. Signing calls nobody, and it is
refused with `401 {"error":"not logged in"}` while the app is signed out of
Deezer, since such a URL could not play.

- **The host is not signed.** The signature does not cover the scheme, the
  host or the port. `url` is absolute, on the LAN address when LAN access is
  on and otherwise on the `Host` the request was sent to; `path` is the same
  without scheme and host. A client may put `path` behind any origin that
  reaches this server (another address of the machine, a name), and rewriting
  the origin of `url` is allowed. The path and the query must stay as they
  are.
- **Format.** `format` and `mime` say what the URL will serve. With
  `"formatSource":"resolved"` the engine has already resolved this track at
  this quality and the values are exact. With `"requested"` they are the
  quality that was asked for (the `quality` setting when `q` is absent): the
  account's entitlement can still lower it (FLAC asked, MP3 served), so a
  client that must be sure reads `Content-Type` and `X-OpenDeezer-Format` of a
  `HEAD` on the URL. No call to Deezer is made to answer this route.
- The lifetime is 6 hours and cannot be chosen. Expiry is checked on every
  request: a transfer that is running finishes, a new range request after the
  expiry is refused. Mint one per play.
- The signing key is drawn when the app starts and never stored: every signed
  URL dies with a restart. A URL signed by a token also dies when that token
  is revoked, and one signed by a paired device when that device's session
  ends (revoked, signed out, expired); a transfer in progress is cut too. The
  key is replaced, which ends every signed URL whoever signed it, when all
  paired devices are signed out (`DELETE /api/remote/sessions`) and when LAN
  access is turned off. A URL signed by the desktop UI itself ends by expiry,
  by one of those two actions or by a restart.
- **Leak trade-off.** The URL is the credential. It crosses the LAN in clear,
  and it ends up in the logs and history of whatever plays it (the cast
  device, Home Assistant). Whoever reads it can download that one track at
  that quality until it expires, from any device that reaches the LAN
  listener. It gives nothing else: no other track, no control, no way to sign
  more. That is the price of feeding devices that cannot authenticate; a
  client that can send a header should use its token on `/api/stream`
  directly.
- A browser on another site may play a signed URL in a media element (the
  cross-site rule of the security model is lifted for this one route, which
  needs the signature); a script on another origin still cannot read it,
  since no CORS headers are sent.

#### Playing in the browser (the web UI's "This phone" output)

The web UI can play the music itself instead of driving the computer's
player: the output switch on the now-playing screen ("Computer" / "This
phone", or "This browser" when the page is not a paired device). It adds no
route; it is a client of the ones above, and works like this:

- **Audio.** Two `<audio>` elements: the playing one and the next track,
  loaded about 20 s before the end. For each track the page asks
  `POST /api/stream-url` (no `q`: the `quality` setting), puts the answer's
  `path` behind its own origin, probes it with `HEAD`, and only then hands it
  to the element. The probe is what tells failures apart, which a media
  element cannot: `401` (signed again once; if signing itself answers
  `401 "not logged in"` playback stops and says so), `429`/`503` (waits for
  `Retry-After`, three times at most), `502` (the track is skipped; three in
  a row stop playback, so a dead queue does not spend the lookup budget).
  A stream that breaks mid-track (network, an expired URL, a restart of the
  app, which voids every signature) is signed again and resumed at the same
  position, twice without progress at most.
- **Cost.** One unit of the device's lookup budget per track that was not
  resolved yet, spent by the probe; the element's own requests are then free.
  Two transfers at most at a time, of the 4 a paired device may hold.
- **Queue.** A copy. Switching to the browser takes the engine's queue,
  position, shuffle and repeat as they are and pauses the computer; from then
  on queue actions in that browser act on its copy, and the two players are
  not kept in sync. Albums, playlists, artists, mixes and Flow started there
  are loaded with the read-only list routes (`GET /api/album/{id}`,
  `/api/playlist/{id}`, `/api/artist/{id}/top`, `/api/mix/...`,
  `/api/flow`), never with `POST /api/player/play`; Flow asks `/api/flow`
  again when its queue runs out. Switching back shows the computer's player
  as it was left; nothing is sent back to it.
- **Not reported to Deezer.** As for every fetch of `/api/stream`: tracks
  played in the browser are not reported as listens and do not enter the
  local history, so they count for neither Deezer's recommendations nor the
  stats here.
- **Limits.** Tracks only (a podcast episode stays on the computer). The file
  as Deezer delivers it: no ReplayGain, equaliser, crossfade or sleep timer
  (those belong to the computer's player), and the gap between two tracks is
  short but not guaranteed to be zero. The choice of output, and the
  browser's queue and position, are kept in that browser's `localStorage`;
  a signed URL never is. No service worker, nothing cached.
- **Phones.** Sound starts only from a tap: the switch, a play button, a
  track. After a reload the page comes back paused. With the screen off the
  browser decides: the page sets Media Session metadata, position and
  handlers (play, pause, previous, next, seek) for the lock screen, and has
  the next track loaded before the playing one ends, but a mobile browser
  may still suspend a page in the background. On iOS the page cannot set the
  volume (the hardware keys do) and nothing is loaded ahead.
- **Network.** The page and the audio are the same plain-HTTP origin on the
  LAN, so there is no mixed content; it is the trust model of "Plain HTTP on
  the LAN" above, with the music itself crossing the Wi-Fi unencrypted. Away
  from that network there is nothing to connect to.

### Party

Host routes:

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/party` | | `PartyInfo` |
| POST | `/api/party` | `{"name","rules":{...}}` (both optional) | `PartyInfo`; `409 party_exists` |
| DELETE | `/api/party` | | `PartyInfo` (inactive); guests are signed out |
| GET | `/api/party/rules` | | `Rules` |
| PATCH | `/api/party/rules` | partial `Rules` | `Rules` |
| POST | `/api/party/guests/{id}/kick` | | `Snapshot` |
| POST | `/api/party/guests/{id}/ban` | | `Snapshot`; the address cannot join again |
| DELETE | `/api/party/bans/{id}` | | `PartyInfo`; `404 no_such_ban`. `id` is `banned[].id` |
| DELETE | `/api/party/entries/{id}` | | `Snapshot` |
| POST | `/api/party/entries/{id}/move` | `{"index":0}` | `Snapshot` |
| POST | `/api/party/entries/{id}/promote` | | `Snapshot` |

Public:

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| POST | `/api/party/join` | `{"code","nick"}` | `{"token","role":"guest","nick","partyId","expiresAt","party":Snapshot}` |

Guest routes (the host may call them too and acts as `host`):

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/party/snapshot` | | `Snapshot` as seen by the caller |
| GET | `/api/party/events` | | event stream, see below |
| GET | `/api/party/search?q=` | | `{"tracks":[PartyTrack]}` (50 at most) |
| POST | `/api/party/proposals` | `{"trackId"}` | `{"entryId","party":Snapshot}` |
| DELETE | `/api/party/proposals/{id}` | | `Snapshot`; own entries only, not the pinned one |
| POST | `/api/party/entries/{id}/vote` | `{"value":1}` (-1, 0 or 1) | `Snapshot` |
| POST | `/api/party/skip` | | `{"enabled","votes","needed","present","passed"}` |

```jsonc
PartyInfo  {"active", "party": Snapshot|null, "join": {"code","url","qr"}|null, "lan": {...},
            "banned": [{"id":"b04bff9a75493b6ce","address":"192.168.1.66","nick":"Eve"}]}
PartyTrack {"id","title","artist","album","coverUrl","durationSec"}
Rules      {"takeTurns","votes","voteSkip","voteSkipThreshold","voteSkipMinVotes","flowFill",
            "maxPendingPerGuest","noDuplicateInPool","noRepeatWithin","keepProposalsOnLeave"}
Snapshot   {"partyId","name","createdAt","version","ended","rules",
            "nowPlaying": {"entryId","playId","track","proposerId","proposerNick","fromFlow","startedAt"}|null,
            "entries": [{"id","position","track","proposerId","proposerNick","score","upvotes","downvotes",
                         "createdAt","pinned","yours","yourVote"}],
            "guests":  [{"id","nick","present","pending","you"}],
            "skip":    {"enabled","votes","needed","present","passed"},
            "needsFlow", "you": {"id","nick","isHost","pending","maxPending","canPropose","skipVoted"},
            "failed":  [{"entryId","track","proposerId","proposerNick","at"}]}
```

- `join.url` is `<lan.url>/join#code=<code>`; it and `join.qr` are empty while
  LAN access is off. Creating a party does not turn LAN access on.
- A proposal names a track id only: a positive decimal catalogue id (no
  negative upload ids, no letters), else `400`. Its metadata comes from the
  server (a guest search it ran, or the engine), never from the guest, and is
  bounded (200 characters per field).
- `failed` lists the latest entries (20 at most, newest last) that were
  dropped because their track could not be played.
- Skip votes: a guest alone in the party cannot skip
  (`403 {"error":"not_allowed","reason":"not_enough_guests"}`) unless the host
  set `voteSkipMinVotes` to `1` explicitly. After a skip passed, skip votes are
  refused for 30 s (`429 {"error":"skip_cooldown"}` with `Retry-After`).
- Party errors are `{"error":kind,"reason":detail}`: `limit_reached` and
  `duplicate` are `409`, `not_found` `404`, `not_allowed` `403`, `ended` `410`,
  `invalid` `400`. Join errors: `401 invalid_code`, `403 banned`,
  `400 invalid_nick`, `409 too_many_sessions`, `429`.
- `guests[].id` is the public id the kick and ban routes take.
- `banned` is for hosts only; guests never see it. `banned[].id` is an opaque
  per-party id (the address is never put in a URL), `address` the banned IPv4
  address or IPv6 prefix, `nick` the guest the ban was issued against. Lifting
  a ban lets the address join again; it restores no session. A guest on a
  loopback address cannot be banned, only kicked.
- `move`: `index` is the 0-based position the entry should end up at in
  `entries` as the snapshot lists them (`entries[i].position`), counted with
  the pinned entry included. A pinned entry is always at position 0, cannot
  be moved (`403 not_allowed`) and nothing can be placed above it, so with a
  pinned entry `0` is treated as `1`; a value past the end means last. The
  moved entry and everything above it then keep their order whatever votes
  and turns do; entries below stay automatic.
- A guest is `present` while it has a party event stream open; only present
  guests count for the skip vote.

**Party event stream** (`GET /api/party/events?ticket=...`): `event: party`
with the caller's `Snapshot` on connect and after every change; `event: end`
with `{"reason": ...}` when it is over for the caller, after which the stream
closes and must not be reopened:

| `reason` | Meaning |
| --- | --- |
| `ended` | The host ended the party (`DELETE /api/party`) or the server stopped. Preceded by a last `party` event with `"ended":true`. |
| `kicked` | The host removed the guest. Joining again with the code is allowed. |
| `banned` | The host banned the guest's address. Joining again answers `403 banned`. |
| `left` | The guest signed out (`DELETE /api/session`), in this tab or another. |
| `revoked` | The host revoked the session from the device list. |
| `replaced` | A newer join from the same address took this session's place (two sessions per address). |
| `expired` | The session reached its lifetime (24 h for guests, 12 h for paired devices). |

Ending a party delivers the last snapshot and `ended` to every open stream
before the guest sessions are dropped. A stream that closes
without `end` (network, or the server dropping the oldest of too many streams
of one viewer: 4 per guest, 64 for hosts) should be reopened with a new
ticket. Keepalive and the `501` fallback are those of `/api/events`; poll
`GET /api/party/snapshot` instead.

**Playback during a party.** The party's next entry is pinned and inserted as
the row right after the playing one in the engine queue (shuffle and
repeat-one are turned off), so preload and gapless work as for any queue row.
When it starts it leaves the pool and the next entry is queued. The host's own
queue keeps playing whenever the pool is empty; with `flowFill` and nothing
left to play, a batch of Flow tracks is appended (tracks already in the queue
are skipped). A party ends the queue's own endless source (see Queue). A proposal arriving while
nothing plays starts playback. A passed skip vote is `player/next`. An entry
whose track cannot be played is dropped, listed in `failed`, and playback
moves on; after three such failures in a row the pool is kept as it is until
a track plays again (the engine is the problem then, not the tracks). Ending
the party stops all of this and leaves the queue as it is.

## Static files

With `--web-dir`, every `GET`/`HEAD` outside `/api` is served from the bundle:
a regular file if the path names one, `index.html` for any other path without
a file extension (client-side routes such as `/remote` and `/join`), `404`
otherwise. Directories are never listed, and paths with `..`, empty segments,
backslashes or encoded separators are `400`. Never served (`404`), compared
case-insensitively: anything under `api`, dot files, and names with a segment
that contains `~` or `:` or ends in a dot or a space (Windows short names,
alternate data streams, and spellings NTFS maps onto another name). Every
response forbids framing.
`index.html` is sent with `Cache-Control: no-cache`, `assets/*` with
`public, max-age=31536000, immutable`, other files with `max-age=300`.

## Events: `GET /api/events`

`text/event-stream`, for hosts and integration tokens with the `control`
scope. Every client first gets a ticket
(`POST /api/sse-ticket`) and opens `/api/events?ticket=...`; without one the
desktop UI gets `403 client_header_required` and a LAN client `401`. A client
that can set headers (not a browser's `EventSource`) may send its client
header or session token instead. The stream closes when the device's session
ends. At most 64 streams are open at once, of which remote callers (paired
devices and tokens) may hold 48 together and 4 each, per token or session, so
that no credential can take the streams the desktop UI needs; one more is
answered `503 {"error":"too many event streams"}` with `Retry-After`. On connect the
server sends one `auth`, one `queue` and one `state` event, then only what
changed:

| Event | Data | Sent when |
| --- | --- | --- |
| `auth` | `AuthStatus` | login, logout, login in flight |
| `queue` | the queue body | its `version` or `index` changed |
| `state` | `PlayerState` | anything in it changed |

Engine changes (track change, play/pause, seek, volume, queue edits, end of
track) are pushed immediately; a 1 s tick also refreshes `positionMs` during
playback, so expect about one `state` event per second while playing. A
`: keepalive` comment is sent every 20 s.

The stream needs a transport that can flush. When the handler is mounted in
a host whose response writer cannot (an asset server that buffers whole
responses), the request is answered immediately with
`501 {"error":"event streaming is not supported by this host; poll GET /api/state instead"}`
rather than with a stream that never delivers anything. The standalone
`--serve` listener always supports streaming.

## Polling: `GET /api/state`

The same data as the event stream, in one document, for clients that cannot
use SSE:

```jsonc
{ "auth": AuthStatus, "queue": {"version","index","tracks","source"}, "state": PlayerState }
```

The response carries an `ETag` (a hash of the body). Send it back in
`If-None-Match`: the answer is `304` with no body when nothing changed, and
`200` with the new document and a new `ETag` otherwise. `positionMs` advances
during playback, so every poll returns `200` while a track is playing; when
paused or stopped, polls are `304` until something changes. A 1 s interval
matches the event stream's own tick. To avoid re-rendering the queue on every
poll, compare `queue.version` and `queue.index` with the previous ones.
`queue` here is the queue body, `source` included.

## Playback behaviour

Playback through this API runs on the engine queue, not on the `DZPlay` /
`DZPreload` calls the native GUIs make. In the `webapp` build the adapter
adds the two things those calls do:

- **Play reporting.** Every track the engine queue starts (a `play`, `next`,
  `prev`, a queue jump, the automatic advance at the end of a track, and a
  gapless/crossfade transition) is reported to Deezer once (`log.listen`), as
  the native GUIs do. Episodes are not reported. `adsDisabled` turns the
  report off (that is what the setting means). A failed report is not retried.
- **Gapless and crossfade.** While `gapless` is on or `crossfadeMs > 0`, the
  adapter preloads the queue's next track and re-arms it after every queue
  edit. It only does so when the next track is fixed: linear order, including
  the wrap of `repeat: all`. With `shuffle` on or `repeat: one` there is no
  preload, so those transitions have a short gap and no crossfade. Preloading
  starts downloading the next track as soon as the current one starts.

The library build (c-archive / c-shared) is unchanged: there these hooks
compile to nothing, and the native frontends keep reporting and preloading
themselves.

## Engine gaps

Things a UI may expect that the engine does not provide. None of these are
faked by the API.

- **Library:** liked tracks and the user's playlists only. No saved albums,
  followed artists, and no way to follow/save those. Followed podcasts are
  available (see Podcast library).
- **Album and playlist detail:** track lists only. The header routes
  (`/api/album/{id}/header`, `/api/playlist/{id}/header`) are derived from
  those lists and from the library, so there is no release date, label,
  description or fan count, and no title or owner for a playlist outside the
  account's library; use the object from the list or search result the user
  came from for those. Tracks carry no
  album id, track number or play count.
- **Home:** global charts plus the user's playlists. No personalised
  sections, recommendations, new releases or recently played.
- **Flow moods and genres:** only the default Flow. No moods, no genre or
  radio browsing; charts are global only.
- **Search:** one fixed page per kind; no pagination or type filter.
  Podcasts are a separate call.
- **Podcasts:** search, a show by id, episode lists, followed shows, the chart, latest
  episodes and progress (see Podcast library). No categories, and no
  recommendations other than the chart. Episodes play outside the queue; the
  engine does not resume at the saved position and does not write progress
  back to Deezer.
- **Play counts:** per-user play counts come only from the local history file
  on this machine (`/api/history/stats`), not from Deezer.
- **Discovery:** the web API is not advertised on the network (no
  mDNS/zeroconf service). An integration is given the address by hand;
  `instanceId` in `GET /api/session` tells
  installations apart.
- **Downloads:** blocking calls only. No job list, progress, cancel, or
  listing of what is already downloaded.
- **Settings persistence:** the engine persists EQ, `adsDisabled`,
  `mediaCacheMb` and `downloadDir`. Quality, volume, ReplayGain, gapless,
  crossfade, output device, shuffle and repeat reset when the process restarts
  (the native frontends persist those themselves).
- **Gapless and crossfade:** not under `shuffle` or `repeat: one` (see
  Playback behaviour).
- **Play reporting:** a listen is reported when a track starts, as the native
  GUIs do; there is no end-of-track or listened-duration report. Episodes are
  not reported. Listens always land in the local history.
- **Party mode and remote control:** available, see Party and Remote control
  above. Not exposed here: OpenDeezer Connect (casting to another OpenDeezer
  instance) and the older remote-control API in `internal/control`. During a
  party, playback routed to a Connect device is not driven by the party.
- **Resume after restart:** the queue and position are not restored.
- **Audio stream:** tracks only (no podcast episodes); the original file, no
  transcoding, no ReplayGain, EQ or crossfade; no listen reported; not served
  from the media cache, so it needs the network even for a track cached for
  offline playback.

Available and exposed: sleep timer, crossfade and gapless settings,
ReplayGain, 10-band EQ with presets and mono downmix, output device selection,
quality selection, synced lyrics, local history and stats, track/artist mixes.
