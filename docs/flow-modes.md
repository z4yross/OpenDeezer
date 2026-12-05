# Flow modes: Comfy and Discover

Every mix (see "Varied Flow" in `web-api.md`) has a **mode**:

- **Discover** (the default, and what every mix saved before this feature
  gets): the lanes play what Deezer sends, as before, minus what the listener
  already keeps, so a Discover mix really discovers.
- **Comfy**: the lanes play mostly what the listener knows and likes. About
  85% of a Comfy lane is familiar artists and tracks, about 15% is
  "adjacent" artists (related to the artists the listener likes most), and
  nothing is totally unknown.

The mode is stored in the mix (`"mode":"comfy"|"discover"`, absent =
discover). The Flow screen shows a Comfy / Discover switch while a mix plays;
it saves the mode in that mix and the queue follows within a refill. The mix
editor shows and edits it too.

This document is the design. Code: `internal/flowmix` (pure model, store,
judge), `corelib/webapp_flowtaste.go` (signals from Deezer, caches, lane
fetching per mode), `corelib/webapp_flowlanes.go` (the run).

## Constraint: no recent history

Recent listening history is **not** a signal. The listener has been hearing
many unfamiliar songs since Flow started sending them, so what played lately
says little about taste. The model uses durable, explicit signals and, as a
modest correction, the plays and skips it records itself from the day this
ships (older history is never read).

## 1. Familiarity model (taste)

### Signals (what the Deezer client offers)

| Signal | Source | Used for |
| --- | --- | --- |
| Kept (liked) tracks | gw `favorite_song.getList` (`Client.Favorites`) | track known; artist points |
| Favorite artists | gw `deezer.pageProfile` tab `artists` (`Client.FavoriteArtists`, new) | artist points |
| Saved albums | gw `deezer.pageProfile` tab `albums` (`Client.FavoriteAlbums`, new) | artist points |
| Own playlists' tracks | gw `deezer.pageProfile` tab `playlists` + `playlist.getSongs` (first 10 playlists, 300 tracks each) | track known (weaker); artist points |
| Long-term top tracks | public REST `/user/{id}/charts/tracks` (`Client.UserTopTracks`, new) | track known; artist points |
| Mix seeds | the saved mixes' seeds lanes (artists and tracks) | artist points; track known |
| Not for me | the blocklist | hard filter (unchanged, `blockFilter`) |
| Related artists | public REST `/artist/{id}/related` (`Client.ArtistRelated`, new) | the "adjacent" set |

Limits of the API, said plainly:

- Deezer has **no long-term "top artists of all time"** for a user. The
  closest is REST `/user/{id}/charts/tracks`, which is public only for a
  public profile; for a private one it answers nothing or an error. It is
  used when it answers and skipped otherwise (best effort, its absence only
  makes the model a little thinner).
- The favorite-artist and saved-album tabs of `deezer.pageProfile` follow the
  community conventions for gw (the same call already lists playlists); they
  were not run against a live account in this change. A failure of any one
  signal is logged and the model is built from the others.
- The blocklist stays a filter applied before anything else; it is not
  folded into the scores (a blocked artist never reaches the judge).

### Scores

Each signal adds **points** to an artist (main artist of a track, by
`flowmix.ArtistKey`), each kind capped so no single list dominates:

| Signal | Points | Cap per artist |
| --- | --- | --- |
| Favorite artist | 3 | 3 |
| Mix seed artist | 2.5 | 2.5 |
| Kept track by the artist | 1 each | 4 |
| Saved album by the artist | 1.5 each | 3 |
| Long-term top track by the artist | 1 each | 3 |
| Own playlist track by the artist | 0.5 each | 2 |

Artist **affinity** = `1 − exp(−points / 2.5)`, in 0..1. A favorite artist
alone is 0.70; two Kept tracks 0.55; one Kept track 0.33; a single playlist
track 0.18.

Track **affinity**: Kept or seed track 1.0, long-term top track 0.8, own
playlist track 0.6, else 0. A track's familiarity is
`max(artist affinity, track affinity)`.

The **adjacent** set: the related artists (20 each) of the 20 artists with
the highest affinity, minus the artists that are already familiar; at most
400. The **Kept index** keeps the Kept tracks by artist (at most 5000
tracks) for the "known core" below.

### Cache

