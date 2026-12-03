# OpenDeezer for Home Assistant

A custom integration that connects Home Assistant to the OpenDeezer desktop
app over your home network. It does three things:

1. **Shows and controls the OpenDeezer player on your PC** as a media player:
   what is playing, cover art, position, volume, shuffle and repeat,
   play/pause/next/previous/seek, and starting a track, album, playlist, Flow
   or your liked tracks.
2. **Plays OpenDeezer music on your other speakers** (Cast, Sonos, DLNA and
   any other Home Assistant media player): browse your library in the media
   browser and pick a speaker, or use the `opendeezer.play_on` action in
   automations.
3. **Ambient lights**: while a switch is on, the colour lights you choose take
   the colours of the playing cover, the ones the app paints its background
   with, and go back to how they were when it is off.

Requires Home Assistant 2026.2 or newer and an OpenDeezer desktop build with
integration tokens (the routes `/api/remote/tokens` and `/api/stream-url`).

## Setup

### 1. On the PC, in OpenDeezer

1. Sign in to Deezer as usual.
2. Open **Remote** (the chip at the right of the top bar, or **Settings** →
   **Remote**; on a phone, **More** → **Remote**).
3. If the PC is on more than one network, pick the address your Home Assistant
   can reach. Then, in the section **Other apps**, switch **Keep network
   access on** on.
4. In the section **Other apps**, press **Connect Home Assistant**. A dialog
   shows three values, once: **Token**, **IP address** and **Port**. Copy all
   three now; the token cannot be shown again (remove the connection and make
   a new one if you lose it).
5. Leave **Keep network access on** switched on. Without it, network access
   goes off when the app closes and Home Assistant loses the connection until
   you switch it on again. With it, network access comes back on the same
   address every time the app starts.

If your build has no **Connect Home Assistant** button, run this on the PC
itself and use the `token` of the answer (network access still has to be on
for Home Assistant to connect):

```sh
curl -X POST http://127.0.0.1:7655/api/remote/tokens   -H "X-OpenDeezer-Client: 1" -H "Content-Type: application/json"   -d '{"label":"Home Assistant","scopes":["control","stream"]}'
```

Give the PC a fixed IP address (a DHCP reservation in your router). If it
changes anyway, use **Reconfigure** on the integration.

### 2. Install the integration

**Manual copy** (works today): copy the folder
`integrations/homeassistant/custom_components/opendeezer` into
`<config>/custom_components/opendeezer` of your Home Assistant and restart it.

**HACS**: HACS only installs from a repository that has `custom_components/`
at its root. This folder lives inside the OpenDeezer repository, so adding
that repository to HACS does not work. The contents of
`integrations/homeassistant/` are laid out as such a repository (`hacs.json`
included): publish them as a repository of their own (for example with
`git subtree split --prefix=integrations/homeassistant`), then add it in
HACS under *Custom repositories* with the type *Integration*.

### 3. Add it in Home Assistant

*Settings → Devices & services → Add integration → OpenDeezer*, then enter:

- **IP address**: the value from the dialog, for example `192.168.1.20`. It
  must be an IP address: OpenDeezer refuses host names such as `my-pc.local`.
- **Port**: the value from the dialog, `7655` unless you changed it.
- **Token**: the value from the dialog; it starts with `odt_`.

You get one device with one media player entity.

## Using it

### The PC player

The entity behaves like any media player. `media_player.play_media` accepts,
as `media_content_id`:

| Value | Plays |
| --- | --- |
| `track/3135556`, `album/302127`, `playlist/908622995` | that item |
| `artist/27` | the artist's top tracks |
| `mix/3135556` | the song radio of a track |
| `flow`, `liked`, `charts` | Flow, your liked tracks, the top tracks |
| `https://www.deezer.com/album/302127` | a link copied from Deezer |
| a bare id, with `media_content_type` `track`, `album`, `playlist` or `artist` | that item |

`enqueue: add` and `enqueue: next` add to the OpenDeezer queue; `play` and
`replace` both replace it. The PC player plays Deezer content only: it cannot
play a URL, a radio station or text-to-speech.

### Other speakers

- **Media browser**: *Media → OpenDeezer*, choose a speaker at the bottom
  right, tap a track.
