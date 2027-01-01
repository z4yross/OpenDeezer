# Web API

A local JSON + SSE HTTP API over the OpenDeezer engine, consumed by the web UI
(`gui/web`). The engine routes live in `internal/webapi`. `internal/webhost`
puts the session layer (`internal/websession`) in front of them and adds the
join link for phones, integration tokens, the audio stream and the static web
bundle. The engine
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
there is no flag to turn it on: the owner enables it at runtime, by switching
the join link on (`POST /api/remote/sync`) or, for integrations,
`POST /api/remote/lan`, which opens a second listener on the LAN address.
What the owner set up survives a restart. `<config dir>/opendeezer/web-remote.json`
holds the integration tokens (their SHA-256, never the token) and the "keep
LAN access on" setting (see Integration tokens). `<config dir>/opendeezer/web-join.json`
holds the join link and the joined devices while joining is on (see "Joining
from a phone"). These are the two ways LAN access comes back by itself after
a restart, and only on the address it was on before.

Tests: `go test ./internal/webapi ./internal/websession ./internal/webhost` (fake engine, no cgo) and `go test -tags webapp ./corelib`
(real engine, logged out).

## Security model

One layer, `websession.Middleware`, decides who the caller is for every `/api`
request, on both listeners:

| Caller | Becomes | May call |
| --- | --- | --- |
| Loopback socket, local `Host`, header `X-OpenDeezer-Client: 1` | implicit host | everything |
| Session token of a device that joined with the link | device | the device routes only (the music, see "Joined devices"), anything else is `403 forbidden_for_devices` |
| Integration token (`odt_...`) | integration | the routes of its scopes only, anything else is `403 forbidden_scope` |
| Signed stream URL | integration | `GET`/`HEAD /api/stream/{trackId}` of the one track it was signed for, while whoever signed it (token, device) still exists |
| No session | anonymous | `POST /api/sync/join` |

- **Client header.** The desktop UI must send `X-OpenDeezer-Client: 1` (any
  non-empty value) on every API call. A page on another site cannot add a
  custom header without a CORS preflight, which only the configured origins
  pass. Without the header a loopback request gets
  `403 {"error":"client_header_required"}`. There is no exception for the
  event streams: `EventSource` cannot send the header, so the desktop UI opens
  them with a ticket like every other client.
- **Session token.** A joined device sends its token in
  `X-OpenDeezer-Session` (or `Authorization: Bearer`). A token is returned
  once, by `POST /api/sync/join`; only its hash is kept.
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
  integration tokens, signed stream URLs and the join key cross the
  network in clear, and so does the audio. Anyone who can capture traffic on
  the network can replay an integration token until it is revoked. Turn LAN
  access on only on a network you trust (home Wi-Fi), never on a public or
  shared one.
- **Integration tokens are scoped, not hosts.** A token never expires and
  survives restarts, so it is scoped: `control` drives
  the player and reads the library, `stream` fetches audio, `library` only
  searches and reads the library (no player, no queue, no writes), and none can
  sign the Deezer account in or out, change the stored settings, start
  downloads, manage the join link or the devices, or mint, list or revoke tokens.
  A scope limits what the token grants. It is enforced for every caller
  that presents the token, and it is what stands between a LAN caller and
  the rest of the API. It does not contain a program running on the
  owner's own computer: there, any program that sends the client header
  over loopback is the desktop UI (first row of the table above), token or
  no token, so on the same machine a scope holds only for an app that
  sticks to its token.
  `control` is still real control of what the owner hears: it starts and
  stops playback, replaces the queue, and sets the volume, shuffle, repeat
  and the sleep timer (`POST /api/player/volume`, `shuffle`, `repeat`,
  `sleep`), and it switches the ambient lights (`PATCH /api/ambient`), which
  only decides whether the colours of the cover are published. What it cannot touch is `PATCH /api/settings` (quality, download
  folder, audio device, ...) and the equaliser. Only the desktop UI
  itself manages tokens. A token is useless from the network while LAN
  access is off; it does not turn LAN access on.
- **Who can fetch audio.** The desktop UI, a joined device, a token with the
  `stream` scope, and whoever holds a signed stream URL (for that one track,
  until it expires). Anonymous callers never. Audio served this way
  is the decrypted file: treat a `stream` token like the account's music.
- **The join link is the only lock on the door.** Whoever has seen the link
  (or its QR code) is let in at once: no code to type, no approval. What
  keeps the rest of the Wi-Fi out is the key in the link, 256 random bits.
  A joined device controls the music and nothing else: it cannot sign the
  Deezer account in or out, change settings, download to the computer,
  manage tokens, see or replace the link, or remove other devices (see
  "Joined devices"). The owner removes a device from the list, replaces the
  link (which signs every device out) or switches it off.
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
- **Rate limits.** Joined devices: 20 requests/s (burst 60) per session.
  Anonymous callers: 1 request/s (burst 10) per address. Integration
  tokens: 20 requests/s (burst 60) per token. A budget of 10 lookups that
  have to ask Deezer (a track not resolved yet on `/api/stream`, `HEAD`
  included; an uncached `/api/track/{id}` or header), refilled at one every
  2 s, per token or device. Wrong join keys lock the address out, and so do
  wrong integration tokens and tickets, and forged stream signatures,
  counted apart: 10 of a kind within 5 minutes lock the address (IPv6: its
  /64) out of further tries of that kind for 5 minutes. For tokens, tickets
  and signatures the lockout only refuses credentials that do not check out:
  a valid token, ticket or signed URL is accepted from a locked-out address,
  so bad requests from the integration's address cannot take the integration
  offline, and loopback is never locked out. For the join key the lockout
  refuses the address outright until it ends (the right key included).
  Joining itself is throttled too: 5 joins in a row per address, then one
  every 30 s. Limited requests get `429` with `Retry-After`. The desktop UI
  is never limited.
- **Bodies.** The remote and join routes accept 16 KiB at most (`413`). The engine
  routes accept 8 MiB from the host and 1 MiB from a joined device or an integration token (a
  `control` token reaches `PUT /api/queue` and `POST /api/player/play`, which
  take track lists): over that, `413 {"error":"body_too_large"}` when
  `Content-Length` says so, `400` when only reading the body does.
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
  `invalid_ticket`, `invalid_signature`, `invalid_key`), `403` guard, role,
  device allowlist (`forbidden_for_devices`) or token scope (`forbidden_scope`), `404` unknown route or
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
Track    {"id","name","durationMs","artists":[{"id","name"}],"artistLine","artistId","albumName","artworkUrl","explicit",
          "lane","noLearn",  // the varied-Flow lane a queued row came from, and whether it stays
                             // off the record; both omitted otherwise
          "kind"}            // "episode" for a podcast episode (a show's queue); omitted for a song
Album    {"id","name","artists":[{"id","name"}],"artworkUrl"}
Artist   {"id","name","artworkUrl","nbFans"}
Playlist {"id","name","owner","trackCount","artworkUrl"}
Podcast  {"id","name","description","artworkUrl","episodeCount",
          "unavailable",  // true for a show Deezer has disabled; omitted otherwise
          "nbFans"}       // Deezer followers when known (search); omitted otherwise; ranks search, never shown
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
| POST | `/api/auth/web-login` | | Opens the Deezer sign-in window. `WebLoginStatus`; `404 web_login_unavailable` when the server has no window, `403` for a joined device, `409 web_login_active` while one is open |
| DELETE | `/api/auth/web-login` | | Closes the window (no-op when none is open). `WebLoginStatus`; `404` and `403` as above |
| POST | `/api/auth/logout` | | `AuthStatus`. Stops playback, clears the queue, deletes `arl.txt` and the user's saved queue (see Session resume), forgets the Family profile (`profile.txt`), disconnects an OpenDeezer Connect device and closes the control server (remote control, MCP, phone remote; its pairing sessions are dropped). The next login restarts the control server on the same address. Discord presence clears within a second. |
| GET | `/api/auth/profiles` | | `{"profiles":[Profile...]}`: the Deezer Family profiles the session can switch between, `[]` for an account without profiles. Desktop UI only (`403` for a joined device); see below |
| POST | `/api/auth/profile` | `{"id":"<profile id>"}` | Switches the engine to that profile. `AuthStatus`, whose `account` is now the profile; `404` for an id `GET /api/auth/profiles` does not list, `400` for a malformed one, `{"error","kind"}` with `503` (`"network"`), `401` (`"expired"`) or `502` (`"other"`, Deezer refused) when the switch fails. Desktop UI only |

```jsonc
AuthStatus {
  "loggedIn": true,
  "loggingIn": false,          // a login (e.g. startup auto-login) is in flight
  "account": {"userId","name","offer","canHq","canHifi","premium","loggedIn","family"},  // or null
  "loginError": ""             // kind of the last failed login: "" | expired | network | other
}
```

`loginError` is only ever set while `loggedIn` is false. A failed login while
a session is active (a re-login with a bad ARL) leaves that session untouched:
the login call answers with its error and `kind`, and the status keeps
reporting `loggedIn: true` with an empty `loginError`. `other` covers a
failure before Deezer was contacted (the audio output could not be opened).

#### Deezer Family profiles

A Deezer Family plan has members that share the admin's login ("profiles":
on deezer.com they are picked from the avatar, without a password). The engine
can act as any of them.

```jsonc
Profile {
  "id": "123",          // the member's Deezer user id
  "name": "Ana",
  "picture": "https://e-cdns-images.dzcdn.net/images/user/<md5>/120x120-000000-80-0-0.jpg",  // "" when none
  "kid": false,         // a Deezer Kids profile
  "admin": true,        // the plan's owner
  "current": true       // the profile the engine is acting as (exactly one)
}
```

- **Whether there are any.** `account.family` in `AuthStatus` is `true` when
  the session can switch (the list has at least two entries). The list always
  includes the account's own user. Members with a login of their own are not
  listed: they sign in with their own account.
- **Switching** is an account change, like logging in as somebody else:
  playback stops, the queue and its endless source are dropped, an OpenDeezer
  Connect device is disconnected and the control server is rebuilt around the
  new user (its pairing sessions are dropped). `account` (`userId`, `name`)
  then describes the profile, and the library, Flow, favorites and podcasts are
  the profile's. The change arrives as an `auth` event. Switching to the
  profile that is already active does nothing. A failed switch leaves the
  session, the queue and playback as they were.
- **Persistence.** The choice is kept in `<config dir>/profile.txt` (the
  account's user id and the profile's, nothing else) and entered again at the
  next start. It is forgotten on logout, and ignored when the stored session
  belongs to another account or the member has left the plan: the engine then
  starts as the account's own user.