- Built per Deezer user (the session's, and each Family profile used by a
  profile lane: a profile's own Kept tracks and artists describe that
  profile's vibe). A profile lane judges with the union of the session's
  taste and the profile's (the higher affinity wins).
- Kept in memory and on disk (`<config dir>/flowtaste-<user id>.json`), so a
  restart has it at once. Rebuilt in the background when older than
  **6 hours** and when the mixes' seeds change. A Keep / un-Keep patches the
  taste at once (the track and its artist's points), without a rebuild, so a
  just-kept track leaves Discover immediately.
- `deezer.pageProfile` tab `playlists` lists the playlists on the profile,
  which may include followed ones and the Loved tracks playlist; both are
  explicit choices of the listener, and the per-artist cap keeps a double
  count small.
- Bounded: at most 8000 artists and 20000 tracks scored, 400 adjacent
  artists. Every Kept id is indexed (up to 100 000, far above any real
  library), so Discover leaves every Kept track out and un-Keep always
  works; only the tracks kept whole for the known core stop at 5000.
- A Keep made while a rebuild runs is applied again on top of the rebuilt
  taste (the rebuild may have read the Kept list before it), and the patched
  taste is saved.
- The file stores a signature of the seeds it was built with: a taste read
  back after the seeds were edited while the app was closed is rebuilt. Seed
  edits are built in once they have stayed the same for 30 s (an editing
  session is one rebuild).
- One build at a time per user, its requests paced (150 ms apart); a failed
  build is retried after a minute at the earliest.
- **Nothing ever waits for a taste**: not `POST /api/player/play`, not the
  refiller. A build runs in the background (started when a mix is switched
  to Comfy, created as Comfy, or played) and later refills use it once
  ready. Until then Discover plays without the taste filters, and a Comfy
  flow/profile lane plays its Flow as sent, 3 tracks a fetch (enough to keep
  playing, not a stock of unknown tracks that would outlive the wait).

## 2. Implicit feedback (from now on)

Every song played **from Flow or a mix** (the queue's source when it
started) that stops playing (natural end, skip, another pick) is reported to
a small local store, `<config dir>/flowfeedback-<user id>.json`, unless it is
off the record (private mode, a mix that does not learn): the same rule as
the listening history. Albums, playlists and searches say nothing of the
modes and are not recorded.

What counts is the audio **heard**, not the position reached: every seek
closes a stretch of listening (`noteSeek`), and the total is never more than
the time since the song started. A seek to the end then Next is a skip, not a
complete play.

| Heard | Event |
| --- | --- |
| under 2 s (a double tap on Next) | nothing at all |
| under 30 s | skip: −1 |
| 80% of its length (4 min when the length is unknown) | complete: +1 |
| anything between | neutral (only its play time is kept) |

- Scores are kept per track and per artist, with **exponential decay**,
  half-life **21 days**.
- Artist adjustment: `0.15 × clamp(score / 4, −1, 1)`, so at most ±0.15 on an
  affinity of 0..1. It nudges, it never decides alone.
- A track whose decayed score is −0.5 or lower (one fresh skip) is not sent
  again by either mode while it holds.
- Last play time per track drives the **cooldown** (section 4).
- Bounded: 5000 tracks, 2000 artists; the least recently touched go first.
  Written atomically within 5 s of an event, events batched (a crash loses at
  most the last 5 seconds).
- Episodes are not recorded (they say nothing of music taste).

Only events after this ships count: the store starts empty and the history
file is never read.

## 3. Candidate generation per lane and mode

### Comfy

- **seeds lane**: no radios, so no related artists. Each fetch takes the
  next 4 seeds (round robin): for a seed artist, its own top tracks (REST
  `/artist/{id}/top`, cached 6 h); for a seed track, the track itself and
  its artist's top tracks. 3 tracks per seed, picked from a window that moves
  on every round so successive rounds play deeper cuts, interleaved across
  the 4 seeds (A1 B1 C1 D1 A2 …) so the artist rule never chokes the lane.
- **flow / profile lanes**: the lane's Flow, kept only where familiarity is
  at or above the lane's threshold. Up to **3 Flow pages** are fetched per
  refill while fewer than 6 tracks passed. Then a **known core** from the
  lane's vibe: Kept tracks (at most 2 per artist, 4 in all) of the familiar
  artists that appeared in what the lane's Flow just sent, starting further
  along each artist's Kept tracks on every fetch, so the core moves on even
  before what it handed out has played. Finally adjacent
  tracks (artists in the adjacent set) up to the adjacent share of what was
  kept: 15% by default.
- Ranking inside a batch: familiarity + feedback, highest first.

### Discover

- Every lane fetches as before (Flow, a profile's Flow, smart radio and
  track mix).
- Out: tracks already Kept, tracks skipped lately (feedback), tracks on
  cooldown.
- Very familiar artists (affinity ≥ 0.8) are **down-weighted**: at most 20%
  of a batch, and ranked last.
- Ranking: novelty = `1 − 0.5 × affinity` + feedback adjustment, highest
  first (a stable sort, so Deezer's order holds between equals).
- The blocklist and the versions preference apply as before.

## 4. Re-ranking and diversity

The mixer is unchanged: weighted round-robin of the lanes, at most 3 in a row
from one lane, one artist at most once in any 10 tracks, a track handed out
once per run. On top of it:

- **Cooldown**: a track played (any play, recorded by the feedback store)
  within the last **72 hours** is not sent again. Relaxation lowers it.
- **Spread**: a Comfy seeds fetch spreads its tracks over 4 artists, and the
  known core takes at most 2 tracks per artist.
- The judge orders each batch; the mixer then hands tracks out in that order
  under its rules.

## 5. Cold start and thin data: relaxation

Each lane has a **relaxation level** 0..3, kept for the run:

| Level | Comfy familiarity threshold | Adjacent share | Cooldown | Discover |
| --- | --- | --- | --- | --- |
| 0 | 0.45 | 15% | 72 h | very familiar capped at 20%, Kept out |
| 1 | 0.30 | 20% | 72 h | no cap on very familiar |
| 2 | 0.15 | 25% | 48 h | as 1 |
| 3 | any known (> 0) | 30% | 24 h | Kept tracks allowed back |

- A fetch of a lane that adds fewer than 3 new tracks to it raises its level
  by one. One that adds 6 or more (half a full fetch: a Flow page and a Comfy
  seeds fetch bring about 12) lowers it by one, and so do 3 fetches in a row
  that add at least 3: a lane that is doing fine goes back to the strict
  rules. `Mixes.playing` reports each lane's level as `relax`.
- Even fully relaxed, a lane never replays a song heard in the last 24 h,
  and Discover only lets Kept tracks back when the lane is fully relaxed
  (dry fetch after fetch, or the whole mix dry).
- At level 2 and up, a Comfy flow/profile lane that still has too little
  takes up to 4 Kept tracks of any artist (the known core without the vibe),
  so a Comfy mix never runs dry while the listener keeps anything at all.
- When the whole mix hands nothing out for 3 refills in a row, every lane
  goes to level 3 and the mixer forgets what it handed out (as before).
- A taste with fewer than 10 familiar artists (a new account) starts every
  Comfy flow/profile lane at level 3 (from which it tightens as its fetches
  go well); a taste with no signal at all, or none built yet, lets a Comfy
  flow/profile lane play its Flow as sent, 3 tracks a fetch, minus skipped
  and cooled-down tracks, since nothing better can be known. The few
  unknown songs handed out this way before the taste is ready stay in the
  queue (they are not taken back when it arrives); only what is fetched
  afterwards is filtered.
- Nothing ever stops the mix: a lane that keeps nothing rests as before (the
  mixer's dry rule) and the other lanes play.

## 6. Switching modes

- `PUT /api/mixes/{id}` with `"mode"` changes it (the UI sends the whole mix,
  as for any edit). A `PUT` without `mode` keeps the stored mode, so older
  clients that do not know modes never flip a Comfy mix back.
- When the mix that plays changes mode, its run starts over at once, without
  waiting for anything: a new generation (fetches in flight for the old mode
  are dropped when they land, and a refill waiting on one hands out
  nothing), a new mixer, lanes back to level 0.
- Its upcoming queue rows are dropped by the refiller at the start of its
  next pass, under the refiller's lock: a refill of the old mode that was
  already appending finishes first, and its rows go too. The row the queue
  goes to next stays (the one `PeekNext` names, which may be preloaded; under
  shuffle nothing is preloaded and no row is kept), and the preload is left
  alone. Rows the listener added stay. The same pass then fills the queue in
  the new mode.
- The UI sends one mode request at a time per mix, the latest click last; a
  failed request puts back the engine's mode only if no later click changed
  the wish. The switch finds the playing mix by the queue's source id, never
  by name.

## 7. Constants

All in `internal/flowmix/judge.go`, `taste.go` and `feedback.go`, named as in
this document (`ComfyThresholds`, `AdjacentShares`, `TrackCooldowns`,
`FeedbackHalfLife`, `FeedbackWeight`, `ComfyMaxPages`, …). The engine's
bounds (taste wait, playlists read, top-tracks cache) are at the top of
`corelib/webapp_flowtaste.go`.

## 8. Known limits

- The favorite-artist and saved-album gw tabs and the REST top tracks were
  not run against a live account when this was written; each is optional.
- Comfy seeds lanes do not add album tracks of loved artists (only the seeds'
  own top tracks); the known core uses Kept tracks instead.
- The feedback counts a play cut short by picking something else as a skip,
  like one skipped with Next; its weight is capped for that reason.
- Feedback and cooldown start empty: the first days of Comfy may repeat a
  favorite already heard yesterday, since plays before this shipped are not
  read.