- **A whole album or playlist**: the `opendeezer.play_on` action.

```yaml
action: opendeezer.play_on
data:
  entity_id: media_player.kitchen
  media_content_id: playlist/908622995
  shuffle: true
  limit: 50
```

`media_content_id` takes the same values as above. Other fields: `enqueue`
(`replace`, `play`, `next`, `add`), `limit` (default 50, at most 500),
`shuffle`, `send_url`, `config_entry_id` (only with more than one
OpenDeezer).

### Ambient lights

1. *Configure* on the integration and pick the **Ambient lights**: only
   lights that can show a colour are offered (colour modes hs, rgb, rgbw,
   rgbww or xy).
2. Turn on the switch **Ambient lights** of the OpenDeezer device, or the same
   switch in the app (**Settings** → **Account**, or the **Lights** chip in the
   top bar, which shows while Home Assistant is connected). Both are the same
   setting, kept by the app: switching one switches the other.

While it is on:

- OpenDeezer works out three colours from the cover of the playing track,
  the same ones its background shows, and the integration hands them out:
  the first light you picked gets the first colour, the second the second,
  the third the third, the fourth the first again, and so on.
- On a track change the lights fade to the new colours (**Colour transition**,
  2 seconds by default). They change at most once every 2 seconds; skipping
  through tracks quickly lands on the last one.
- A light that is off stays off, unless **Switch on lights that are off** is
  set.

Before the first colour, the integration saves the chosen lights as they are
(`scene.create` with `snapshot_entities`, a scene named
`scene.opendeezer_ambient_<entry id>`). A light that is unavailable then is
saved in a scene of its own (`..._2`, `..._3`) once it is back, before it gets
a colour; a light that could not be saved is never coloured. When the switch
goes off, the integration is unloaded, or OpenDeezer has not answered for two
minutes (the PC was shut down), those scenes are applied, so the lights go
back to their colour, brightness and on/off state, and then removed. When
OpenDeezer answers again with the switch still on, the lights follow again.
Changing the chosen lights while it is on puts the old ones back first; other
options apply with the next colours.

Limits: the saved state lives in memory. If Home Assistant restarts while
ambient lights are on, the lights are saved again as they are then (already
coloured), so switching off afterwards leaves them that way. The switch is
unavailable with an OpenDeezer version that does not have ambient lights.

### Options

*Configure* on the integration:

- **Stream quality** for other speakers: the player's own setting, MP3 128,
  MP3 320 or FLAC. Deezer caps it to what the account may play.
- **Stream address override**: see the first limit below.
- **Ambient lights**, **Switch on lights that are off**, **Colour
  transition**: see above.

## Limits you should know about

- **The speaker fetches the audio from the PC, not from Home Assistant.** The
  link it gets is `http://<PC address>:7655/api/stream/...`. The speaker must
  be able to reach that address: same network or a routed VLAN, and the
  Windows firewall must allow inbound connections to OpenDeezer. If Home
  Assistant runs on the PC itself and you entered `127.0.0.1`, set the
  *Stream address override* to the PC's LAN address, or speakers get a link
  they cannot open. The override is safe to use: OpenDeezer signs the path
  and query of a link, not its scheme, host or port, so the same link works
  on any address that reaches the PC. The PC must stay on with OpenDeezer running.
- **Plain HTTP.** Nothing between Home Assistant, the PC and the speakers is
  encrypted. The token crosses the network in clear text on every request.
  Use it on a network you trust, never on a public or shared one.
- **Stream links expire after 6 hours** and stop working earlier when
  OpenDeezer restarts, when network access is switched off, when the token is
  removed, or when all joined devices are removed at once. The integration
  makes a new link for every play and never reuses one. A link is made when a track is handed to
  the speaker, not when the speaker starts it. A queue that takes longer than
  6 hours to reach its last tracks stops there; that is why `play_on` has a
  `limit`. A track that is already playing finishes, but a speaker that
  reconnects or seeks after the expiry is refused.