- **Credentials.** A profile has none. The engine keeps using the account's
  ARL and asks Deezer to bind its session to the member (`user.loginMulti`,
  what deezer.com's picker does), again after every token refresh. Nothing but
  the fields above leaves the engine.
- **Who.** Only the desktop UI itself (the implicit local host). A joined
  device is stopped by its allowlist and no token scope lists these routes.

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
  is `false` and `POST`/`DELETE` answer `404`. A joined phone never reaches these
  routes (`403 forbidden_for_devices`): it cannot open a window on the
  computer.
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
| GET | `/api/flow` | `{"tracks":[Track]}`, without what is on the [Not for me list](#not-for-me-list-blocklist) |
| GET | `/api/charts` | `{"tracks","albums","artists","playlists"}` (global) |
| GET | `/api/search?q=` | `{"tracks":[Track],"albums":[Album],"artists":[Artist],"playlists":[Playlist]}` |
| GET | `/api/search/podcasts?q=` | `{"podcasts":[Podcast],"episodes":[Episode]}`; each show carries `nbFans` (Deezer followers, 0 or absent when unknown), used to rank search, never shown. `episodes` are the episodes that match, in Deezer's order, each with `podcastId` and `podcastName`; they come from Deezer's `deezer.pageSearch` (the public API has no episode search). The two searches run side by side: one failing leaves its list empty, both failing is an error |
| GET | `/api/album/{id}` | `{"tracks":[Track]}` |
| GET | `/api/playlist/{id}` | `{"tracks":[Track]}` |
| GET | `/api/artist/{id}` | `{"artist":Artist,"top":[Track],"albums":[Album],"related":[Artist]}` |
| GET | `/api/artist/{id}/top` | `{"tracks":[Track]}` |
| GET | `/api/mix/track/{id}` | `{"tracks":[Track]}` (song radio; the seed is first). Filtered by the Not for me list, except the seed |
| GET | `/api/mix/artist/{id}` | `{"tracks":[Track]}` (artist radio). Filtered by the Not for me list |
| GET | `/api/podcast/{id}` | `{"podcast":Podcast,"available":bool,"replacement"?:Podcast}`, one show by id (`episodeCount` is 0 here); `available` is `false` for a show Deezer has disabled, and `replacement` is then the show that likely took its place (see Disabled shows) |
| GET | `/api/podcast/{id}/episodes` | `{"episodes":[Episode]}`, the whole list, newest first; `podcastName` and often `artworkUrl` are empty here, take them from the show. Empty for a disabled show |
| GET | `/api/podcasts/popular` | `{"podcasts":[Podcast]}`, Deezer's podcast chart (up to 50; `episodeCount` is 0 here) |
| GET | `/api/podcasts/latest` | `{"episodes":[Episode]}`, the newest episodes of the followed shows, newest first (up to 20); episodes Deezer no longer serves are left out |
| GET | `/api/podcasts/progress` | `{"progress":[{"episode":Episode,"positionMs":N,"played":bool}]}`, where the account stopped in each episode it started (up to 100 bookmarks read; those of episodes Deezer no longer serves are left out) |
| GET | `/api/lyrics/{trackId}` | `{"plain":"...","synced":[{"timeMs","text"}],"isSynced":bool,"source":"deezer"\|"lrclib"}` (see Lyrics below) |
| GET | `/api/track/{id}` | `{"id","title","artist","album","coverUrl","durationMs"}` (the `track` of `NowPlaying`); `404 {"error":"no_such_track"}` |
| GET | `/api/album/{id}/header` | `Header`; `404 {"error":"no_such_album"}` |
| GET | `/api/playlist/{id}/header` | `Header`; `404 {"error":"no_such_playlist"}` |
| GET | `/api/tracks/{id}/album-facts` | `AlbumFacts` of the track's album (below); never an error for an unknown track, only empty facts |

**Lyrics.** Deezer is asked first. When it has no lyrics for the track, or
only unsynced ones, and `lyricsFallback` is on (Settings, the default), the
engine asks [LRCLIB](https://lrclib.net): `GET /api/get` with the track's
title, main artist, album and length, then `GET /api/search` (title and
artist) when that finds nothing. A candidate is used only when its length is
within 2 s of the track's and its normalized title and artist match; an
instrumental match means no lyrics. LRCLIB's synced lyrics (LRC, with
repeated timestamps and an `[offset:]` tag honoured) win over Deezer's plain
ones; LRCLIB's plain lyrics are used only when Deezer has none. `source`
says which one answered (`"deezer"` or `"lrclib"`; older engines leave it
out, read that as Deezer). Nothing else is sent to LRCLIB: no account, no
user data; the User-Agent names the app and its repository. Answers, found
or not, are cached on disk per track (`<config dir>/lyricscache`, found
lyrics for 30 days, misses for 3, at most 2000 tracks); a lookup is bounded
to a few seconds, and any LRCLIB failure (timeout, HTTP error) is not cached
and leaves Deezer's answer, or its error, as it was. A track with no lyrics
anywhere is still an error, as before. The TUI and the mobile binding use the
same fallback and the same switch (`lyrics-lrclib.txt` in the config dir).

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

```jsonc
AlbumFacts {
  "albumId": "6575789", "title": "AM", "artist": "Arctic Monkeys",
  "recordType": "album",                // Deezer's record_type: album, ep, single, compile
  "releaseDate": "2013-09-09",          // YYYY-MM-DD
  "label": "Domino Recording Co",
  "tracks": 12, "durationSec": 2493, "fans": 1234567,
  "genres": ["Alternative", "Rock"],    // always present, maybe []
  "funFact": "It debuted at number one on the UK Albums Chart.",
  "funFactUrl": "https://en.wikipedia.org/wiki/AM_(Arctic_Monkeys_album)",
  "funFacts": ["It debuted at number one on the UK Albums Chart.", "..."]
}
```

`GET /api/tracks/{id}/album-facts` is what the Flow poster shows about the
playing track's album. Every field but `genres` is left out when unknown. The
engine reads Deezer's public API (`/track/{id}` for the album id, then
`/album/{id}`), with no session, cookie or ARL, and then, for anything that is
not a single, the English Wikipedia page summary, trying
`"{album} ({artist} album)"`, `"{album} (album)"` and `"{album}"` (edition
notes such as "(Deluxe Edition)" dropped) and accepting a page only when it is
not a disambiguation and its description or opening names an album and the
artist. `funFact` is one sentence of that opening: the first after the opening
sentence that tells of records, charts, sales, firsts, awards or controversy,
else the second, else the first (at most 260 characters); `funFactUrl` is the
article, for attribution. `funFacts` starts with `funFact` and adds up to two
more sentences of the same opening (remarkable ones first, then the rest in
order, same length bound), for a poster with room to tell more. Each source has about four seconds; one that fails
or is slow only leaves its fields out (the answer is still `200`). Answers are
kept in memory, a few hours per album (a minute after a failure), for at most
64 albums and 256 tracks. An id that is not a number answers empty facts
without asking anyone. Hosts, joined devices and `control` tokens may call it.

### Library

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/library/tracks` | | `{"tracks":[Track]}` (liked tracks) |
| GET | `/api/library/track-ids` | | `{"ids":["123",...]}` (for heart state) |
| GET | `/api/library/playlists` | | `{"playlists":[Playlist]}` |
| PUT / DELETE | `/api/library/tracks/{id}` | | like / unlike |
| GET | `/api/library/podcasts` | | `{"podcasts":[Podcast]}` (followed shows; `episodeCount` is 0 here) |
| PUT / DELETE | `/api/library/podcasts/{id}` | | follow / unfollow a show |
| GET | `/api/podcasts/marks` | | `{"marks":[Mark]}`, where this machine stands in episodes, the most recent first (see Podcast marks) |
| GET | `/api/podcasts/next-up` | | `{"nextUp":[NextUp]}`, the episode to go on with in each followed show, in the followed order (see Next up) |
| PUT / DELETE | `/api/podcasts/episodes/{id}/played` | | mark an episode played / unplayed on this machine (`204`); host only |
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

A show that moves to a new feed often gets a new id on Deezer, and the old one
is disabled. So for a disabled show `GET /api/podcast/{id}` searches Deezer's
public API (`/search/podcast`) for its title and names the first available
show, other than itself, whose title is the same ignoring case, accents and
spacing as `"replacement"`. The answer (a show or none) is kept for 6 hours
per show; a failed search is not kept and leaves `replacement` out. Nothing is
followed or unfollowed: the web UI offers the new show and leaves that to the
listener. A disabled show carries `"unavailable": true` in the search results
(`GET /api/search/podcasts`) and in the followed list (which comes from the
public API whenever it holds a disabled show, see above).

The GraphQL API is signed in to with a short-lived token that
`auth.deezer.com` issues for the session cookie; the cookie is sent to that
host only. A failed GraphQL call answers
`502 {"error":"deezer pipe <Operation>: <class> error"}`, where the class is
`network`, `auth`, `http`, `decode` or `graphql`, and the server's own reason
is written to the log. These operations are not part of a documented API.
The queries were checked against a live account; the two follow mutations
were only checked against the schema. The 502 text and the log say which one
fails if Deezer changes them.

`progress` is read-only: playing an episode through this API does not update
it on Deezer (the engine resumes from it, see Podcast marks). Writing the
position back would use the GraphQL mutations `bookmarkPodcastEpisode`
(`episodeId`, `offset` in seconds) and `markAsPlayedPodcastEpisode`
(`episodeId`), which exist in the schema and are not called by the engine.

**Podcast marks.** The engine keeps its own record of where this machine
stands in podcast episodes, separate from Deezer's bookmarks and never
written to the account (`<config dir>/podcast-marks-<user id>.json`, up to
2000 episodes, the oldest dropped first):

```
Mark  {"episodeId","positionMs","durationMs","played":bool,"override":bool}
```

The file also keeps when each mark was written (to drop the oldest); the API
does not show it.

- While the engine's own player plays an episode it notes the position
  every 5 seconds. A position is taken only when the sample before it saw
  the same episode, the same play and a position a few seconds behind, so a
  sample taken while one item replaces another (or right after a seek) is
  skipped. It is written to disk after 30 s of progress, at once when the
  episode becomes played, when playback pauses or stops, and when the app
  goes to the background, shuts down or signs out. Another device's
  playback, or a browser playing by itself, is not recorded.
- An episode is **played** when what is left of it is at most 5% of its
  length and never more than three minutes: a 30 s clip at 28.5 s, a 2 min
  one at 1:54, an hour at 57 min, three hours at 2 h 57 min. One last seen
  within 10 s of its end and gone at the next sample (it finished, or the
  next item started; not when it is paused there) is played too. It stays
  played when it is heard again, until it is marked unplayed.
- `PUT /api/podcasts/episodes/{id}/played` marks it played and
  `DELETE` unplayed (back to the start); both set `override`. Both are the
  host's alone: a joined device or a token reads the marks but cannot change
  them.

A client merges a mark with Deezer's bookmark (`/api/podcasts/progress`) of
the same episode: with `override` the mark wins; otherwise the episode is
played when either says so, and the position is the further of the two. The
web UI does this (`gui/web/src/data/format.ts`, `mergeEpisodeMark`).

**Resume.** An episode started through the engine (`POST /api/player/play`
with `episodeId`, a history replay, a shell) starts where it was left, as
merged above, 5 s early for context. It starts from the beginning when it is
played, marked unplayed, never started or left within its first 10 s.
Deezer's bookmarks are read while the stream resolves (kept two minutes, and
handed over by `GET /api/podcasts/progress`); if Deezer does not answer
within 2.5 s, the mark of this machine alone decides. Deezer is not asked at
all when that mark is played or was set by hand. The resume is a seek
before the first sample. On an MP3 still downloading, a seek no longer waits
for the whole file: it estimates the byte from the stream's bitrate (or its
Xing/Info header), finds a frame boundary that the next two frames confirm,
and waits only for the bytes there (`internal/audio/mp3seek.go`). It decodes
and drops enough frames before the target to rebuild the bit reservoir (4 at
128 kbps, 8 at 32 kbps, at most 32), so the first audio is clean. Once the
download is complete, seeks use the exact frame index as before.

**Podcast queue.** `POST /api/player/play` with `episodeId` replaces the
queue with the episode's show: every episode, oldest first (by release date
when each has one, else Deezer's list reversed), the cursor on the episode
played, so `next` goes to the next newer episode and `prev` to the older one.
Whatever was queued before goes, an endless Flow or mix included: the new
queue has no `source`, so nothing refills it. The episode's stream is
resolved first; when it cannot be, the queue stays as it was and the play
fails. The episode then starts as a queue of one; the show's list is read
afterwards and put around it, unless the queue changed meanwhile (something
else played, a row added, inserted, removed or moved). A show longer than 500
episodes keeps 500: up to 100 older than the one played and the rest newer.
The rows are `Track`s with `"kind":"episode"` and stream through the episode
resolver (resume included); they are never preloaded. When an episode ends,
the auto-advance skips the next ones already heard (played or heard to the
end, the mark of this machine and Deezer's bookmarks merged as above, without
waiting for Deezer); they stay in the queue and `next` or a jump still plays
them. When every episode left was heard, playback stops there and the
cursor and history stay as they were (under shuffle with repeat-all, the
next cycle is looked through before giving up).

When the episode is already the queue's current row (the web UI stepped onto
it), it plays there and the queue stays. With `"queueOnly": true` the show
becomes the queue the same way but nothing plays: the web UI sends it when
the episode plays as its YouTube video (see below), so the engine's audio
stays paused and the queue is still the show. It counts as a play: an
auto-advance of the old queue still resolving is dropped. While the video plays, the
web UI moves through that queue with `POST /api/queue/step`
(`{"to":"next"|"prev"|"next-unheard"}`, answers
`{"moved":bool,"index":N,"track":Track|null}`): the cursor moves and nothing
plays; the UI then starts the row it landed on, an episode as its video when
it has one (else `POST /api/player/play` with its `episodeId`, which plays
the row in place), a song through the engine. At the end of a video it asks
for `next-unheard`, which skips heard episodes as the auto-advance does and
does not move when every episode left was heard. A video keeps its own
position; Deezer's resume position is not touched.

**Next up.** `GET /api/podcasts/next-up` names, for each followed show, the
episode to go on with:

```jsonc
NextUp {"podcastId","episode":Episode,"state":"resume|next|latest|waiting","positionMs"}
```

Only the newest episode the listener touched (heard to the end, marked
played, or begun) counts: when it is half heard, it is the one (`resume`,
`positionMs` where it was left); when it was heard, the oldest episode newer
than it not heard is (`next`); when there is none, the newest episode is
(`waiting`: up to date, a new one is awaited). With nothing touched, the
newest episode is (`latest`). An episode half heard before one heard later
is taken as left behind. Each show's list is read newest first, 100 at a
time, up to the page holding the newest episode touched: at most 500 for a
show Deezer's bookmarks name, one page for the others (this machine's marks
do not name the show, so one heard here further back than the newest 100
is not seen and the pick is the newest). A show without episodes, or whose
list cannot be read, is left out. The answer is kept for a minute; marking
an episode played or unplayed, an episode becoming begun or heard on this
machine, and following or unfollowing a show drop it at once. A request the
client leaves stops reading. The web UI
picks the same way on a show's page (`gui/web/src/data/nextUp.ts`).

#### Podcast episodes as YouTube videos

When a podcast episode has a matching video on YouTube, the web UI plays it
with YouTube's embedded player instead of Deezer's audio. It is on by default
and needs no key: the engine finds the video with YouTube's own web search,
anonymously, or with the YouTube Data API v3 when the owner set an optional
API key. The UI embeds
`https://www.youtube.com/embed/<videoId>` and drives it with postMessage
(the widget protocol of the embed, `enablejsapi=1`). YouTube's IFrame API
script is not loaded: no third-party script runs in the app's own page,
which holds the host's rights over this API. Messages are taken only from
the origin `https://www.youtube.com` and from that one iframe. Nothing is
downloaded from YouTube.

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/podcasts/video` | | `PodcastVideoStatus` |
| PUT | `/api/podcasts/video` | `{"enabled":bool}` and/or `{"apiKey":"..."}` (`""` removes the key) | `PodcastVideoStatus` |
| POST | `/api/podcasts/video/youtube-sign-in` | | `PodcastVideoStatus`; opens the "Sign in to YouTube" window (Windows desktop app; elsewhere `404`) |
| GET | `/api/podcasts/episodes/{id}/video` | | `EpisodeVideo` |
| PUT | `/api/podcasts/episodes/{id}/video` | `{"link":"https://youtu.be/..."}` and/or `{"useAudio":true}` | `EpisodeVideo` |
| DELETE | `/api/podcasts/episodes/{id}/video` | | forgets the episode's entry; the next `GET` searches again |
| PUT | `/api/podcasts/episodes/{id}/video-position` | `{"videoId":"<11 chars>","positionSec":N}` | `{"ok":true}`; saves where the owner is in that video |
| DELETE | `/api/podcasts/episodes/{id}/video-position` | | `{"ok":true}`; forgets it |

```
PodcastVideoStatus = {"configured":bool,"hasKey":bool,"search":"web"|"api",
  "keyFromEnv":bool,
  "signIn":{"available":bool,"open":bool,"last":""|"signed_in"|"closed"|"failed"}}
EpisodeVideo = {"episodeId","configured":bool,"videoId":"" | "<11 chars>",
  "title","channel","durationSec","confidence":0..1,"confident":bool,
  "source":"search"|"link"|"none","useAudio":bool,"resumeSec":N,
  "episode"?:{"title","show","artworkUrl","durationMs"}}
```

- **Who may call them.** The desktop UI only (`local_only`, like the Spotify
  import): a joined device and an integration token get `403`, whatever
  their scopes, so nobody else can make the engine search YouTube or spend
  the key's quota. A joined phone plays episodes as Deezer's audio.
- **On and off.** `configured` is `true` unless the owner turned the videos
  off (`{"enabled":false}`, kept as `youtube-videos-off.txt` in the config
  dir). While off, every episode plays as audio, `GET .../video` answers
  `configured:false` without searching and `PUT .../video` is `400`.
- **Keyless search (the default, `search:"web"`).** The engine asks
  YouTube's InnerTube search (`POST https://www.youtube.com/youtubei/v1/search`
  with the public `WEB` client context and the "Videos" filter), the
  endpoint youtube.com itself calls; if that fails it reads the
  `ytInitialData` JSON of `https://www.youtube.com/results?search_query=...`.
  From each `videoRenderer` it takes the id, title, channel, length
  (`lengthText`) and the live/upcoming badges; from each video
  `lockupViewModel` (the newer layout) the `contentId`, the title, the
  channel (first metadata row), the length and live badges of its
  thumbnail badges. Playlists and channels are left out.