- **Albums and playlists on other speakers are best effort.** Home
  Assistant's media sources answer one link per item, so the media browser
  can only send single tracks to a speaker. `play_on` sends a list track by
  track with `media_player.play_media` and `enqueue`. A speaker whose
  integration reports enqueue support (its `supported_features` include
  `MEDIA_ENQUEUE`) gets the whole list. A speaker that does not gets **the first track
  only**; the action's response says how many tracks each speaker received.
  How well a speaker keeps a queue of plain links is up to that speaker.
- **Long lists are sent gradually.** OpenDeezer rations how fast one token
  may look tracks up on Deezer (10 at once, then one every 2 seconds).
  `play_on` therefore sends the first 8 tracks immediately and the rest one
  every 2 seconds in the background; the action's response reports them as
  `tracks_pending`. A list of 50 is complete after about a minute and a half.
  A speaker that still asks faster than that gets "try again later" answers
  for some tracks; at most 4 speakers can stream from one token at a time.
- **No gapless playback and no crossfade** on other speakers; each track is a
  separate file. Track titles and covers on the speaker are passed along
  where the speaker's integration accepts them (`extra` metadata, as Cast
  does); elsewhere the speaker shows a bare stream.
- **The PC player and a speaker are independent players.** Music sent to a
  speaker does not show on the OpenDeezer entity, does not move the
  OpenDeezer queue, and pausing one does not pause the other. There is no
  synchronised multi-room playback.
- **Streams to other speakers are not reported to Deezer** as listens, so
  they do not count in your Deezer history or recommendations.
- **Free accounts** get 30 second previews.
- **Library**: liked tracks and your playlists. OpenDeezer does not expose
  saved albums, followed artists or Flow moods, so they are not in the
  browser. Albums are reachable through search, charts and artists.
- **Search** in the media browser is available on the OpenDeezer entity. For
  the media source it depends on your Home Assistant version supporting
  search in media sources.
- **No mute** (the API has none) and no source list.
- **No automatic discovery**: OpenDeezer does not announce itself on the
  network, so the address is typed in.
- With `send_url: true` the signed link is passed to
  `media_player.play_media` directly. Use it only for speakers that cannot
  play Home Assistant media sources: the link is then visible in the logbook
  and in traces until it expires.

## Security notes

- A token with `control` can drive playback and read your library and
  playlists, and switch the ambient lights; `stream` can fetch audio through
  your Deezer account. Neither can change other settings, sign the account in
  or out, or create other tokens.
- The token is stored in Home Assistant's config entry storage
  (`.storage/core.config_entries`), like any integration credential. It is
  redacted in diagnostics and never written to the log, and neither are
  stream links.
- Revoke the token in OpenDeezer if Home Assistant is retired or its storage
  leaks. Home Assistant then asks for a new one (reauthentication).
- Anyone who can read a stream link can fetch that one track until the link
  expires. Links are only handed to the speaker you chose.

## Troubleshooting

- *Could not reach OpenDeezer*: the app is not running, LAN access is off
  (it turns off on restart unless kept on), the address changed, or a
  firewall blocks the port.
- *OpenDeezer only accepts an IP address*: enter the numeric address.
- *Entity is idle and commands fail with "not signed in"*: sign in to Deezer
  in the desktop app. This is not a token problem.
- *The speaker stays silent*: open the stream address from another device on
  the speaker's network; if `http://<PC address>:7655/` does not load there,
  the speaker cannot reach it either.
- Download diagnostics from the integration page when reporting a problem.

## How it stays up to date

The integration listens to OpenDeezer's event stream (`/api/events`, one
single-use ticket per connection) and reconnects with a growing delay when it
drops. While the stream is down it polls `/api/state` every 5 seconds; while
it is up, once a minute as a safety net. The playback position is not written
every second: Home Assistant extrapolates it from the last anchor, which
moves on seek, pause, track change or drift.

## Brand images

`custom_components/opendeezer/brand/icon.png` is the OpenDeezer app icon at
256x256. A `logo.png` and dark variants can be added next to it.

## Development

```sh
pip install -r requirements-test.txt
pytest
ruff check . && ruff format --check .
```

Home Assistant does not import on Windows; run the tests on Linux, macOS,
WSL or in a container (`python:3.14-slim`). `api.py` has no Home Assistant
imports and is the only module that knows the wire format.