- **Language.** YouTube shows anonymous viewers a creator's translated
  titles in the interface language, so a Spanish episode searched in
  English comes back with English titles that match nothing. The engine
  guesses the episode's language from its title, show and description
  (English, Spanish, Portuguese, French or German; otherwise English) and
  searches with that `hl` and `Accept-Language`. Misses kept by the
  English-only version (file version 1) are searched again once. Going
  back to an older build discards the version 2 file it cannot read, with
  the pasted links and the "Deezer's audio" choices in it.
- **Sign-in wall.** Some queries are hidden from anonymous viewers
  ("Confirm your age", a notice with a sign-in button, no videos): a word
  of the title can be enough. That is an answer, not a failure (no
  backoff): the engine searches the show's name alone, which lists its
  recent videos, and scores those. If that is hidden too, the episode is a
  "no match" like any other; a pasted link still works.
- **Requests.** The requests are anonymous:
  a desktop browser User-Agent, `Accept-Language`, and only the consent
  cookies `SOCS=CAI; CONSENT=YES+` (so EU users get results, not the consent
  page); no cookie jar and never a Google session. Redirects are not
  followed. Each answer is capped at 6 MB and each request at 15 s. One
  search runs at a time, at least one second apart; after a failure searches
  pause for 30 s, doubling up to 30 min (at least 10 min after a `429`,
  from the search or from oEmbed), and answer `502` meanwhile. A search
  that runs into the engine's 20 s bound counts as a failure; one the UI
  dropped does not. An answer with no videos counts as "no match" only
  when YouTube says "No results found" (the title of its empty-search
  notice, in the language searched); any other notice or layout is an
  error (not cached), so a change on YouTube's side does not mark episodes
  as having no video. That error is logged with the answer's top-level
  keys and the renderer and view model names in it (names only, never a
  value), so a layout change can be diagnosed from the log. The search cannot say whether a video may be
  embedded: before keeping the best match the engine asks oEmbed
  (`https://www.youtube.com/oembed?url=...`; `401`/`403` means not
  embeddable) and moves on to the next candidate, up to three times. If
  oEmbed does not answer the match is kept, and the player's fallback
  (below) catches a refused embed.
- **The optional key (`search:"api"`).** `$OPENDEEZER_YOUTUBE_API_KEY`, else
  `youtube-api-key.txt` in the config dir (written by `PUT`, mode 0600).
  There is no build default. With a key the engine uses the Data API
  instead of the web search. No answer and no log line carries the key; a
  refused key, a used-up quota and a network failure are `502` with fixed
  text.
- **Matching.** With a key: one search (`search.list`, 100 quota units) for
  "show + episode title", then the details of up to 8 results
  (`videos.list`, 1 unit). Without one: the web search's first 20 results.
  Each is scored the same way: the episode title's words in the
  video title (0.6), the show's words in the channel or title (0.25), the
  length within two minutes (+0.15; more than ten minutes off -0.3), and an
  episode number of the title missing from the video's (-0.2). Videos that
  cannot be embedded, and live ones, score 0. At 0.5 a video matches; at
  0.75 (`confident`) the UI plays it by default, below it the UI offers it.
  With a key and the default quota of 10 000 units a day, that is about 99
  new episodes a day.
- **Cache.** `youtube-videos.json` in the config dir, per episode id: a match
  is kept until it is replaced or forgotten, "no match" for seven days, at
  most 2000 episodes. A failed search is not kept.
- **Corrections.** `link` takes any YouTube link (`watch?v=`, `youtu.be/`,
  `/embed/`, `/shorts/`, `/live/`) or a bare id; it is checked with
  `videos.list` (with a key) or oEmbed (without one; the length is then
  unknown, `durationSec` 0) and refused (`400`) if the video cannot be
  embedded.
  `useAudio` is the owner's choice for that episode ("Play Deezer's audio
  instead").
- **Playback.** While the video plays, the engine's player is paused and the
  UI shows the video's state: play/pause, seek, ±10 s and the seek bar act on
  YouTube's player. The video keeps its own position, apart from Deezer's
  audio progress (neither is copied to the other): the UI saves it with
  `video-position` every 8 s of play, on pause and when the video closes,
  and `resumeSec` brings it back with the match; the video then starts 5 s
  earlier (from the start when less than 10 s was saved, or the end). The
  engine keeps positions per Deezer user in
  `youtube-positions-<user id>.json` in the config dir (at most 2000; a
  position saved for another video of the episode is not used). Watched to
  the end (at most 5 % of it, and at most 3 minutes, left), the position is forgotten and the UI marks the episode as played
  with `PUT /api/podcasts/episodes/{id}/played` when the engine has that
  route. If YouTube refuses to play the video (player errors 2, 5, 100, 101,
  150, 153), the UI plays Deezer's audio instead with a short notice; for
  100, 101 and 150 it also sets `useAudio`.
- **No engine audio under the video.** The engine's reports are held back
  while the video plays. One that says it plays within 3 s of the UI's
  pause, before any report showed it paused, is taken for a report from
  before the pause: the pause is sent again (at most once a second). A
  later one is a play from elsewhere (a joined phone, Connect, the media
  keys): the video closes and the engine's playback shows again, with a
  notice. A track still loading counts as playing; while the UI's pause is
  pending, each such report gets the pause again and restarts the 3 s. The
  engine keeps a pause that arrives while a track loads (`audio.Player`
  used to drop it): the track then starts paused.
- **Headers.** The UI's own pages keep `X-Frame-Options: DENY`,
  `Content-Security-Policy: frame-ancestors 'none'` and
  `Referrer-Policy: no-referrer`. None of these restrict what the page
  itself frames, so the YouTube iframe needs no header change. The iframe is
  given `referrerpolicy="strict-origin-when-cross-origin"` (YouTube refuses
  an embed that arrives with no referrer, error 153) and
  `sandbox="allow-scripts allow-same-origin allow-presentation"`: without
  `allow-popups`, a link of the player cannot open a window of the app's
  signed-in profile (the desktop window, through Wails, has no new-window
  handler of its own). "Open on YouTube" opens the video in the system
  browser instead. The UI sets no `script-src` policy: its `index.html` has
  an inline start-up script, and the desktop and Android shells add scripts
  of their own, so a policy would need per-build hashes and could not be
  checked on every shell here; with no third-party script in the page, what
  it would guard against is gone.
- **YouTube Premium.** The embed is `youtube.com`, not
  `youtube-nocookie.com`, so it sees the Google session of the web profile it
  runs in. `POST /api/podcasts/video/youtube-sign-in` opens Google's sign-in
  page in a window of the desktop app that uses the main window's own
  WebView2 profile (`%APPDATA%\opendeezer\webview`, with the main window's
  browser arguments, which WebView2 requires to share it). The password is
  typed into Google's page; the window reads cookie names only, to see
  `LOGIN_INFO` on `youtube.com`, and closes. Nothing is deleted afterwards:
  the session stays in the profile, and the embedded players play with the
  account (no ads with Premium). Only https pages of these hosts may load in
  that window: `accounts.google.com`, `myaccount.google.com`,
  `consent.google.com`, `gds.google.com` (recovery options after the sign-in), `google.com`, `www.google.com`,
  `accounts.youtube.com`, `consent.youtube.com`, `youtube.com`,
  `www.youtube.com`, `m.youtube.com`; any other is refused and logged
  (host only). Downloads are refused in it, as in the Deezer sign-in window. The Android app and a browser
  have no such window: there the player is signed in only if that browser
  is, and ads may show. In Settings › Account the "YouTube Premium" row,
  with its "Sign in to YouTube" button, shows whether or not a key is set
  and says "Signed in to YouTube" or "Not signed in" (from `signIn.last`;
  the engine cannot tell whether the session is still valid). This
  sign-in is the player's, in the web profile: the engine's own searches
  never carry it.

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
  "mixId": "…",                // a saved varied Flow (see Varied Flow)
  "tracks": [Track, …],        // only "id" is required; send durationMs when known
  "episodeId": "…", "durationMs": 0,   // podcast episode; its show becomes the queue (see Podcast queue)
  "queueOnly": true,           // with episodeId only: load the show's queue, play nothing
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
  "blocklistVersion": 0,       // changes when the Not for me list changes; 0 while logged out
  "sleep": {"active": false, "endOfTrack": false, "remainingMs": 0},
  "private": PrivateState,     // see Private mode
  "mixesVersion": 0,           // changes when the saved mixes change (see Varied Flow); absent while logged out
  "error": ""                  // last playback error when state == "error"
}
```

The engine owns the queue and auto-advance: when a track ends it plays the
next one itself. With `gapless` on or `crossfadeMs > 0` it also preloads the
next track so the transition is gapless or crossfaded (see Playback
behaviour). Each track it starts is reported to Deezer as a listen, except
in private mode and for a mix that does not learn (see Private mode).

### Queue

All mutations answer with the fresh queue body
`{"version":N,"index":I,"tracks":[Track],"source":QueueSource}`. `version` is
bumped on content changes (including a change of `source`), not on cursor
moves. `index` is `-1` when the queue is empty.

```jsonc
QueueSource {
  "kind": "flow|mix_track|mix_artist|flow_lanes|",  // "" for a finite queue
  "id": "…",                             // seed of a mix, or the saved mix of flow_lanes; omitted otherwise
  "endless": true                        // false exactly when kind is ""
}
```

**Endless sources.** A queue started with `play` from `flow`, `mixTrackId`,
`mixArtistId` or `mixId` remembers that source, and the engine keeps it going: whenever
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
  `DELETE /api/queue`, logout. Editing
  the queue (`add`, `remove`, `move`, `jump`) keeps it, and added rows stay
  where they were put: batches go to the end.
- `repeat: all` has no effect while the source is endless (the queue never
  reaches its end, so it never wraps). `repeat: one` repeats the track as
  usual. With `shuffle` the new tracks join the part of the cycle not yet
  played.
- Above 600 rows the oldest already-played rows are removed, down to 400.
  `index` shifts accordingly and `version` is bumped; `prev` cannot go back
  past the removed rows.
- Tracks, artists and genres on the [Not for me list](#not-for-me-list-blocklist)
  are dropped from every batch before it is appended, and from the batch the
  source starts with. A batch that is dropped whole counts as one that
  brought nothing new: the same back-off, then the next fetch.
- A failed fetch is retried after 5 s, doubling up to 2 min, for as long as
  the queue is still low. Nothing is fetched while logged out or while
  playback is on a Connect device. If the queue does run out during a long
  outage, playback stops; once a batch arrives, `next` continues.
- The source is saved with the queue and comes back with it after a restart
  (see [Session resume](#session-resume)); the refills then go on.

A player that keeps its own queue (audio in the browser) continues Flow
with `GET /api/flow`: every call asks Deezer for a new batch and does not
read or change the engine queue or its source. Drop the ids it already has.
`GET /api/mix/track/{id}` and `/api/mix/artist/{id}` are read-only too. All
three are already filtered by the Not for me list; after the list changes,
`POST /api/blocklist/check` says which of the tracks it holds are blocked now.

| Method | Path | Body | Notes |
| --- | --- | --- | --- |
| GET | `/api/queue` | | |
| PUT | `/api/queue` | `{"tracks":[Track],"index":N}` | Replace without touching playback. `tracks` must be an array (missing, `null` or an object is `400`; use `DELETE` to clear) and `index` must be inside it (`0` for an empty array); it is never clamped |
| DELETE | `/api/queue` | | Clear; the audible row, if any, is kept |
| POST | `/api/queue/add` | `{"trackId"}` or `{"tracks": Track or [Track]}`, plus `"next":bool` or `"request":bool` | Append, or insert after the playing row. With `"request":true` (a guest's pick, what the web UI sends from a joined device): insert after the playing row and behind the requests already waiting there, so requests play in the order they were made and before the rest of the queue; a track already waiting among them is not added again; when the player is stopped the request plays at once. `next` with `request` is `400`. While nothing plays here and another Connect device holds the group's session, the addition is sent to that device instead (see Connect, "One player"): `409 device_offline` while it is shown offline (or has left), `504 device_timeout` or `device_unreachable` when it does not answer, `502 device_*` when it refuses; one that answers it is not signed in (`not_ready`) plays nothing, and the addition is made here |
| POST | `/api/queue/remove` | `{"index"}` | `400` for the playing row |
| POST | `/api/queue/move` | `{"from","to"}` | Reorder; the cursor follows |
| POST | `/api/queue/jump` | `{"index"}` | Play that row |
| POST | `/api/queue/more` | | Ask the endless source for its next batch now; answers `QueueMore`, not the bare queue |
| POST | `/api/queue/step` | `{"to":"next"\|"prev"\|"next-unheard"}` | Move the cursor without playing; answers `{"moved","index","track"}` (see Podcast queue). Host only |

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
| `not_endless` | The queue has no endless source | Stop asking |
| `unavailable` | Playback is on a Connect device | Stop asking |
| `full` | 300 or more tracks are already waiting | Stop until the queue or its cursor changes |
| `wait` | Less than 2 s since the last fetch, or the engine is backing off after a failure or an empty batch | Ask again after `retryAfterMs`, or when the queue changes |
| `nothing_new` | The source answered, with nothing that is not already queued, or with nothing the Not for me list lets through | Stop until the queue or its cursor changes |
| `failed` | The fetch failed (logged by the engine, redacted) | The same |
| `changed` | The queue was replaced while the batch was being fetched | Read `queue` and decide again |

All of these are `200`: asking when there is nothing more is not an error.
Logged out is `401` as everywhere. The request shares everything with the
automatic refill: one fetch at a time, the same skipping of known tracks, the
same 2 s gap and back-off (a request that fails or brings nothing new counts
towards it), the same trim above 600 rows. It never changes what is playing.
A `control` token and a joined device may call it.

### Varied Flow (mixes)

A mix is a saved, named Flow made of **lanes** that play interleaved as one
endless queue. Mixes are OpenDeezer's own: they are stored on this computer,
per Deezer user (`<config dir>/flowmixes-<user id>.json`, written
atomically), and nothing is written to the Deezer account. The routes are for
the desktop UI: an integration token gets `403` on all of them, a joined
device on all but the two described under "From a joined device" below, and
an engine without the feature answers `501`. Every route needs a session.

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/mixes` | | `Mixes` (reduced for a joined device) |
| POST | `/api/mixes` | `Mix` (no `id`) | the saved `Mix` |
| PUT | `/api/mixes/{id}` | `Mix` | the saved `Mix` |
| PUT | `/api/mixes/{id}/mode` | `{"mode":"comfy"\|"discover"}` | `{"id":"…","mode":"…"}` |
| DELETE | `/api/mixes/{id}` | | `{"ok":true}` |
| PATCH | `/api/mixes/profiles/{id}` | `{"label":"…","hidden":bool}` (at least one) | `Mixes` |

Play one with `POST /api/player/play {"mixId":"…"}`: the queue's source is
then `{"kind":"flow_lanes","id":"<mix id>"}`.

`PUT /api/mixes/{id}/mode` changes the mode of a saved mix and nothing else
of it (any other field of the body is ignored); `400` for another mode, `404`
for an unknown mix. A mix that plays is refilled in the new mode, as after a
`PUT /api/mixes/{id}` that changed it.

**From a joined device.** A device that joined with the link (a phone used as
a remote, a party guest) gets playback control over the mixes and no more:

- `GET /api/mixes` answers with the saved mixes reduced to what picking one
  needs: `id`, `name`, `mode`, `learn` and, per lane, `id`, `kind`, `label`
  and `weight`. `profileId`, the seed `artists` and `tracks` and the dates are
  left out (and labels are cleared of profile names, below); `profiles` is `[]`, `suggestion` and `import` are `null`, and
  `playing` carries `mixId` and `mode` with `lanes: []` (no lane diagnostics).
- `POST /api/player/play {"mixId":"…"}` starts one, like any other source.
- `PUT /api/mixes/{id}/mode` is allowed for the mix the queue plays (the
  queue's source is `flow_lanes` with that id); for any other mix, or while no
  mix plays, it is `409 {"error":"mix_not_playing"}`. This is not a lock on
  the other mixes: a device can start any saved mix and then set its mode, so
  it can change the mode of every mix. The condition only keeps the switch on
  what is being heard.
- No Family member's name is sent. A profile lane's label is sent only when it
  is the style label the owner wrote for that profile; otherwise (the label is
  the profile's name, which is what the editor and the suggested mix use until
  a style is written, or anything else) the device gets `"Profile"`. A profile
  name that appears as a word in another lane's label or in the name of a mix
  is replaced with `Profile` as well.
- The same goes for the `lane` of a track, wherever tracks are read (the
  queue, the player state, `GET /api/state`, the answers of the player and
  queue commands, the event stream): it is the label as `GET /api/mixes` gives
  it to a device. A label that no saved mix has any more is left out. This
  applies to every caller but the desktop UI, so to an integration token as
  well. The `lane` such a caller sends with a track (`PUT /api/queue`,
  `POST /api/queue/add`, `POST /api/player/play`) is dropped.
- `account.name` of the auth status (`GET /api/auth/status`,
  `GET /api/state`, the `auth` event) can be the active Family profile's
  name. Every caller but the desktop UI always reads `"Profile"` there,
  whatever `family` says; `userId`, the plan and the rest of the account are
  sent as they are.
- Creating, editing (name, lanes, weights, learn) and deleting a mix and the
  profile labels are `403 forbidden_for_devices`, as are private mode and the
  Spotify import.

```jsonc
Mix {
  "id": "m3f2a…",                 // assigned by the engine
  "name": "Metal + Techno + Chill", // 1..80 characters
  "lanes": [MixLane, …],          // 1..8
  "learn": true,                  // false: plays are not reported nor recorded (see Private mode)
  "mode": "comfy|discover",       // how familiar it plays; absent: "discover" on POST, unchanged on PUT; always in answers
  "createdAt": "…", "updatedAt": "…"  // RFC 3339, UTC
}

MixLane {
  "id": "l1",                     // assigned when missing
  "kind": "flow|profile|seeds",
  "label": "Techno",              // shown as "from Techno" on the queue rows (1..40)
  "profileId": "…",               // kind profile: the Family profile's user id
  "artists": [{"id","name"}],     // kind seeds: seed artists (smart radio)
  "tracks": [{"id","name"}],      // kind seeds: seed tracks (track mix); 1..50 seeds in all
  "weight": 2                     // 1..10, the lane's share; absent = 1
}

Mixes {
  "version": 1764669600000,       // changes with every change of the mixes or profile labels
  "mixes": [Mix, …],              // oldest first
  "profiles": [MixProfile, …],    // the Family profiles that can be a lane
  "suggestion": Mix | null,       // a first mix to offer while none is saved
  "import": MixImport | null,     // what the last Spotify import suggested
  "playing": MixPlaying | null    // how the lanes of the mix the queue plays are doing
}

MixProfile {"id","name","picture","label","hidden"}
MixImport  {"source":"spotify","at","lanes":[MixLane],"artists","tracks","unmatched"}
MixPlaying {"mixId","mode":"comfy|discover","lanes":[MixLaneStatus]}  // lanes in the mix's lane order

MixLaneStatus {
  "id": "l1", "label": "Chill",
  "state": "idle|loading|ok|empty|filtered|repeats|failed",
  "fetched": 25,                  // tracks the last fetch returned
  "kept": 23,                     // of those, left by Not for me and the versions preference
  "added": 20,                    // of those, new to the mix
  "waiting": 31,                  // tracks waiting in the lane for the next refills
  "relax": 0,                     // 0..3: how far the mode's rules gave way for lack of tracks
  "error": "…",                   // state failed only
  "at": "…"                       // RFC 3339, UTC: when the last fetch ended; absent before it
}
```

- **Lanes.** `flow` is the listener's own Flow (at most one per mix).
  `profile` is the Flow of a Deezer Family profile of the same plan, fetched
  by a second session signed in as that profile with the same ARL (the
  engine's own session is never switched); it must be one of `profiles` and
  not hidden, else `400`. `seeds` plays radios from its seeds, one seed per
  fetch, artists and tracks in turn.
- **Interleaving.** Lanes take turns by weight (smooth weighted round-robin).
  At most 3 tracks in a row come from one lane, and one artist plays at most
  once in any 10 tracks. A lane that has nothing the rules allow waits for
  its next batch. Tracks already in the queue, the Not for me list and the
  versions preference apply as for Flow. Every queued track carries
  `"lane":"<label>"`.
- **Fetching.** `play` fetches the first lane only and starts with a few of
  its tracks; the other lanes are fetched in the background, 0.5 s apart and
  at most 4 at a time. Until each of them has answered once, a refill hands
  out at most 3 tracks and does not fetch again a lane that still has tracks
  waiting, so the queue does not fill up from the first lanes. Every
  refill after that fetches only the lane with the least waiting for its
  weight, under the same 2 s gap and back-off as any endless source. A lane
  that fails is left out for a minute; a lane whose fetches add nothing (all
  on the Not for me list, or only repeats) rests for a few refills. The
  others keep playing: the 3-in-a-row rule gives way when no other lane has
  a track to offer. Each lane's fetch result is logged (`flow mix: lane
  "…" ok|empty|filtered|repeats: fetched …`, again on a change and at most
  every 10 minutes otherwise) and reported in `Mixes.playing`.
- **Not learning.** Tracks of a mix saved with `"learn": false` keep that
  (`"noLearn": true` on the queue row) even if the mix is edited or deleted
  before they play. Whether a track is reported and recorded is decided when
  it starts.
- **Modes** (design: [flow-modes.md](flow-modes.md)). `discover` (the
  default, and every mix saved before modes) plays what the lanes send minus
  the tracks the listener keeps, tracks skipped lately and tracks played in
  the last 72 h, with very familiar artists capped. `comfy` plays mostly
  familiar artists and tracks (taste from Kept tracks, favorite artists,
  saved albums, playlists, the mixes' seeds and long-term top tracks; never
  the recent history), about 15% artists related to favorites, nothing
  unknown; its seeds lanes play the seeds' own top tracks instead of radios.
  Skips (under 30 s heard) and complete plays (80% heard) of songs played
  from Flow or a mix, recorded from now on, nudge both; plays under 2 s
  count for nothing. A lane that finds too little relaxes its rules step by
  step rather than stop, and tightens back once it does well. A value other
  than `comfy` or `discover` is `400`. Changing the mode of the mix that
  plays restarts its lanes in the new mode at once (fetches in flight for the
  old mode are dropped) and the next refill drops its upcoming rows except
  the one the queue goes to next (rows the listener added stay); the refills
  then follow the new mode. No request waits for the taste the modes use: it
  is built in the background. The UI's switch sends the whole mix with
  `PUT`. A `PUT` without `mode` (a client that does not know modes) keeps
  the mix's stored mode.
- **Edits** apply to a mix that is playing from its next refill. Deleting it
  makes the queue finite (its tracks stay).
- **Profiles.** `profiles` lists the plan's profiles other than the session's
  own user. A profile's label starts from a built-in default chosen by its
  name, is then stored by profile id (a rename does not move it), and is set
  with `PATCH /api/mixes/profiles/{id}`. `hidden` profiles stay listed so they
  can be shown again, but cannot be a lane. Unknown ids are `404`.

#### Private mode

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/private` | | `PrivateState` |
| PUT | `/api/private` | `{"on":bool}` (required) | `PrivateState` |

```jsonc
PrivateState {
  "on": false,        // private mode is on
  "endsAt": 0,        // Unix ms when it switches itself off; 0 while off
  "noLearn": false    // the queue plays a mix saved with "learn": false
}
```

While `on` (or `noLearn`), the tracks that play are not reported to Deezer
(`log.listen`, which is what Flow learns from) and not written to the local
history. Likes still go to Deezer. The switch is held in memory only: it ends
6 hours after it was turned on and with the engine; turning it on again
restarts the 6 hours. It is independent of `adsDisabled`. The same object is
`PlayerState.private`, so the event stream announces changes. Desktop UI
only, like the mixes.

#### Import from Spotify

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/spotify/import` | | `SpotifyStatus` |
| POST | `/api/spotify/import` | | `{"authorizeUrl"}`: open it in the browser |
| DELETE | `/api/spotify/import` | | `SpotifyStatus` (cancels) |
| GET | `/api/spotify/callback` | | Spotify's redirect; answers a small HTML page |

```jsonc
SpotifyStatus {
  "configured": true,     // a Spotify client id is known
  "state": "idle|waiting|running|done|error",
  "done": 12, "total": 160,   // items matched so far (running)
  "error": "…",           // short reason when state is "error"
  "redirectUri": "http://127.0.0.1:7655/api/spotify/callback"
}
```

A one-shot read of the listener's Spotify taste, to suggest seeds lanes:

1. `POST` opens a sign-in (OAuth Authorization Code with PKCE; no client
   secret) and returns Spotify's page. Scopes: `user-top-read`,
   `user-library-read`. The sign-in is valid for 10 minutes.
2. Spotify sends the browser back to `redirectUri`. The callback checks the
   single-use `state`, trades the code for an access token and starts the
   import; the page says so and can be closed.
3. The engine reads the top artists and top tracks (short, medium and long
   term, up to 50 each) and the 50 most recently saved tracks, matches them on
   Deezer (an artist by its normalised name among the first results of an
   artist search; a track by ISRC when Spotify sends one, else by artist and
   title like the playlist importer), groups them by the genre of an album
   and stores the groups as `Mixes.import`. Then the token is dropped; the
   refresh token is never read or stored. A callback that arrives after the
   Deezer session changed (logout, another account or profile) ends the
   import with `409` instead.

- The redirect URI registered with the Spotify app is fixed, so the import
  needs the engine on port 7655. On another port `POST` answers `409` with a
  message that says so.
- The client id comes from `OPENDEEZER_SPOTIFY_CLIENT_ID`,
  `spotify-client-id.txt` in the config dir, or the id built into the
  engine. Without one `POST` answers `501`.
- Spotify's development mode applies to the app behind the client id: its
  owner needs Premium and at most 5 Spotify users may sign in. A user who is
  not one of them ends in `error`. Track ISRCs may be missing; matching then
  uses artist and title.
- No answer, page or log line carries a code, the verifier, the state or a
  token. All four routes are for the desktop UI only. The callback is a
  top-level navigation of the owner's browser, so it is the one route a
  loopback caller reaches without the `X-OpenDeezer-Client` header; it does
  nothing without the state of a sign-in the desktop UI started, and refuses
  LAN callers (`401`) and cross-site subresource requests (`403`).

### Not for me list (blocklist)

Tracks, artists and genres the listener does not want recommended. The list
is OpenDeezer's own: it is stored on this computer, per Deezer user
(`<config dir>/blocklist-<user id>.json`, written atomically), and nothing is
ever written to the Deezer account. It is not Deezer's dislike or ban list.

**Where it applies.** Only to what Deezer recommends: the endless queue
sources (Flow, track and artist mixes; the first batch and every refill) and
the same sources read as lists (`GET /api/flow`, `/api/mix/...`). A blocked
track never enters the queue from those. It does not apply to what the
listener picks: an album, a playlist, a search result, `trackId`, `tracks`,
`PUT /api/queue` and `POST /api/queue/add` are never filtered, and the seed
of a track mix always plays.

**Matching.** A `track` entry matches that track id. An `artist` entry matches
every track the artist is credited on, as the main artist or a featured one.
A `genre` entry matches every track of an album filed under that genre
(Deezer has genres per album, not per track; an album can have several).

**Switching entries off.** Every entry has `enabled`. `true` means the block
is in force. `false` keeps the entry on the list and ignores it, so a genre
that is only out of favour today can be switched off and on again without
being lost. Removing an entry deletes it.

```jsonc
BlockEntry {
  "kind": "track|artist|genre", "id": "116", "name": "Rap/Hip Hop",
  "enabled": true,                       // the block is in force
  "addedAt": "2026-12-02T10:00:00Z",
  "subtitle": "Daft Punk",               // a track's artist; left out when unknown
  "image": "https://cdn-images.dzcdn.net/images/misc/…/250x250-000000-80-0-0.jpg"
                                         // album cover, artist or genre picture; left out when unknown
}
BlockGenre { "id": "116", "name": "Rap/Hip Hop", "image": "https://cdn-images.dzcdn.net/…" }
Blocklist {
  "version": 1764669600000,              // equals PlayerState.blocklistVersion
  "entries": [BlockEntry],               // oldest first, at most 2000
  "skipped": false,                      // this change skipped the playing track
  "removed": 0                           // upcoming queue rows this change took out
}
BlockOptions {
  "track":   {"id": "3135556", "name": "…", "blocked": false},
  "artists": [{"id": "27", "name": "Daft Punk", "blocked": false}],   // main first, then featured
  "genres":  [{"id": "113", "name": "Dance", "blocked": true}],
  "genresKnown": true                    // false: the genres could not be looked up
}
```

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/blocklist` | | `Blocklist` |
| POST | `/api/blocklist` | `{"kind","id","name","subtitle","image","skip":true}` | `Blocklist`. Adds the entry; one that exists is switched back on (its `name`, `subtitle` and `image` are replaced when new ones are sent). `name` is optional (the id is shown then), 200 characters at most; so is `subtitle`. `image` is optional, 512 characters at most, and kept only when it is an `https` URL on Deezer's image hosts (`*.dzcdn.net`, `*.deezer.com`). `400` unknown kind, bad id, too long a field, or a full list |
| PATCH | `/api/blocklist/{kind}/{id}` | `{"enabled":bool}` | `Blocklist`; `404` unknown entry |
| DELETE | `/api/blocklist/{kind}/{id}` | | `Blocklist`; `404` unknown entry |
| PATCH | `/api/blocklist` | `{"enabled":bool,"kind":"genre"}` | `Blocklist`. Switches every entry of that kind; without `kind`, every entry |
| GET | `/api/blocklist/genres` | | `{"genres":[BlockGenre]}`: Deezer's genres to pick from, with their pictures. `502` when the list cannot be loaded and none is cached |
| GET | `/api/blocklist/options/{trackId}` | | `BlockOptions`: what could be blocked for that track |
| POST | `/api/blocklist/check` | `{"trackIds":["…"]}` (500 at most) | `{"blocked":["…"]}`: the ids among them that are blocked now |

- **Effect on the queue.** While the queue has an endless source, `POST`
  removes the upcoming rows the new entry matches (`removed`) and, when it
  matches the playing track, skips to the next one (`skipped`), as
  `POST /api/player/next` would; if nothing is left to skip to, a batch is
  fetched first. `"skip":false` in the body leaves the playing track alone (a
  client that plays the music itself sends it: the engine's track is not the
  one being heard). Switching an entry on (`PATCH`)
  removes upcoming rows and never skips. Rows already played stay. A finite
  queue is left alone: `skipped` is `false` and `removed` is `0`. Removing or
  switching off changes no queue; the tracks come back with later batches.
- **Changes are announced** through `blocklistVersion` in `PlayerState` (a
  `state` event). A client showing the list fetches it again when that
  number changes.
- **`options`** answers from what the engine already knows about the track
  (the queue, recent batches); otherwise it costs one track lookup, plus one
  album lookup for the genres when that album is not cached. It never fails
  on a lookup: `artists` may be empty and `genresKnown` `false`.
- **`check`** is for a player with a queue of its own (audio in the browser).
  It judges tracks by what the engine remembers from the lists it served; a
  track it has never seen is judged by its id alone.
- **Genre lookups.** One `GET https://api.deezer.com/album/{id}` (public, no
  credentials) per album not seen before, at most 4 at a time, cached in
  memory (4000 albums). They are made only while at least one genre entry is
  enabled. A batch waits at most 6 s for them; a track whose genres are not
  known by then, or whose lookup failed, is not filtered by genre.
- **Artwork.** `subtitle` and `image` are stored with the entry when it is
  added: what the body carries, else what the engine holds (the cover and
  artist of a track it played or queued, the picture of a genre from the
  genre list). What is still missing, and every entry of a list written
  before artwork was stored, is looked up in the background after the list
  is read (`GET https://api.deezer.com/track/{id}`, `/artist/{id}`,
  `/genre/{id}`; a genre on the genre list needs no call of its own), 10
  entries per pass, 3 at a time, 2 s between passes, and saved to the file;
  `blocklistVersion` changes then. A lookup that answers without a picture is
  not repeated; one that fails is tried again after 10 minutes at the
  earliest. Old files load as they are.
- **Genre list.** `GET /api/blocklist/genres` reads
  `GET https://api.deezer.com/genre` (public) once and keeps it 12 hours; the
  "All" pseudo-genre is left out. When Deezer cannot be reached the last list
  is served. Names come in the language Deezer picks for this computer.
- **Who may call it.** The host only, every route (the owner's decision): a
  `control` token gets `403 forbidden_scope` and a joined device
  `403 forbidden_for_devices`. The web app hides the list on a joined
  device.
- Every route needs a Deezer session (`401` otherwise).

### Versions (which recording of a song)

Per song, which recording Flow and the mixes send: "prefer this version",
"prefer the original" (a recording picked from a list), or "no covers of
this song". Like the Not for me list it is OpenDeezer's own, stored on this
computer per Deezer user (`<config dir>/versions-<user id>.json`, written
atomically), never written to the Deezer account. It applies where the Not
for me list applies (the endless sources and `GET /api/flow`,
`/api/mix/...`), right after it; never to what the listener picks, and the
seed of a track mix always plays as it is.

**Detection.** Deezer does not link the recordings of a song (every cover and
every version has its own ISRC). The engine compares:

- the *song key*: the title lowercased, accents folded, punctuation dropped,
  bracketed parts (`(Live)`, `[2011 Remaster]`) and a dashed version suffix
  (`- Remastered 2009`, `- Live at …`) dropped, `feat. X` dropped;
- the *version label*: gw `VERSION` / REST `title_version`, else what the
  brackets and dashed suffix of the title say;
- the *songwriters*: the composer, author and lyricist roles of gw
  `SNG_CONTRIBUTORS`, when Deezer files them ("Traditional", "Unknown" and
  the like are ignored).

Two recordings are a **cover** (high confidence) when their keys match, their
main artists differ and they share a songwriter; a **version** (medium) when
their keys match, the main artist is the same and the labels differ. The
title alone never links two tracks, and generic titles ("Intro",
"Interlude 2", anything under three characters) are never linked. Without
songwriters only the version tier works: covers are not recognised, and a
`noCovers` entry drops nothing; an entry still links the artists it was made
with (the track's and the preferred recording's).

```jsonc
VersionEntry {
  "id": "3f9c0a1b2c3d4e5f",              // the entry's own id
  "songKey": "hallelujah", "title": "Hallelujah",
  "mode": "prefer|noCovers",
  "preferId": "3135556",                 // mode "prefer": the recording to play
  "composers": ["leonard cohen"],        // normalised; [] when Deezer filed none
  "enabled": true, "addedAt": "2026-12-02T10:00:00Z",
  "subtitle": "Leonard Cohen · Live",    // the preferred (or the source) recording; left out when unknown
  "image": "https://cdn-images.dzcdn.net/…"
}
Versions {
  "version": 1764669600000, "entries": [VersionEntry], "swapped": 0, "removed": 0,
  "replacement": VersionTrack,           // POST with "replace" only, left out when the track stays
  "replaced": true                       // left out when false
}
VersionTrack {
  "id", "title", "artistId", "artist", "album", "image", "durationMs",
  "version": "(Live)", "label": "live", "isrc": "…",
  "composers": ["Leonard Cohen"], "composersKnown": true,
  "relation": "cover|version|",          // to the asked track; "" = the same title, nothing more known
  "original": true                       // one of its artists is one of the song's songwriters
}
TrackVersions {
  "track": VersionTrack, "songKey": "hallelujah", "generic": false,
  "likely": "cover|version|",            // see below
  "original": VersionTrack|null,         // the songwriter's recording, when likely is "cover"
  "rule": VersionEntry|null,             // the entry about this song, on or off
  "candidates": [VersionTrack]|null,     // null with candidates=0
  "diagnostics": {
    "engine": VersionTrack|null,         // the track as the engine held it (what Flow sent)
    "songDataFields": ["ALB_ID", …],     // field names of the gw song.getData object
    "contributorsShape": "object|empty array|absent|other",
    "roles": {"composer": ["…"]},        // SNG_CONTRIBUTORS as read
    "lyricsId": "…", "searches": ["Leonard Cohen / Hallelujah"], "lookups": 1,
    "errors": []                         // failed lookups, redacted
  }
}
```

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/versions` | | `Versions` |
| POST | `/api/versions` | `{"trackId","mode","preferId","replace"}` (`mode`: `prefer` or `noCovers`; `replace` optional: `engine` or `answer`) | `Versions`. Sets the preference for the song of `trackId` (`preferId` absent: that track itself), switched on. An entry about the same song (same key, an artist or a songwriter in common) is replaced. `400` bad mode or id, `preferId` with `noCovers`, a `preferId` whose song key differs, or a full list (1000); `502` a track that cannot be read |
| PATCH | `/api/versions/{id}` | `{"enabled":bool}` | `Versions`; `404` unknown entry |
| DELETE | `/api/versions/{id}` | | `Versions` ("any version" again); `404` unknown entry |
| GET | `/api/tracks/{id}/versions` | `?candidates=0` | `TrackVersions`. Read-only. `502` when the track cannot be read at all |

- **prefer.** A recording of the song other than `preferId` (by an artist the
  entry names, or sharing a songwriter) is replaced by `preferId` at the same
  position. The preferred track is read once (gw `song.getData`) and kept in
  memory; when it cannot be read, or is on the Not for me list, the
  recording Deezer sent stays. A replacement already queued or queued
  recently is dropped by the refiller's dedupe, like any repeat.
- **noCovers.** Recordings of the song by other artists that share a
  songwriter are dropped. The artist the entry was made on, and a
  songwriter's own recordings, still play. Made on a cover (the track's
  `likely` would be `cover`, with an `original`: the same lookups and
  cache as `GET /api/tracks/{id}/versions?candidates=0`), the original's
  artist is the one kept instead, and the cover itself is dropped like the
  others; `subtitle` names the original's artist. When no original is
  found, the cover's artist is kept as before.
- **Songwriters on demand.** A recommended track whose song key is the key of
  an entry and that came without `SNG_CONTRIBUTORS` is read once with
  `song.getData` (kept, 1000 tracks); other tracks cost nothing.
- **Effect on the queue.** `POST` and switching on (`PATCH`) apply the entry
  to the upcoming rows of an endless queue: `swapped` rows got the preferred
  recording, `removed` rows went (covers, or a replacement already queued).
  The playing track and played rows stay; a finite queue is left alone.
- **Replacing the playing track (`replace`).** The Versions menu of the
  playing track sends it: `engine` when the engine plays the music,
  `answer` when the browser plays it itself or controls a Connect device.
  `replacement` is the recording the new entry
  plays instead of `trackId`: the preferred recording (`prefer` with a
  `preferId`), or the original (`noCovers` made on a cover); absent for
  "prefer this version", when the track stays, or when the replacement
  cannot be read or is on the Not for me list. With `engine`, when
  `trackId` is the engine's playing song, it is swapped in place
  (`replaced`): the queue row
  is replaced, so the rest of the queue, its order, its source (Flow keeps
  going) and the way back stay; this works in any queue, finite ones too.
  Playing, the new recording starts from 0:00; paused (or a restored
  session not started yet), it is shown paused at 0:00 and opens on the
  next play. The usual `state` and queue events follow (queue `version`
  changes), so every window and Connect controller follows. Nothing is
  swapped while the engine's player is stopped, plays an episode, plays
  something else by then, or while playback is routed to another device;
  `replacement` is still answered. With `answer` only `replacement` is
  answered: the web app swaps it in its own browser player, or on the
  controlled Connect device with `queue_add` (`next`), `queue_jump` and
  `queue_remove` (and `pause` when it was paused), one after the other. The
  upcoming rows of the engine's endless queue are then handled as above.
- **`GET /api/tracks/{id}/versions`** reads the track with `song.getData`.
  `likely` is `version` when it carries a version label, `cover` when it has
  songwriters, is not their own recording, and a search for a songwriter
  plus the title finds that songwriter's recording of the same key
  (at most 2 searches, cached per track). Without `candidates=0` it also
  searches the main artist plus the title and the title alone (public
  `GET https://api.deezer.com/search/track`), keeps results of the same key,
  and reads the songwriters of up to 8 results by other artists (4 at a
  time). Candidates come originals first, then covers, versions, and
  same-title results nothing more is known about (offered to pick by hand).
- **Who may call it.** The host only, every route: a `control` token gets
  `403 forbidden_scope` and a joined device `403 forbidden_for_devices`.
- Every route needs a Deezer session (`401` otherwise).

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
  "audioDevice": "",      // an id from /api/audio/devices; "" = system default
  "lyricsFallback": true, // look lyrics up on LRCLIB when Deezer has none or only unsynced ones (persisted; default on)
  "automix": false,       // blend consecutive tracks on the beat when their tempos can be matched (persisted; default off)
  "automixAvailable": true // read-only: false where the engine does not offer Automix (Android)
}
```

`PATCH /api/settings` validates the whole patch before applying any of it:
`quality` 0..2, `crossfadeMs` 0..12000, `mediaCacheMb` 0..1048576,
`downloadDir` an absolute path (relative paths are rejected; the path is
cleaned before it is stored) and `audioDevice` an id the device list knows.
`automix: true` is a `400` where `automixAvailable` is false.
`automixAvailable` itself is ignored in a patch.
Any invalid field is a `400` and nothing is changed. If a step fails while
applying (a config file cannot be written, the device cannot be opened) the
steps already done are undone, so a patch is applied completely or not at
all. It is refused with `401` while logged out, whatever fields it carries.

The audio device list, EQ and the player-level settings exist only once the
player has been created, which happens on the first login attempt; before
that they answer `401`.

#### Discord Rich Presence

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/discord` | | `{"enabled","configured"}` |
| PATCH | `/api/discord` | `{"enabled":bool}` (required) | `{"enabled","configured"}` |

While on, the engine shows the playing track on the owner's Discord profile
("Listening to …", album cover, an "Open in Deezer" button for Deezer
tracks) through the Discord client running on the same computer.

- `enabled` is the owner's switch. It is persisted in `discord.json` in the
  engine's config dir and is on when the file is missing; a file that exists
  but cannot be read or parsed counts as off. Off clears the
  presence within a second; on publishes the current track again.
- `configured` says whether a Discord application id is known: from
  `OPENDEEZER_DISCORD_APP_ID`, `discord-app-id.txt` in the config dir, or the
  id built into the engine. Without one nothing is published, whatever
  `enabled` says. The engine reads the id once, at its first login; a
  changed id applies from the next launch.

`PATCH` without `enabled` (or with a non-boolean) is a `400`. Both routes
work before login. They are for the desktop UI only: a joined device and an
integration token get `403`. An engine built without the presence answers
`501`.

#### Ambient lights

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/ambient` | | `AmbientStatus` |
| PATCH | `/api/ambient` | `{"enabled":bool}` (required) | `AmbientStatus` |

```jsonc
AmbientStatus {
  "enabled": false,   // the owner's switch (persisted in ambient.json; off when missing or damaged)
  "trackId": "3135556", // the track the inks belong to; "" while idle
  "inks": ["#ff5a36", "#3d39e0", "#ffb347"] // [] while off and until the first cover is read
}
```

While on, the engine reads the cover of the playing track and publishes its
three inks, the colours the web UI tints its background with (the same
algorithm, `internal/ambient`, a port of `gui/web/src/cover/inks.ts`), for a
home automation integration to put on the owner's lights. It fetches the
cover itself, so the colours do not depend on a window being open. On a track
change the previous inks stay until the new cover has been read, at most
1.5 s, then a cover that could not be read gets a fallback palette, as in the
UI: the colours change once per track. While off, no cover is fetched.
Only covers on Deezer's image hosts are downloaded (`https`, `*.dzcdn.net` or
`*.deezer.com`, no port, redirects held to the same rule, one download at a
time): the cover URL of a queue can come from a client, so any other cover
gets its fallback palette without a request.

The status is also pushed as the `ambient` event and is the `ambient` key of
`GET /api/state`. The desktop UI and a `control` token may read and switch
it (the Home Assistant integration mirrors the switch both ways); a joined
device gets `403`. `PATCH` without `enabled` is a `400`. An engine built
without it answers `501` and has no `ambient` in its events or state.

### Misc

| Method | Path | Response |
| --- | --- | --- |
| GET | `/api/version` | `{"version":"x.y.z"}` |
| GET | `/api/update` | `{"current","latest","hasUpdate","url","notes"}` |

### Session

| Method | Path | Who | Body | Response |
| --- | --- | --- | --- | --- |
| POST | `/api/sync/join` | public | `{"key":"...","name":"Juli's phone"}` (`name` optional) | `{"token","role":"device","expiresAt","label"}`; `401 invalid_key`, `429`, `409 too_many_sessions` |
| GET | `/api/session` | host, device, token | | `{"role","local"}`, plus `label` for a device and `tokenId`, `label`, `scopes`, `instanceId` for a token |
| DELETE | `/api/session` | host, device | | ends the caller's own session (the device leaves); `400` for the desktop UI, which has none |
| POST | `/api/sse-ticket` | host, device, token (`control`) | | `{"ticket","expiresAt"}`: single use, 30 s, for `GET /api/events?ticket=` |

### Joining from a phone (the link)

One feature lets phones in, one or many, all the same way. The desktop UI
shows a link and its QR code; opening it joins at once. There is no code to
type, no nickname and no approval step.

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/remote` | | `RemoteInfo` |
| POST | `/api/remote/sync` | `{"enabled":true,"addr":"192.168.1.20"}` (`addr` optional) | `RemoteInfo` |
| POST | `/api/remote/sync/regenerate` | | `RemoteInfo` with a new link; `409 sync_off` while it is off |
| POST | `/api/remote/lan` | `{"enabled":true,"addr":"192.168.1.20","keep":true}` (`addr`, `keep` optional) | `RemoteInfo` |
| GET | `/api/remote/sessions` | | `{"sessions":[{"id","role","label","createdAt","expiresAt","lastSeen","remoteIp","current"}]}` |
| DELETE | `/api/remote/sessions/{id}` | | `{"ok":true}`, `404` if unknown |
| DELETE | `/api/remote/sessions` | | `{"revoked":n}` (every device) |

All of these are for the desktop UI only (the host). A joined device gets
`403 forbidden_for_devices`, a token `403 forbidden_scope`.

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
  "sync":    {"enabled",
              "url": "http://192.168.1.20:7655/join#k=<key>",   // "" while off
              "qr":  "data:image/png;base64,..."},              // the same URL as a PNG; "" while off
  "devices": 1,           // joined devices
  "tokens": 0             // integration tokens
}
```

**The link and its key.**

- `POST /api/remote/sync {"enabled":true}` turns LAN access on if it is not
  (this is what turns it on for phones; it stays off by default) and draws
  the key: 32 bytes from the system's random source, 43 base64url
  characters. Calling it again while on keeps the key; with another `addr`
  it moves the listener (devices connected through the old address lose
  it).
- The key is in the URL fragment (`#k=`), which a browser never sends to a
  server, so it reaches no server log and no `Referer` (responses also carry
  `Referrer-Policy: no-referrer`). The page reads it, removes it from the
  address bar and the history at once, and posts it to `POST /api/sync/join`
  in the request body. The answer's `token` is the device's session; the key
  is not kept by the page.
- The server keeps the key in clear to draw the QR code again for the
  desktop UI (`GET /api/remote`, host only), and as a SHA-256 in the session
  store, which compares hashes in constant time. It is never logged.
- **Restarts.** While joining is on, the link and the joined devices are
  kept in `<config dir>/opendeezer/web-join.json` (mode 0600, replaced
  atomically through a temp file and a rename), so after a restart the same
  QR code and the same phones keep working:

  ```jsonc
  {
    "version": 1,
    "enabled": true,
    "key": "...",              // the join key, in clear
    "lanAddr": "192.168.1.20", // the address LAN access was on
    "devices": [
      {"id": "...", "role": "device", "createdAt": "...", "expiresAt": "...",
       "lastSeen": "...", "remoteIp": "...", "hash": "<sha-256 of the token>",
       "label": "Kitchen phone"}
    ]
  }
  ```

  The key is stored as it is, unlike session and integration tokens (only
  their SHA-256 is stored): the QR code has to be drawn from it again, and a
  hash cannot be turned back into a link. The file is readable by the owner's
  account only, like `arl.txt` next to it. A device keeps what was left of
  its 7 days; sessions that ran out while the app was closed are dropped when
  it starts. A new link rewrites the key and drops every device; switching
  joining off deletes the file; removing a device removes its entry. At
  startup, if joining was on, LAN access comes back the way it does with
  "keep LAN access on" (see below): on the stored address only, never on
  another one. If it cannot, the link stays on but nothing listens on the
  LAN, and `lan.restore` / `lan.error` say why.
- A wrong key and a link that was replaced or switched off get the same
  `401 {"error":"invalid_key"}`. Ten wrong keys from one address within
  5 minutes lock that address out of joining for 5 minutes (`429` with
  `Retry-After`).
- **A new link** (`POST /api/remote/sync/regenerate`) draws a new key. The
  old link stops working and every joined device is signed out. Both,
  because the owner asks for a new link when the old one got somewhere it
  should not have, and whoever holds a leaked link has most likely joined
  with it already: a new link that kept the sessions would undo nothing. To
  drop one device and keep the others, remove it from the list
  (`DELETE /api/remote/sessions/{id}`); it can join again with the link, so
  replace the link to keep it out. Integration tokens and the stream URLs
  they signed are not affected.
- **Off** (`{"enabled":false}`) drops the key and signs every device out. It
  also turns LAN access off, unless "keep LAN access on" is set (an
  integration needs the listener). `POST /api/remote/lan {"enabled":false}`
  switches the link off as well.
- Old links (`/remote#code=...`, `/join#code=...` of earlier versions) carry
  no key: the page shows that the link no longer works and sends nothing.
  `POST /api/pair` and everything under `/api/party` no longer exist: `401`
  for a caller without a session, `403` for a device, `404` for the host.

**Sessions.** A device session lasts 7 days and survives a restart of the
app (only its token's SHA-256 is stored, see "Restarts" above). At most 32 devices, and
4 sessions per address: a further join from an address ends its oldest
session. A session's `label` names the device. It is the `name` sent with
`POST /api/sync/join`, or else read off the `User-Agent` (`"Chrome on
Android"`, `"Unknown device"`); either way whitespace is collapsed, control
and format characters are dropped and it is cut to 40 characters. It is text
chosen by the device: escape it like any user input. `lastSeen` is the time
of the session's latest authenticated request (RFC 3339). Removing a device
closes its event streams and audio transfers and ends the stream URLs it
signed. `DELETE /api/remote/sessions` (every device) also replaces the key
that signs stream URLs, so those signed by tokens and by the desktop UI end
too: mint new ones.

#### Joined devices: what they may call

A device is the normal app for the music and nothing for the account. The
list is an allowlist enforced before any handler runs (`deviceRoutes` in
`internal/webhost/server.go`): a route that is not named is `403
{"error":"forbidden_for_devices"}`, including any route added later. A test
walks every registered route and checks both columns.

| | Routes |
| --- | --- |
| Allowed: session | `GET`/`DELETE /api/session`, `POST /api/sse-ticket`, `GET /api/events` |
| Allowed: state | `GET /api/state`, `/api/player`, `/api/queue`, `/api/now-playing`, `/api/auth/status`, `/api/version`, `/api/settings` (without `downloadDir` and `audioDevice`) |
| Allowed: transport | every `POST /api/player/*` (play, pause, resume, toggle, stop, next, prev, seek, volume, shuffle, repeat, sleep), `DELETE /api/player/sleep` |
| Allowed: queue | `PUT`/`DELETE /api/queue`, `POST /api/queue/add`, `remove`, `move`, `jump`, `more` |
| Allowed: search and browse | `GET /api/search`, `/api/search/podcasts`, `/api/home`, `/api/flow`, `/api/charts`, `/api/album/{id}`, `/api/playlist/{id}`, `/api/artist/{id}`, `/api/artist/{id}/top`, `/api/mix/track/{id}`, `/api/mix/artist/{id}`, `/api/podcast/{id}`, `/api/podcast/{id}/episodes`, `/api/podcasts/popular`, `latest`, `progress`, `marks`, `/api/lyrics/{id}`, `/api/track/{id}`, `/api/album/{id}/header`, `/api/playlist/{id}/header`, `/api/tracks/{id}/album-facts` |
| Allowed: saved mixes | `GET /api/mixes` (reduced: names, modes and lane labels; no profiles, seeds, suggestion or import), `PUT /api/mixes/{id}/mode` for the mix that plays (`409 mix_not_playing` otherwise; a device can start any mix, so this reaches the mode of every mix); see "Varied Flow (mixes)" |
| Allowed: library | `GET /api/library/tracks`, `track-ids`, `playlists`, `podcasts`; like and unlike (`PUT`/`DELETE /api/library/tracks/{id}`); follow and unfollow a show (`PUT`/`DELETE /api/library/podcasts/{id}`); add a track to a playlist (`PUT /api/playlists/{id}/tracks/{trackId}`) |
| Allowed: play on this phone | `GET`/`HEAD /api/stream/{trackId}`, `POST /api/stream-url` |
| Denied: account | `POST /api/auth/login`, `logout`, the sign-in window (`/api/auth/web-login`), Family profiles (`/api/auth/profiles`, `/api/auth/profile`) |
| Denied: settings | `PATCH /api/settings` (quality, download folder, audio device, ...), `GET`/`PATCH /api/eq`, `GET /api/audio/devices` |
| Denied: the computer | every `POST /api/downloads/*`, `GET /api/history`, `/api/history/stats` (the owner's listening log), `GET /api/update` |
| Denied: lasting library changes | create, rename, delete a playlist (`POST /api/playlists`, `PATCH`/`DELETE /api/playlists/{id}`), remove a track from one (`DELETE /api/playlists/{id}/tracks/{trackId}`), the "not for me" list (`/api/blocklist`, every method), the versions preferences (`/api/versions`, `GET /api/tracks/{id}/versions`), making, editing or deleting a saved mix and the profile labels (`POST /api/mixes`, `PUT`/`DELETE /api/mixes/{id}`, `PATCH /api/mixes/profiles/{id}`), private mode and the Spotify import (`/api/private`, `/api/spotify/import`), marking a podcast episode played or unplayed (`PUT`/`DELETE /api/podcasts/episodes/{id}/played`) |
| Denied: the door | everything under `/api/remote`: the link (its key), switching it on or off, a new link, the device list, LAN access, integration tokens |

The borderline choices: likes, podcast follows and playlist additions are
allowed because they are part of using the music and each is undone with one
tap; deleting or renaming playlists, removing tracks from them and editing
the "not for me" list are refused because a guest could lose the owner
something that cannot be brought back, or change what Flow plays from then
on. Saved mixes follow the same line: a device starts one and flips the
playing one between Comfy and Discover (one tap undoes it, and it changes
what plays now), but does not make, edit or delete one. Nothing a device can read contains the ARL or another account secret:
`GET /api/auth/status` carries the account's plan, as it does for a
`control` token (the account's name reads `Profile` for both, see the saved
mixes).

**Keep LAN access on.** `lan.keep` is a persisted setting, off by default.
While it is on, LAN access is turned on again when the app starts (the join
link only comes back if it was on, from `web-join.json`). It exists
because an integration token is durable and LAN access otherwise is not: an
integration would lose the player at every restart. Set it with
`POST /api/remote/lan` (`"enabled":true,"keep":true`; `"keep":false` clears
it and leaves LAN access on). Turning LAN access off clears it: what was
turned off stays off. The port is the one the app listens on (`--port`, or
`--lan-addr IP:PORT`); if that port is taken at startup the desktop app picks
a free one and the LAN URL changes with it.

What is remembered with `keep` is the address LAN access is on at that moment
(`lan.keepAddr`, the same value as `lan.host`), whether the request named an
`addr` or not; it is never empty. Moving the listener to another `addr`
while `keep` is on moves the remembered address too. At startup LAN access
comes back **only on that address**:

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

A join link that was on when the app closed brings LAN access back by the
same rules, on the address stored with it (`lanAddr` in `web-join.json`),
with `keep` off: `lan.keep` is `false` and `lan.restore` reports the same
states. Switching the link off, or turning LAN access off, removes what was
stored, so nothing comes back at the next start.

`addr` in the requests is optional and must be one of `lan.candidates` (this
machine's IPv4 addresses, the default first); use it when the default points
at the wrong network. The request `addr`, the candidates, `lan.host` and
`lan.keepAddr` are bare IPs; `lan.addr` in the response is the bound socket,
`ip:port`, and is not something to send back (with `--lan-addr 0.0.0.0` it is
`0.0.0.0:port`; read `lan.host` and `lan.port` instead of parsing `lan.url`).
Turning LAN access off closes the LAN listener and its connections, switches
the join link off, signs out every device and invalidates every signed
stream URL.

### Integration tokens

A long-lived credential for a program acting for the owner, such as a Home
Assistant integration. A program that plays the music itself (a DJ app) takes
`library` and `stream`: see [integrations/dj-apps.md](integrations/dj-apps.md). Managed by the desktop UI only (the implicit local
host): a joined device gets `403 forbidden_for_devices`, a token `403 forbidden_scope`.

| Method | Path | Body | Response |
| --- | --- | --- | --- |
| GET | `/api/remote/tokens` | | `{"tokens":[Token]}` |
| POST | `/api/remote/tokens` | `{"label":"Home Assistant","scopes":["control","stream"]}` (`label` optional; `scopes` required, at least one of `control`, `stream`, `library`) | `Token` plus `"token":"odt_..."`; `400` missing, empty or unknown scope, unknown field or no body, `409 too_many_tokens` (16) |
| DELETE | `/api/remote/tokens/{id}` | | `{"ok":true}`; `404 no_such_token` |

```jsonc
Token {"id":"9f2c41d07ab35e18","label":"Home Assistant","scopes":["control","stream"],
       "createdAt":"2026-12-02T10:00:00Z","lastSeen":null,   // lastSeen: RFC 3339 once used
       "connected":false}   // GET only: the token holds an event stream open right now
```

- **The secret** is `odt_` followed by 43 base64url characters (256 random
  bits). It is in the answer to `POST` and nowhere else, ever: the file keeps
  its SHA-256. `label` is cleaned like a device label (40 characters).
  `scopes` has no default: a body without it, with an empty list, or with a
  field the route does not know (a mistyped `scope`) is `400`, so a token
  never gets more than was asked for by name.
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
| `control` | `GET /api/session`, `POST /api/sse-ticket`, `GET /api/events`, `GET /api/state`, `/api/player`, `/api/queue`, `/api/now-playing`, `/api/auth/status`, `/api/settings`, `/api/version`, `/api/ambient`; `PATCH /api/ambient`; every `POST /api/player/*` and `DELETE /api/player/sleep`; `PUT`/`DELETE /api/queue`, `POST /api/queue/add`, `remove`, `move`, `jump`, `more`; `GET /api/search`, `/api/search/podcasts`, `/api/home`, `/api/flow`, `/api/charts`, `/api/album/{id}`, `/api/playlist/{id}`, `/api/artist/{id}`, `/api/artist/{id}/top`, `/api/mix/track/{id}`, `/api/mix/artist/{id}`, `/api/podcast/{id}`, `/api/podcast/{id}/episodes`, `/api/lyrics/{id}`, `/api/track/{id}`, `/api/album/{id}/header`, `/api/playlist/{id}/header`, `/api/tracks/{id}/album-facts`; `GET /api/library/tracks`, `/api/library/track-ids`, `/api/library/playlists`, `/api/library/podcasts`; `GET /api/podcasts/popular`, `/api/podcasts/latest`, `/api/podcasts/progress`, `/api/podcasts/marks`, `/api/podcasts/next-up` |
| `stream` | `GET /api/session`, `GET /api/now-playing`, `GET`/`HEAD /api/stream/{trackId}`, `POST /api/stream-url`, `GET /api/track/{id}` |
| `library` | read only, nothing of the player: `GET /api/session`, `/api/auth/status`, `/api/version`; `GET /api/search`, `/api/charts`, `/api/album/{id}`, `/api/playlist/{id}`, `/api/artist/{id}`, `/api/artist/{id}/top`, `/api/track/{id}`, `/api/album/{id}/header`, `/api/playlist/{id}/header`; `GET /api/library/tracks`, `/api/library/playlists`. Every one is also in `control` |
| none, ever | `POST /api/auth/login`, `logout`, the sign-in window, `GET /api/auth/profiles`, `POST /api/auth/profile`; `PATCH /api/settings`, `/api/eq`, `/api/audio/devices`; library writes (likes, playlists); the "not for me" list (`/api/blocklist`, every route and method); history; downloads; `/api/update`; everything under `/api/remote`; `DELETE /api/session`; `POST /api/sync/join` (public, a token is not needed there) |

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
  together with the URLs it signed, a joined device with the URLs it signed,
  the desktop UI; the URLs the desktop UI signed share one allowance). `HEAD`
  takes no slot. A transfer ends when the client disconnects, when it stops
  reading for 60 s, when the token or session behind it (or behind its signed
  URL) is revoked, and when the app closes.
- **Resolving is rationed.** Finding a track's file is calls to Deezer on the
  owner's account, so: a track that is not resolved yet costs the caller one
  unit of its lookup budget, on `GET` and on `HEAD` (10, refilled at one every
  2 s, per token with its URLs or per device; the desktop UI is not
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
id of the token (`t=`) or of the joined device's session (`s=`); a URL signed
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
  is revoked, and one signed by a joined device when that device's session
  ends (revoked, signed out, expired); a transfer in progress is cut too. The
  key is replaced, which ends every signed URL whoever signed it, when all
  devices are signed out (`DELETE /api/remote/sessions`) and when LAN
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
phone", or "This browser" when the page is not a joined device). It adds no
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
  Two transfers at most at a time, of the 4 a device may hold.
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

### Connect (your other devices)

"Connect to my other devices": the owner's OpenDeezer devices (the desktop
app, the Android app) signed in to the same Deezer user find each other on
the local network, show what each one plays, control each other and move
playback between them with the queue, the track and the position. The
protocol is `internal/connect`; the engine side is `corelib/webapp_connect.go`.

The switch is on by default: a signed-in user's devices start looking for
each other with no setup (on Windows the first run shows the firewall
prompt). `PATCH {"enabled":false}` turns it off, and that choice is stored and
kept; so is an explicit `true`. A `connect.json` written before this default
keeps an off only when it can tell it was chosen: it has a device group,
which only a running node creates. One with `"enabled":false` and no group
never ran Connect, and is now on.

Devices signed in to the same Deezer user pair by themselves, with no code
(`internal/connect/autopair.go`). The user id on the LAN is only a hint; the
proof goes through Deezer: both devices run the usual enrolment exchange
(fresh X25519 keys and nonces), each derives a one-time 32-byte tag bound to
both device ids, both keys and the nonces, writes it into a temporary
**private** playlist of its account, "OpenDeezer pairing (temporary)", and
sends only the playlist id. The other device reads that playlist with its own
session and accepts only when Deezer reports its own user id as the owner
(`PARENT_USER_ID`), the playlist is private and not collaborative, and the
description holds the expected device id and tag (constant-time compare).
The joiner writes first; the member reads that proof before it writes
anything, then sends the group secret and writes its own; the joiner uses
the secret only after the member's proof checked out. The account is written
at most once every 15 s and 6 times an hour, read at most 30 times an hour,
one call at a time; past that, automatic pairing pauses until the hour rolls
over (status `autoPaused: true`).
A device says "here" (its user tag and room id, on the LAN) only for 2
minutes after a start, a reset or a network change; afterwards it only
answers a newcomer that should join it. The "proof" and "done" datagrams
carry an HMAC under a key of the attempt. The playlists are deleted
when the attempt ends (paired, failed, after 60 s, cancelled, app closed),
and at start the engine deletes leftovers: its own, and any older than 10
minutes, recognised by the `odc2-pair` marker in the description. The ARL,
the session id and the tokens never go into a playlist, a datagram or a log.
When the proof cannot be made (Deezer unreachable, a device that is not
signed in to this account) nothing is paired and the attempt backs off for 10
minutes; pairing with the 6-digit code still works.

The Deezer calls it makes (gw-light, with the device's own session):
`playlist.create` `{"title","description","songs":[],"status":1}`,
`deezer.pagePlaylist` `{"playlist_id","lang":"en","header":true,"tab":0,"nb":0,"start":0}`,
`playlist.delete` `{"playlist_id"}`, and at start `deezer.pageProfile`
`{"user_id","tab":"playlists","nb","index"}` to find leftovers.

Every route below is the desktop UI's (role `host`): a phone that joined
through the link gets `403 forbidden_for_devices`, an integration token
`403 forbidden_scope`. An engine without Connect answers `501`. While the
feature is not running, the routes that need it answer `409 connect_off`.

| Route | Body | Answer |
| --- | --- | --- |
| `GET /api/connect` | | status |
| `PATCH /api/connect` | `{"enabled"?:bool,"name"?:string,"relay"?:string}` | status (`relay`: see below; an invalid address is `400`) |
| `POST /api/connect/reset` | | status (this device leaves its group) |
| `POST /api/connect/join` | | status (start pairing, this device asks) |
| `DELETE /api/connect/join` | | status (cancel) |
| `POST /api/connect/requests/{id}` | `{"code":"123456"}` | status (pair the device that shows that code) |
| `DELETE /api/connect/requests/{id}` | | status (refuse) |
| `POST /api/connect/devices/{id}/command` | `{"name":..., "args"?:{...}}` | `{"ok":true}` |
| `GET /api/connect/devices/{id}/queue` | | the `GET /api/queue` shape |
| `POST /api/connect/transfer` | `{"from":id,"to":id}` | status, once the target plays |
| `POST /api/connect/devices/{id}/invite` | | `{"enabled","url","qr","opened"}`: the device's join link (see below) |
| `GET /api/connect/devices/{id}/invite` | | the same, as it is now (changes nothing) |
| `DELETE /api/connect/devices/{id}/invite` | | the same, after closing the invite |

Device ids are 16 lower-case hex characters. The status:

```json
{
  "available": true, "enabled": true, "running": true, "error": "",
  "device": {"id": "0123456789abcdef", "name": "Desk", "kind": "desktop"},
  "devices": [
    {"id": "0123456789abcdef", "name": "Desk", "kind": "desktop", "version": "3.x", "self": true, "online": true, "state": null},
    {"id": "fedcba9876543210", "name": "Pixel", "kind": "phone", "version": "3.x", "self": false, "online": true,
     "state": {"status": "playing", "positionMs": 61000, "atMs": 0, "durationMs": 214000, "volume": 0.8,
               "repeat": "off", "shuffle": false, "kind": "track", "track": {"id": "1", "name": "..."},
               "queueIndex": 4, "queueLength": 30, "queueVersion": 12, "sourceKind": "flow",
               "formatLabel": "FLAC · lossless"}}
  ],
  "join": {"state": "idle"},
  "requests": [],
  "active": "fedcba9876543210"
}
```

`error` is `signed_out` or `network` when the switch is on but nothing runs.
`active` is the device that holds the group's one session (see "One player"
below): the one that plays, else the one that played last; absent when no
device has played since they met. A device's `state.activeAt` is its claim.
`autoPaused` is set while automatic pairing is paused for a while (too many
attempts in the last hour); pairing with a code still works.
A device's `online` is false while it has been quiet for a few seconds and
its link is being rebuilt; it stays listed until it has been gone for 40 s.
A playing device's `positionMs` is moved on by the time since its state
arrived. `join.state` is `idle | searching | code | joined | failed`
(`reason`: `denied | timeout | error`); in `code` it carries the 6 digits to
type on `peerName`. `join.auto` is set for an automatic pairing, which never
carries a code (and ends in `idle`, not `failed`, when it does not succeed). `requests` are devices that wait for their code to be
typed here.
`relay` is the relay address the owner set (`""`: the local network only),
stored normalized (`connect.example.com` becomes `wss://connect.example.com/v1`).
`relayState` is `off | connecting | connected | error` (`relayError`: `url`,
`dial`, `auth`, `denied`, `full`, `closed`, `replaced`) and `relayPeers` the
other devices of the group on the relay now. `relayRoomKey` (while running) is
the public key of the group's room on a relay (hex), for a relay that admits
listed rooms only. It is not secret, and it changes with the group. Plain
`ws://` is accepted only for a local or private address. A new address applies within seconds,
without a restart. The address is typed once: a device shares its relay
setting, with the time it was set, in its `hello` to the group (sealed with
the group's key, so never to an unpaired device; again every 30 s), and a
device whose own setting is older (or none) adopts and stores it. Clearing it
spreads the same way. At the same time, an address wins over none.

Commands: `play` (a `PlayRequest`), `pause`, `resume`, `toggle`, `stop`,
`next`, `prev`, `seek` `{"positionMs"}`, `volume` `{"volume"}`, `shuffle`
`{"on"}`, `repeat` `{"mode"}`, `queue_set` `{"tracks","index"}`, `queue_add`
(a `QueueAddRequest`), `queue_remove` `{"index"}`, `queue_move`
`{"from","to"}`, `queue_jump` `{"index"}`, `queue_clear`, `queue_more`. The
receiving device checks the arguments as its own route of the same name.
Errors from another device: `502` with `device_bad_request`,
`device_unsupported`, `device_busy`, `device_nothing_playing`,
`device_not_ready` or `device_failed`; `504 device_timeout`; `404
unknown_device`; `400 wrong_code`.

**Inviting friends** (`invite`): the owner's phone asks a device of the group
(usually the computer that plays) for its join link, to show its QR code to
friends on the same Wi-Fi. The device switches joining on exactly as
`POST /api/remote/sync` `{"enabled":true}` does (LAN access included) when it
is off, and answers `url` (`http://<lan address>:<port>/join#k=<key>`) and
`qr` (that URL as a PNG data URL). Friends who scan it join with the ordinary
device role and its allowlist: there is no other role. `opened` says the
invite turned joining on; `DELETE` turns off only what the invite turned on
(joining, and LAN access unless "keep LAN access on" is set), signing out the
devices that joined, and leaves a link the owner switched on himself as it
is. The owner switching joining or LAN access by hand afterwards makes it
his, and so do a new link and signing out: closing the invite then changes
nothing. The memory is kept with the link in `web-join.json` (`inviteSync`,
`inviteLan`), so an invite still closes after a restart of the device. When
`DELETE` answers `enabled: true`, joining stays on because the owner switched
it on there (Remote on that device turns it off). `GET` reads the invite
without changing it, for the phone to find an invite still open after it
restarted. `{id}` may be this device. A device that cannot open the invite
answers `502 device_no_lan_address` (no network address: not on Wi-Fi),
`device_lan_listen_failed` (the port is taken) or `device_failed`; one that
predates invites answers `502 device_unsupported`. The link travels sealed
with the group's key, like every Connect frame.

**A hand-over** (`transfer`): the target asks the source for its session (the
`resume-<user id>.json` format: queue rows, cursor, endless source such as
Flow, shuffle, repeat, item, position, and whether it plays), loads it the way
a restart does and starts it at the position. Only once its stream plays does
it tell everybody (`transfer_done`), and only then does the source stop,
keeping its queue paused at the position. If the target fails, the source
plays on.

**One player.** The devices of a group share one session, as with Spotify
Connect: one plays it, the others show it and act on it. A device's state
carries `activeAt`, the time it last started playback (Unix ms), and at least
one more than any `activeAt` it had heard of then, so a start always beats
the starts it knew of whatever the clocks say. A device that plays and hears
of another that plays with a later `activeAt` (equal: the larger device id)
stops, keeping its queue paused: two devices never play at once for longer
than a state takes to arrive. A device that is still loading does not stop
the one that plays (a failed hand-over leaves the music where it was), and a
device shown offline is not listened to: cut off, a device keeps playing,
and when the link is back the older start stops. While another online device
holds the session and nothing plays here, `POST /api/player/resume` and
`/toggle` act on the session where it is: they are sent to that device as its
`resume` or `toggle` (a resume is a new start there, with a new `activeAt`);
only when it cannot be reached does this device resume its own queue.
`POST /api/queue/add` (add and play next, from this device's UI or a phone
that joined it) is sent to that device as its `queue_add` in the same case,
so guests who joined an idle computer add to what plays. When that device is
shown offline the addition is refused (`409 device_offline`) rather than
queued where nobody listens; when it does not answer, `504 device_timeout` or
`device_unreachable`; when it answers that it is not signed in, the addition
is made here. The
device's system media controls (the media notification, the lock screen, a
headset button) instead bring the session here (a hand-over) and play it, also
when it was paused there. A peer's `resume` command plays what the receiving
device has. A state also carries `seq`, which numbers the sender's reads of
its player within one run: a state older than the one held (a state message
overtaken by a command's answer) is dropped.

**Off means closed.** With the switch off nothing listens. On, the device
opens a UDP socket on port 7656 (rendezvous, multicast group
239.255.42.99, broadcast and `peers.txt` hosts) and a TCP listener on a port
the system picks; both accept only private, link-local, loopback and
100.64/10 peers.

#### The protocol (for a relay)

Each Deezer user id has its own group secret K (32 random bytes), kept in
`connect.json` in the config directory (0600; on Android the app's private
directory). A Family profile is a user id of its own, so a group of its own.
HKDF-SHA256 (salt `opendeezer-connect-v2`) expands K into the room id
(info `room`, 16 bytes, public), an authentication key (info `auth`, for
proving membership to a relay with `HMAC(auth, "room-proof" || challenge)`)
and the encryption key (info `enc`).

A frame is

```
magic "ODC2" (4) | version 1 (1) | room (16) | sender (8) | to (8) | session (8) | counter (8) | ciphertext+tag
```

sealed with XChaCha20-Poly1305 under the encryption key; the 61-byte header
is the additional data and the nonce is `sender || session || counter`. `to`
is zero for everybody. `session` is drawn at random each time a device starts
Connect and `counter` only grows, so a nonce is never used twice. A receiver
keeps per sender a 64-frame sliding replay window per session and remembers
the last 16 sessions it saw. Requests that make a device act also carry the
receiver's session (`for`), so nothing recorded before a restart can be
played back to it. A relay sees the room, sender, recipient and counters, and
nothing else: it forwards frames by room and `to`.

On the LAN a frame travels on a TCP connection as a 4-byte big-endian length
and the frame; the first frame of a connection must authenticate or the
connection is closed. A device announces itself every 5 s with a 31-byte
beacon `"ODC2B" | room (16) | sender (8) | tcp port (2)`.

**Over a relay** (`cmd/odrelay`, protocol in `internal/relay/proto.go`) a
device keeps one WebSocket to `wss://<relay>/v1`. It joins its group's room by
signing the relay's 32-byte challenge, bound to the relay's host name, with an
Ed25519 key whose seed is HKDF-SHA256(K, salt `opendeezer-connect-v2`, info
`relay-auth`). The room is
`SHA-256("odrelay-room-v1\0" || public key)`, so the relay checks membership
without holding anything that grants it. Frames then travel as binary
messages `to (8) | piece` and come back as `from (8) | piece`, where a piece is
`frame id (4) | frame length (4) | offset (4) | up to 128 KiB of the frame`.
The receiving device puts the pieces back together, and frames are still
sealed as above. A directed frame goes over the LAN when the peer was heard there in the
last 25 s, and over the relay otherwise. A frame for everybody goes over the
LAN, and over the relay as well while a device on the relay is not heard on
the LAN. Pairing never uses the relay.

Inside, a frame is one JSON message `{"t": type, "id"?, "re"?, "for"?, ...}`:
`hello` `{name,kind,version}` (+ `state`), `bye`, `state` (on change and
every 5 s while playing, 15 s otherwise), `command` `{name,args}` answered
with `ack` or `error` (the ack of `invite_get`, `invite_status` and `invite_close` carries
`result`, the invite above; no other ack has it, and a device that predates
it ignores the key), `queue_get`/`queue`, `transfer_get`/`transfer`
`{session,playing}`, `transfer_done` `{from,to,ok,reason}`.

**Pairing** uses datagrams prefixed `"ODC2E"` on the rendezvous port,
carrying JSON. `u` is `HMAC-SHA256("opendeezer-connect-uid", user id)`
truncated to 16 bytes, so the account id is not sent in clear:

```
new device → all     req     {u, j, c = SHA-256(pubJ || rJ), n, d}
member → new device  offer   {u, j, m, p = pubM, n, d}
new device → member  reveal  {u, j, m, p = pubJ, r = rJ}
member → new device  grant   {u, j, m, x = nonce || XChaCha20-Poly1305(K)}   or deny
```

Keys are X25519, drawn per attempt. Both sides derive with HKDF-SHA256 over
the shared secret, salted with a hash of the transcript, the 6-digit code
(info `sas`) and the key that seals the grant (info `grant`). The new device
commits to its key before it sees the member's, so a device in the middle
matches the code with probability one in a million, and the member allows one
try: a wrong code refuses the request.

## Static files

With `--web-dir`, every `GET`/`HEAD` outside `/api` is served from the bundle:
a regular file if the path names one, `index.html` for any other path without
a file extension (client-side routes such as `/join`), `404`
otherwise. Directories are never listed, and paths with `..`, empty segments,
backslashes or encoded separators are `400`. Never served (`404`), compared
case-insensitively: anything under `api`, dot files, and names with a segment
that contains `~` or `:` or ends in a dot or a space (Windows short names,
alternate data streams, and spellings NTFS maps onto another name). Every
response forbids framing.
`index.html` is sent with `Cache-Control: no-cache`, `assets/*` with
`public, max-age=31536000, immutable`, other files with `max-age=300`.

## Events: `GET /api/events`

`text/event-stream`, for the host, joined devices and integration tokens with the `control`
scope. Every client first gets a ticket
(`POST /api/sse-ticket`) and opens `/api/events?ticket=...`; without one the
desktop UI gets `403 client_header_required` and a LAN client `401`. A client
that can set headers (not a browser's `EventSource`) may send its client
header or session token instead. The stream closes when the device's session
ends. At most 64 streams are open at once, of which remote callers (joined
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
| `ambient` | `AmbientStatus` | the ambient lights switch or the inks changed (engines with the switch only) |
| `connect` | `ConnectStatus` (`GET /api/connect`) | a device appeared, left, went offline or reported its player; the desktop UI's own streams only (never a joined device's or a token's) |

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
{ "auth": AuthStatus, "queue": {"version","index","tracks","source"}, "state": PlayerState,
  "ambient": AmbientStatus }   // ambient: engines with the ambient lights switch only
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
- **Automix.** Off by default, and while it is off nothing below happens.
  With `automix` on, when the current track has 90 s left and the next track
  is preloaded, the adapter decodes the last 45 s of the current track and
  the first 45 s of the next one, off the audio thread, and looks for the
  tempo and the beats of both. If both have a steady beat where they meet and
  the tempos are within 6 % of each other (or of half or double), the two
  tracks overlap for about 8 to 10 s at the end of the current one: the
  overlap starts on a beat, the next track comes in on one of its own beats
  at the matching speed, bass is taken from one track at a time, and the
  speed returns to normal over 4 s once the overlap is over. Queue,
  now-playing, history and play reporting then move on exactly as for a
  gapless transition.

  In every other case the ordinary transition applies and nothing is said
  about it: no steady beat or tempos too far apart, a podcast episode or a
  30 s preview on either side, a track shorter than 60 s, a position that is
  not known to the sample (an MP3 that was seeked while still downloading),
  the end-of-track sleep timer, a remote device playing, or too little time
  left. `crossfadeMs > 0` takes precedence: with a crossfade set, Automix
  does nothing. It needs `gapless` on, since it works on the preloaded
  track, and like the preload it does not apply under `shuffle` or
  `repeat: one`. A pause, a stop, a queue edit, a skip, a track change or
  switching the setting off cancels the work in flight and the planned
  transition; a seek cancels it too, and it is planned again if enough of
  the track is left (a plan is set at most 4 times for one pair of tracks).
  Once the overlap is playing it is only cut by switching the setting off,
  a stop, a pause, a seek, a track change or a queue edit. Not offered on
  Android (`automixAvailable` is false).

The library build (c-archive / c-shared) is unchanged: there these hooks
compile to nothing, and the native frontends keep reporting and preloading
themselves.

### Session resume

The queue survives a restart of the app (desktop, Android, `--serve`). No
endpoint and no field was added for it: it shows in `PlayerState` and
`GET /api/queue` as described here.

- **What is saved:** the queue's tracks (at most 600, the rows around the
  cursor), the cursor, the endless source, `shuffle` and `repeat`, the
  now-playing item with its kind (`track` or `episode`) and its position.
  One file per Deezer user, `resume-<user id>.json` in the config directory,
  written atomically. On a Family plan the id is the active profile's, so
  each profile has its own queue.
- **When:** about a second after any state change, every 10 s while
  something plays, and at once when the app closes (window closed, SIGINT /
  SIGTERM, the Android app going to the background). A process that is
  killed loses at most the last 10 s of the position.
- **Restore:** when a login (or a profile switch) completes and the engine
  queue is empty, that user's saved session is loaded. Nothing plays by
  itself: `state` is `"paused"`, `positionMs` is the saved position and
  `durationMs` the track's, `track`, `kind`, `queueIndex`, `queueLength` and
  `queueSource` are set. No stream is open yet (`format` is empty).
  `resume` or `toggle` opens the stream and starts at the saved position;
  `seek` before that only moves the position; `play`, `next`, `prev` and a
  queue jump behave as always and end the restored state. `stop` and
  `DELETE /api/queue` drop it.
- A restored endless queue is refilled like any other. The "not for me"
  list is not applied to the restored rows, only to refills. The shuffle
  order is not saved: a restored shuffled queue starts a new cycle at the
  saved track.
- **Not restored:** after a logout (the file is deleted), for another user
  id, while playback is routed to a Connect device (nothing is saved then
  either), and from a file that is corrupt or of another format version
  (ignored, then overwritten).
- The control API (`/status`, port 7654) does not show the restored item as
  paused, it reports `stopped` with the track; its play/pause starts it at
  the saved position all the same.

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
  `mediaCacheMb`, `downloadDir`, `lyricsFallback` and `automix`. Quality, volume, ReplayGain, gapless,
  crossfade, output device, shuffle and repeat reset when the process restarts
  (the native frontends persist those themselves).
- **Gapless and crossfade:** not under `shuffle` or `repeat: one` (see
  Playback behaviour).
- **Automix:** web engine only, and not on Android. It does not detect bars
  or phrases, only beats, so the two tracks can meet on different beats of
  the bar. It does not look at key. Tracks that fade out are blended over
  their fade.
- **Play reporting:** a listen is reported when a track starts, as the native
  GUIs do; there is no end-of-track or listened-duration report. Episodes are
  not reported. Listens always land in the local history.
- **Remote control:** phones join with the link (see "Joining from a
  phone"). Not exposed here: OpenDeezer Connect (casting to another
  OpenDeezer instance) and the older remote-control API in
  `internal/control`. There is no shared-queue voting (the former party
  mode): every joined device edits the one queue directly.
- **Resume after restart:** the queue and position are not restored.
- **Audio stream:** tracks only (no podcast episodes); the original file, no
  transcoding, no ReplayGain, EQ or crossfade; no listen reported; not served
  from the media cache, so it needs the network even for a track cached for
  offline playback.

Available and exposed: sleep timer, crossfade and gapless settings,
ReplayGain, 10-band EQ with presets and mono downmix, output device selection,
quality selection, synced lyrics, local history and stats, track/artist mixes.
