/**
 * Synthetic demo data. Nothing here comes from Deezer or the Go engine.
 * Names match the approved sketches in .impeccable/mocks/decision/.
 */
import type {
  Album,
  Artist,
  ChartEntry,
  CoverId,
  DownloadItem,
  EqPreset,
  HistoryDay,
  Inks,
  KeepGoingItem,
  LatelyEntry,
  LyricLine,
  OutputDevice,
  Playlist,
  PodcastEpisode,
  PodcastShow,
  SentStation,
  Track,
} from './types';
import type { TrackVersions, VersionEntry, VersionTrack } from './versions';


/** Three inks per cover. Chosen from each cover's own shapes, kept bright enough for the ground. */
export const coverInks: Record<CoverId, Inks> = {
  c1: ['#ff5a36', '#ffb347', '#3d39e0'],
  c2: ['#2bb3a3', '#f3ead6', '#1f7f9c'],
  c3: ['#ff6b2c', '#f3ead6', '#5b57e8'],
  c4: ['#f6a5c6', '#1c8f6c', '#ffe9f2'],
  c5: ['#2f6fde', '#ffffff', '#e23d3d'],
  c6: ['#f2c230', '#e9e2cf', '#9a7a14'],
  c7: ['#12b89a', '#f3ead6', '#0e8c76'],
  c8: ['#3d39e0', '#f3ead6', '#ffb347'],
  c9: ['#c83e5a', '#ffe27a', '#7a2a78'],
};

/* ---------- artists ---------- */

export const artists: Artist[] = [
  { id: 'mara-okonjo', name: 'Mara Okonjo Quartet', cover: 'c1', keptTracks: 2, plays: 73, firstHeard: 'March 2021', closeTo: ['okabe-renn', 'lucia-ferran'] },
  { id: 'ines-varga', name: 'Ines Varga', cover: 'c4', keptTracks: 14, plays: 212, firstHeard: 'March 2021', closeTo: ['okabe-renn', 'lucia-ferran'] },
  { id: 'halden-line', name: 'The Halden Line', cover: 'c8', keptTracks: 6, plays: 96, firstHeard: 'June 2020', closeTo: ['dovetail-union', 'ines-varga'] },
  { id: 'lucia-ferran', name: 'Lucía Ferrán Trío', cover: 'c6', keptTracks: 0, plays: 3, firstHeard: 'today', closeTo: ['mara-okonjo', 'ines-varga'] },
  { id: 'okabe-renn', name: 'Okabe & Renn', cover: 'c7', keptTracks: 1, plays: 11, firstHeard: 'yesterday', closeTo: ['ines-varga', 'mara-okonjo'] },
  { id: 'dovetail-union', name: 'Dovetail Union', cover: 'c3', keptTracks: 3, plays: 58, firstHeard: 'January 2023', closeTo: ['halden-line'] },
];

/* ---------- tracks ---------- */

type TrackSeed = [id: string, title: string, duration: string, plays: number, cover?: CoverId, isNew?: boolean];

interface AlbumSeed {
  id: string;
  title: string;
  artistId: string;
  year: number;
  cover: CoverId;
  kept: boolean;
  format: string;
  catalogue?: string;
  playedSince?: string;
  tracks: TrackSeed[];
}

const albumSeeds: AlbumSeed[] = [
  {
    id: 'low-tide-sessions', title: 'Low Tide Sessions', artistId: 'mara-okonjo', year: 2019, cover: 'c1', kept: true,
    format: 'FLAC 16/44.1', catalogue: 'LTS 014', playedSince: 'March 2021',
    tracks: [
      ['low-water', 'Low Water', '5:02', 12],
      ['paper-boats', 'Paper Boats', '4:48', 19],
      ['harbour-lights', 'Harbour Lights', '6:12', 7],
      ['tin-whistle-morning', 'Tin Whistle Morning', '3:36', 4],
      ['ceilings', 'Ceilings', '5:44', 12],
      ['the-ferry-wall', 'The Ferry Wall', '4:20', 3],
      ['salt-line', 'Salt Line', '6:01', 2],
      ['night-crossing', 'Night Crossing', '7:15', 5],
      ['low-tide', 'Low Tide', '5:10', 9],
    ],
  },
  {
    id: 'salt-and-static', title: 'Salt & Static', artistId: 'ines-varga', year: 2022, cover: 'c2', kept: true,
    format: 'FLAC 16/44.1', playedSince: 'May 2022',
    tracks: [
      ['glasshouse', 'Glasshouse', '4:10', 41, 'c4'],
      ['second-winter', 'Second Winter', '3:44', 38],
      ['static', 'Static', '4:02', 17],
    ],
  },
  {
    id: 'glasshouse-ep', title: 'Glasshouse EP', artistId: 'ines-varga', year: 2020, cover: 'c4', kept: false,
    format: 'FLAC 16/44.1', playedSince: 'March 2021',
    tracks: [['open-windows', 'Open Windows', '3:58', 29]],
  },
  {
    id: 'minor-planets', title: 'Minor Planets', artistId: 'ines-varga', year: 2018, cover: 'c9', kept: true,
    format: 'FLAC 16/44.1', playedSince: 'April 2021',
    tracks: [['minor-planets-track', 'Minor Planets', '6:02', 22]],
  },
  {
    id: 'field-notes', title: 'Field Notes', artistId: 'ines-varga', year: 2016, cover: 'c7', kept: false,
    format: '320 kbps',
    tracks: [['field-notes-track', 'Field Notes', '4:33', 6]],
  },
  {
    id: 'marble-hour', title: 'Marble Hour', artistId: 'halden-line', year: 2021, cover: 'c8', kept: true,
    format: '320 kbps', playedSince: 'September 2021',
    tracks: [
      ['marble-hour-track', 'Marble Hour', '5:05', 26],
      ['ines', 'Ines', '5:20', 8],
    ],
  },
  {
    id: 'night-bus-north', title: 'Night Bus North', artistId: 'halden-line', year: 2017, cover: 'c5', kept: true,
    format: 'FLAC 16/44.1', playedSince: 'June 2020',
    tracks: [
      ['night-bus-north-track', 'Night Bus North', '3:57', 9],
      ['platform-4', 'Platform 4', '4:12', 5],
    ],
  },
  {
    id: 'ceniza', title: 'Ceniza', artistId: 'lucia-ferran', year: 2023, cover: 'c6', kept: true,
    format: 'FLAC 24/96',
    tracks: [
      ['ceniza-track', 'Ceniza', '5:31', 1, 'c6', true],
      ['sal-y-humo', 'Sal y Humo', '4:44', 0, 'c6', true],
    ],
  },
  {
    id: 'slow-cartography', title: 'Slow Cartography', artistId: 'okabe-renn', year: 2020, cover: 'c7', kept: true,
    format: 'FLAC 16/44.1',
    tracks: [
      ['slow-cartography-track', 'Slow Cartography', '7:02', 2, 'c7', true],
      ['meridian', 'Meridian', '5:48', 0, 'c7', true],
    ],
  },
  {
    id: 'after-hours-radio', title: 'After Hours Radio', artistId: 'dovetail-union', year: 2024, cover: 'c3', kept: true,
    format: 'FLAC 16/44.1', playedSince: 'January 2023',
    tracks: [
      ['after-hours-radio-track', 'After Hours Radio', '4:05', 14],
      ['tin-roof-radio', 'Tin Roof Radio', '4:26', 0, 'c3', true],
      ['quiet-engines', 'Quiet Engines', '3:21', 4, 'c9'],
      ['tin-roof', 'Tin Roof', '3:50', 3],
      ['cenit', 'Cenit', '4:15', 1],
    ],
  },
  {
    // Long names on purpose: a featuring credit, a version suffix and a long album title, to check how they fit.
    id: 'this-is-your-life', title: 'This Is Your Life: A Tribute to the Late-Night Ballrooms (Deluxe Edition, Remastered 2024)',
    artistId: 'dovetail-union', year: 2014, cover: 'c9', kept: false,
    format: 'FLAC 16/44.1',
    tracks: [
      ['rainbow-in-the-dark', 'Rainbow in the Dark (feat. Jason Christopher, Christian Martucci, Roy Mayorga, Satchel)', '4:16', 6],
      ['night-people', 'Night People - Remastered 2011', '4:12', 2],
    ],
  },
];

function seconds(clock: string): number {
  const [m, s] = clock.split(':').map(Number);
  return m * 60 + s;
}

const artistName = (id: string) => artists.find((a) => a.id === id)?.name ?? '';

const reasonOverrides: Record<string, { reason: string; reasonShort: string }> = {
  'harbour-lights': {
    reason: 'Sent by Flow. You kept two other tracks from this album and played them 31 times.',
    reasonShort: 'Sent because you kept Paper Boats',
  },
};

function reasonFor(seed: TrackSeed, album: AlbumSeed): { reason: string; reasonShort: string } {
  const [id, , , plays, , isNew] = seed;
  if (reasonOverrides[id]) return reasonOverrides[id];
  if (isNew) {
    return {
      reason: `Sent by Flow. New to you: you have not kept anything by ${artistName(album.artistId)} yet.`,
      reasonShort: `New to you, close to what you keep`,
    };
  }
  if (plays > 10) {
    return {
      reason: `Sent by Flow. You have played this ${plays} times and never skipped it.`,
      reasonShort: `Sent because you played it ${plays} times`,
    };
  }
  return {
    reason: `Sent by Flow. It sits close to ${album.title}, which you kept.`,
    reasonShort: `Sent because you kept ${album.title}`,
  };
}

export const tracks: Track[] = albumSeeds.flatMap((album) =>
  album.tracks.map((seed): Track => {
    const [id, title, duration, plays, cover, isNew] = seed;
    const coverId = cover ?? album.cover;
    return {
      id,
      title,
      artistId: album.artistId,
      artistName: artistName(album.artistId),
      albumId: album.id,
      albumTitle: album.title,
      duration: seconds(duration),
      cover: coverId,
      inks: coverInks[coverId],
      plays,
      isNew,
      ...reasonFor(seed, album),
    };
  }),
);

export const albums: Album[] = albumSeeds.map(({ tracks: seeds, ...album }) => ({
  ...album,
  artistName: artistName(album.artistId),
  inks: coverInks[album.cover],
  trackIds: seeds.map((s) => s[0]),
}));

/* ---------- queue, playlists, stations ---------- */

/** Flow as it stands when the app opens: the first entry is playing. */
export const flowQueue: string[] = [
  'harbour-lights',
  'rainbow-in-the-dark',
  'paper-boats',
  'ceniza-track',
  'night-bus-north-track',
  'glasshouse',
  'slow-cartography-track',
  'second-winter',
  'tin-roof-radio',
  'marble-hour-track',
  'quiet-engines',
  'after-hours-radio-track',
  'platform-4',
  'sal-y-humo',
  'tin-roof',
  'static',
];

/** Position (seconds) of the playing track when the app opens. */
export const initialPosition = 141;

/** Tracks the listener has kept at start-up. */
export const initialKept: string[] = ['paper-boats', 'ceilings', 'glasshouse', 'marble-hour-track', 'second-winter'];

export const playlists: Playlist[] = [
  { id: 'late-shift', title: 'Late shift', cover: 'c3', trackCount: 48, note: '31 of 48 left',
    trackIds: ['after-hours-radio-track', 'night-bus-north-track', 'quiet-engines', 'marble-hour-track', 'static', 'tin-roof'] },
  { id: 'this-is-ines-varga', title: 'This is Ines Varga', cover: 'c5', trackCount: 40, note: 'Playlist · 40',
    trackIds: ['glasshouse', 'second-winter', 'open-windows', 'minor-planets-track', 'static', 'field-notes-track'] },
  { id: 'ines-varga-mix', title: 'Ines Varga mix', cover: 'c3', trackCount: 30, note: 'Mix',
    trackIds: ['glasshouse', 'slow-cartography-track', 'ceniza-track', 'second-winter', 'meridian', 'open-windows'] },
  { id: 'sunday-slow', title: 'Sunday slow', cover: 'c2', trackCount: 22, note: '22 tracks',
    trackIds: ['low-water', 'salt-line', 'slow-cartography-track', 'second-winter'] },
  { id: 'road-north', title: 'Road north', cover: 'c8', trackCount: 35, note: '35 tracks',
    trackIds: ['night-bus-north-track', 'platform-4', 'marble-hour-track', 'ines'] },
];

export const keepGoing: KeepGoingItem[] = [
  { kind: 'album', id: 'low-tide-sessions', note: 'Album · track 3 of 9, at 2:21', noteShort: 'Track 3 of 9' },
  { kind: 'playlist', id: 'late-shift', note: 'Playlist · 31 of 48 left', noteShort: '31 of 48 left' },
  { kind: 'album', id: 'salt-and-static', note: 'Album · finished twice this week', noteShort: 'Album' },
];

export const stations: SentStation[] = [
  { id: 'flow', title: 'Flow', note: 'Playing now', noteShort: 'Playing now', background: '#ffffff', darkText: true, onMobile: true, trackIds: flowQueue },
  { id: 'calm', title: 'Calm', note: 'Slow, mostly instrumental', noteShort: 'Mostly instrumental', background: '#3d39e0', darkText: false, onMobile: true,
    trackIds: ['low-water', 'slow-cartography-track', 'salt-line', 'second-winter', 'meridian', 'low-tide'] },
  { id: 'focus', title: 'Focus', note: 'No lyrics, steady', noteShort: 'No lyrics, steady', background: '#ff5a36', darkText: true, onMobile: true,
    trackIds: ['marble-hour-track', 'ceilings', 'platform-4', 'night-crossing', 'tin-whistle-morning'] },
  { id: 'late-night', title: 'Late night', note: 'From what you play after 11', noteShort: 'After 11', background: '#7a2a78', darkText: false, onMobile: false,
    trackIds: ['after-hours-radio-track', 'night-bus-north-track', 'quiet-engines', 'static', 'minor-planets-track'] },
  { id: 'new-to-you', title: 'New to you', note: 'Only artists you have not heard', noteShort: 'Artists not heard yet', background: '#ffe27a', darkText: true, onMobile: true,
    trackIds: ['ceniza-track', 'slow-cartography-track', 'tin-roof-radio', 'sal-y-humo', 'meridian'] },
];

/** Mood chips in the Flow top bar. Station ids, plus one artist mix. */
export const flowMoods: { id: string; label: string }[] = [
  { id: 'flow', label: 'Flow' },
  { id: 'calm', label: 'Calm' },
  { id: 'focus', label: 'Focus' },
  { id: 'late-night', label: 'Late night' },
  { id: 'new-to-you', label: 'New to you' },
  { id: 'ines-varga-mix', label: 'Ines Varga mix' },
];

export const lately: LatelyEntry[] = [
  { trackId: 'glasshouse', note: 'kept · 20 min ago', noteShort: 'kept' },
  { trackId: 'night-bus-north-track', note: '35 min ago', noteShort: '35 min' },
  { trackId: 'marble-hour-track', note: 'kept · 1 h ago', noteShort: 'kept' },
  { trackId: 'ceniza-track', note: 'new to you · 1 h ago', noteShort: 'new' },
  { trackId: 'quiet-engines', note: 'skipped · 2 h ago', noteShort: 'skipped' },
  { trackId: 'second-winter', note: 'yesterday', noteShort: 'yesterday' },
];

/** Albums shown in "Kept close" on large desktop and in Kept > Albums. */
export const keptAlbumIds: string[] = [
  'low-tide-sessions',
  'salt-and-static',
  'marble-hour',
  'ceniza',
  'slow-cartography',
  'night-bus-north',
  'minor-planets',
  'after-hours-radio',
];

/** The listener's library totals. The mock lists only part of each. */
export const library = {
  likedSongs: 412,
  playlists: 5,
  albums: 12,
  artists: 9,
  podcasts: 2,
  downloads: 38,
  albumsLength: '9 h 40 min',
};

/* ---------- lyrics ---------- */

export const lyrics: Record<string, LyricLine[]> = {
  'harbour-lights': [
    { t: 84, text: 'Low water at the ferry wall' },
    { t: 101, text: 'the cranes asleep, the gulls gone quiet' },
    { t: 119, text: 'I counted boats until the dark' },
    { t: 136, text: 'Harbour lights, hold the night a little longer' },
    { t: 163, text: 'somebody left the radio on' },
    { t: 181, text: 'a tin whistle in the morning' },
    { t: 199, text: 'salt on every window' },
    { t: 217, text: 'and nobody is in a hurry' },
    { t: 236, text: 'low water, low water' },
  ],
  'paper-boats': [
    { t: 0, text: 'Fold the morning into four' },
    { t: 22, text: 'send it down the gutter stream' },
    { t: 46, text: 'paper boats, paper boats' },
    { t: 71, text: 'none of them were meant to stay' },
    { t: 98, text: 'I watched them turn the corner' },
    { t: 127, text: 'and I let them' },
  ],
  glasshouse: [
    { t: 0, text: 'You grew a garden out of glass' },
    { t: 19, text: 'and asked me not to breathe' },
    { t: 41, text: 'every window is a weather' },
    { t: 63, text: 'every weather is a week' },
    { t: 88, text: 'I keep the light on in the glasshouse' },
    { t: 121, text: 'so you can find the door' },
  ],
  'second-winter': [
    { t: 0, text: 'The first one took the river' },
    { t: 21, text: 'the second took its time' },
    { t: 44, text: 'we learned the names of blankets' },
    { t: 68, text: 'and the hours of the tram' },
    { t: 93, text: 'second winter, softer than the first' },
  ],
  'night-bus-north-track': [
    { t: 0, text: 'Last stop before the ring road' },
    { t: 18, text: 'the driver knows my name' },
    { t: 39, text: 'night bus north, the windows fog' },
    { t: 62, text: 'and every town looks the same' },
    { t: 87, text: 'I fall asleep at the roundabout' },
    { t: 114, text: 'and wake up home' },
  ],
  'quiet-engines': [
    { t: 0, text: 'The motorway hums in its sleep' },
    { t: 20, text: 'quiet engines under the bridge' },
    { t: 44, text: 'we were never going far' },
    { t: 70, text: 'only far enough' },
  ],
};

/* ---------- history ---------- */

export const history: HistoryDay[] = [
  {
    label: 'Today', summary: '23 tracks · 1 h 34 min', canReplay: true,
    entries: [
      { key: 'h1', time: '21:42', trackId: 'harbour-lights', source: 'from Flow', outcome: 'playing' },
      { key: 'h2', time: '21:37', trackId: 'glasshouse', source: 'from Flow', outcome: 'kept' },
      { key: 'h3', time: '21:33', trackId: 'night-bus-north-track', source: 'from Flow', outcome: '' },
      { key: 'h4', time: '21:27', trackId: 'marble-hour-track', source: 'album Marble Hour', outcome: 'kept' },
      { key: 'h5', time: '21:21', trackId: 'ceniza-track', source: 'from New to you', outcome: 'new' },
      { key: 'h6', time: '21:20', trackId: 'quiet-engines', source: 'from Flow', outcome: 'skipped' },
    ],
  },
  {
    label: 'Yesterday', summary: '41 tracks · 2 h 50 min', canReplay: false,
    entries: [
      { key: 'h7', time: '23:10', trackId: 'second-winter', source: 'album Salt & Static', outcome: '' },
      { key: 'h8', time: '23:06', trackId: 'static', source: 'album Salt & Static', outcome: '' },
      { key: 'h9', time: '22:58', trackId: 'slow-cartography-track', source: 'from Late night', outcome: 'kept' },
    ],
  },
];

/* ---------- charts ---------- */

export const chartTabs = ['Colombia', 'Worldwide', 'Jazz', 'Electronic', 'Latin', 'More'];

export const charts: ChartEntry[] = [
  { rank: 1, trackId: 'after-hours-radio-track', note: '' },
  { rank: 2, trackId: 'ceniza-track', note: 'new to you' },
  { rank: 3, trackId: 'glasshouse', note: 'you kept it' },
  { rank: 4, trackId: 'night-bus-north-track', note: 'played 9 times' },
  { rank: 5, trackId: 'quiet-engines', note: 'you skipped it' },
  { rank: 6, trackId: 'slow-cartography-track', note: 'new to you' },
  { rank: 7, trackId: 'marble-hour-track', note: 'you kept it' },
  { rank: 8, trackId: 'second-winter', note: 'played 38 times' },
  { rank: 9, trackId: 'paper-boats', note: 'you kept it' },
  { rank: 10, trackId: 'tin-roof', note: '' },
  { rank: 11, trackId: 'platform-4', note: '' },
  { rank: 12, trackId: 'meridian', note: 'new to you' },
  { rank: 13, trackId: 'sal-y-humo', note: '' },
  { rank: 14, trackId: 'minor-planets-track', note: 'played 22 times' },
];

/* ---------- podcasts ---------- */

/** Shows the demo listener follows. */
export const podcastShows: PodcastShow[] = [
  { id: 'wax-and-wire', title: 'Wax & Wire', cover: 'c8', status: '2 new', link: '/podcasts/wax-and-wire', description: 'Two record collectors visit the places where music still gets made by hand: pressing plants, tape rooms, one-person labels. Out every other week.' },
  { id: 'low-end-club', title: 'Low End Club', cover: 'c5', status: '1 new', link: '/podcasts/low-end-club', description: 'A bass player and a producer take one bassline apart per episode and put it back together.' },
  { id: 'small-rooms', title: 'Small Rooms', cover: 'c3', status: 'Up to date', link: '/podcasts/small-rooms', description: 'Nights in venues that hold fewer than two hundred people, told by those who play and work there.' },
  { id: 'liner-notes-radio', title: 'Liner Notes Radio', cover: 'c7', status: 'Up to date', link: '/podcasts/liner-notes-radio', description: 'One album a week, read from its sleeve.' },
  { id: 'tape-hiss', title: 'Tape Hiss', cover: 'c9', status: 'Paused', link: '/podcasts/tape-hiss', description: 'Home recordings, four-track stories and the noise that comes with them.' },
  { id: 'slow-listening', title: 'Slow Listening', cover: 'c2', status: '4 new', link: '/podcasts/slow-listening', description: 'One record, played through, then talked about. No skipping.' },
];

/** The demo's podcast chart: shows the listener does not follow. */
export const popularPodcasts: PodcastShow[] = [
  { id: 'the-b-side-hour', title: 'The B-Side Hour', cover: 'c4', status: 'Podcast', link: '/podcasts/the-b-side-hour', description: 'The songs that were left off the album, and why.' },
  { id: 'soundcheck-daily', title: 'Soundcheck Daily', cover: 'c6', status: 'Podcast', link: '/podcasts/soundcheck-daily', description: 'Ten minutes of music news every weekday morning.' },
  { id: 'crate-diggers', title: 'Crate Diggers', cover: 'c1', status: 'Podcast', link: '/podcasts/crate-diggers', description: 'Finds from flea markets and basements, played on air.' },
  { id: 'after-the-encore', title: 'After the Encore', cover: 'c3', status: 'Podcast', link: '/podcasts/after-the-encore', description: 'Tour stories from the people who drive the van.' },
  { id: 'modular-mornings', title: 'Modular Mornings', cover: 'c7', status: 'Podcast', link: '/podcasts/modular-mornings', description: 'A new patch every week, explained slowly.' },
  { id: 'the-long-fade', title: 'The Long Fade', cover: 'c9', status: 'Podcast', link: '/podcasts/the-long-fade', description: 'Conversations about the last track of great albums.' },
];

const min = (minutes: number): number => minutes * 60_000;

/** Newest first within each show. */
export const podcastEpisodes: PodcastEpisode[] = [
  { id: 'ep-1', title: 'The last pressing plant in the valley', showTitle: 'Wax & Wire', showId: 'wax-and-wire', cover: 'c8', date: '28 Nov 2026', released: '2026-11-28', length: '48 min', durationMs: min(48) },
  { id: 'ep-2', title: 'Why the bass sounds like that', showTitle: 'Low End Club', showId: 'low-end-club', cover: 'c5', date: '27 Nov 2026', released: '2026-11-27', length: '1 h 02 min', durationMs: min(62) },
  { id: 'ep-3', title: 'A night with the house band', showTitle: 'Small Rooms', showId: 'small-rooms', cover: 'c3', date: '24 Nov 2026', released: '2026-11-24', length: '37 min', durationMs: min(37) },
  { id: 'ep-4', title: 'Field recording in the rain', showTitle: 'Wax & Wire', showId: 'wax-and-wire', cover: 'c8', date: '14 Nov 2026', released: '2026-11-14', length: '52 min', durationMs: min(52) },
  { id: 'ep-5', title: 'Cutting a lacquer by hand', showTitle: 'Wax & Wire', showId: 'wax-and-wire', cover: 'c8', date: '31 Oct 2026', released: '2026-10-31', length: '44 min', durationMs: min(44) },
  { id: 'ep-6', title: 'Flatwounds, foam and the dead note', showTitle: 'Low End Club', showId: 'low-end-club', cover: 'c5', date: '13 Nov 2026', released: '2026-11-13', length: '55 min', durationMs: min(55) },
  { id: 'ep-7', title: 'The sound engineer who never left', showTitle: 'Small Rooms', showId: 'small-rooms', cover: 'c3', date: '10 Nov 2026', released: '2026-11-10', length: '41 min', durationMs: min(41) },
  { id: 'ep-8', title: 'Side A: a debut and its sleeve', showTitle: 'Liner Notes Radio', showId: 'liner-notes-radio', cover: 'c7', date: '20 Nov 2026', released: '2026-11-20', length: '33 min', durationMs: min(33) },
  { id: 'ep-9', title: 'Bouncing down to one track', showTitle: 'Tape Hiss', showId: 'tape-hiss', cover: 'c9', date: '2 Sep 2026', released: '2026-09-02', length: '29 min', durationMs: min(29) },
  { id: 'ep-10', title: 'A record for a rainy Sunday', showTitle: 'Slow Listening', showId: 'slow-listening', cover: 'c2', date: '29 Nov 2026', released: '2026-11-29', length: '1 h 12 min', durationMs: min(72) },
  { id: 'ep-11', title: 'The demo that beat the single', showTitle: 'The B-Side Hour', showId: 'the-b-side-hour', cover: 'c4', date: '26 Nov 2026', released: '2026-11-26', length: '58 min', durationMs: min(58) },
  { id: 'ep-12', title: 'Monday: three releases to hear', showTitle: 'Soundcheck Daily', showId: 'soundcheck-daily', cover: 'c6', date: '30 Nov 2026', released: '2026-11-30', length: '11 min', durationMs: min(11) },
  { id: 'ep-13', title: 'The four-track under the bed', showTitle: 'Tape Hiss', showId: 'tape-hiss', cover: 'c9', date: '5 Aug 2026', released: '2026-08-05', length: '31 min', durationMs: min(31) },
  { id: 'ep-14', title: 'Picks, thumbs and the space between notes', showTitle: 'Low End Club', showId: 'low-end-club', cover: 'c5', date: '30 Oct 2026', released: '2026-10-30', length: '49 min', durationMs: min(49) },
];

/**
 * Where the demo account stands in its episodes, as Deezer's bookmarks and the
 * engine's marks would say it (the demo merges nothing: one place). ep-6 is
 * within its last minute and ep-5 carries the played flag: both read "Played".
 * Between them the followed shows show every next-up state: Wax & Wire and
 * Small Rooms resume, Low End Club goes on with the next episode, Liner Notes
 * Radio has nothing heard (latest) and Tape Hiss waits for a new episode.
 */
export const podcastPositions: Record<string, { positionMs: number; played: boolean }> = {
  'ep-1': { positionMs: min(17), played: false },
  'ep-3': { positionMs: min(32), played: false },
  'ep-5': { positionMs: 0, played: true },
  'ep-6': { positionMs: min(54.5), played: false },
  'ep-10': { positionMs: min(4), played: false },
  'ep-9': { positionMs: 0, played: true },
  'ep-13': { positionMs: 0, played: true },
  'ep-14': { positionMs: 0, played: true },
};

/* ---------- downloads ---------- */

export const downloadUsage = {
  used: '14.6 GB',
  detail: 'of 47 GB free on D: · 38 albums and playlists · plays without connection',
  fraction: 0.31,
  folder: 'D:\\Music\\OpenDeezer',
  quality: 'FLAC',
};

export const downloads: DownloadItem[] = [
  { id: 'dl-1', title: 'Low Tide Sessions', detail: 'Album · 9 tracks · FLAC', cover: 'c1', state: 'On disk', size: '312 MB', link: '/album/low-tide-sessions' },
  { id: 'dl-2', title: 'Salt & Static', detail: 'Album · 11 tracks · FLAC', cover: 'c2', state: 'On disk', size: '368 MB', link: '/album/salt-and-static' },
  { id: 'dl-3', title: 'Late shift', detail: 'Playlist · 48 tracks · FLAC', cover: 'c3', state: '31 of 48', size: '1.4 GB' },
  { id: 'dl-4', title: 'Marble Hour', detail: 'Album · 10 tracks · 320', cover: 'c8', state: 'On disk', size: '94 MB', link: '/album/marble-hour' },
  { id: 'dl-5', title: 'Liked songs', detail: '412 tracks · FLAC', cover: null, state: 'Waiting', size: '12.1 GB', link: '/kept/liked' },
  { id: 'dl-6', title: 'Slow Cartography', detail: 'Album · 6 tracks · FLAC', cover: 'c7', state: 'On disk', size: '290 MB', link: '/album/slow-cartography' },
];

/* ---------- remote ---------- */

/** Decorative pattern standing in for the join code, one string per row. Not a scannable code. */
export const demoCodeMatrix: string[] = [
  '1111111011010110101111111',
  '1000001011110110001000001',
  '1011101001010111101011101',
  '1011101001001011101011101',
  '1011101001101100101011101',
  '1000001000001011001000001',
  '1111111011100001001111111',
  '0000000000100101000000000',
  '0001101111101110110000111',
  '0011111011110000001000011',
  '1011111111111001111100111',
  '1110110010100001110001100',
  '0000101111100100011111000',
  '1001000011010011001110010',
  '0010110000100111101110110',
  '0100001111011001000101100',
  '0001000010100001000111111',
  '0000000000010010010110011',
  '1111111001110101110010001',
  '1000001011011100110001101',
  '1011101010001010110011011',
  '1011101011111010111110011',
  '1011101001011010001000111',
  '1000001011011100011111110',
  '1111111000101111101011111',
];

/* ---------- sound ---------- */

export const outputs: OutputDevice[] = [
  { id: 'speakers', name: 'Speakers (Realtek)', short: 'Speakers' },
  { id: 'headphones', name: 'Headphones (USB DAC)', short: 'Headphones' },
  { id: 'living-room', name: 'Living room', short: 'Living room' },
];

export const eqBands = ['32', '64', '125', '250', '500', '1k', '2k', '4k', '8k', '16k'];

export const eqPresets: (EqPreset & { gains: number[] })[] = [
  { id: 'flat', name: 'Flat', gains: [0, 0, 0, 0, 0, 0, 0, 0, 0, 0] },
  { id: 'warm', name: 'Warm', gains: [4, 6, 4, 0, -2, -1, 1, 0, 3, 1] },
  { id: 'bass-lift', name: 'Bass lift', gains: [7, 6, 4, 2, 0, 0, 0, 0, 0, 0] },
  { id: 'vocal', name: 'Vocal', gains: [-2, -1, 0, 2, 4, 5, 4, 2, 0, -1] },
  { id: 'night', name: 'Night', gains: [2, 1, 0, 0, -1, -1, -2, -3, -4, -5] },
  { id: 'mine-1', name: 'Mine 1', gains: [3, 2, 0, -1, 0, 2, 3, 1, 2, 4] },
];

export const streamFormat = 'FLAC 16/44.1';
export const sleepTimer = '30 min';


/* ---------- "Not for me" ---------- */

/** Genres of the demo artists. With the engine they come from the album; here they are made up. */
const genresByArtist: Record<string, { id: string; name: string }[]> = {
  'mara-okonjo': [{ id: 'g-jazz', name: 'Jazz' }],
  'ines-varga': [{ id: 'g-folk', name: 'Folk' }, { id: 'g-songwriter', name: 'Singer & Songwriter' }],
  'halden-line': [{ id: 'g-indie', name: 'Indie Rock' }],
  'lucia-ferran': [{ id: 'g-jazz', name: 'Jazz' }, { id: 'g-latin', name: 'Latin' }],
  'okabe-renn': [{ id: 'g-electronic', name: 'Electronic' }],
  'dovetail-union': [{ id: 'g-indie', name: 'Indie Rock' }, { id: 'g-folk', name: 'Folk' }],
};

export const mockGenresOf = (artistId: string): { id: string; name: string }[] => genresByArtist[artistId] ?? [];

/** What the engine's album facts route would add for a few demo albums (release date, label, a Wikipedia line). */
const albumNotes: Record<string, { released: string; label: string; funFacts?: string[] }> = {
  'low-tide-sessions': {
    released: '2019-09-27',
    label: 'Harbour Wall Records',
    funFacts: [
      'It was recorded live to tape over one weekend in a disused ferry terminal, with the tide audible on three of its tracks.',
      'The band slept in the ticket hall and cooked on a camping stove between takes.',
      'Its closing track was the only one cut in a single take, at low tide on the Sunday morning.',
    ],
  },
  'salt-and-static': {
    released: '2022-03-11',
    label: 'Glasshouse Music',
    funFacts: ['It was the first record of the label to reach the national folk chart.', 'Half of its songs began as voice notes recorded on a night train.'],
  },
  'marble-hour': { released: '2021-10-01', label: 'Northline' },
  'night-bus-north': { released: '2017-02-17', label: 'Northline' },
  ceniza: { released: '2023-05-05', label: 'Ferran Discos', funFacts: ['Every song was written in a single night after a power cut in Valencia.'] },
};

export const mockAlbumNotes = (albumId: string) => albumNotes[albumId];

/**
 * The list the demo opens with. Nothing in it matches the demo's Flow as it
 * stands, except "Electronic", which is switched off: a genre set aside for
 * another day.
 */
export const mockBlockEntries: {
  kind: 'track' | 'artist' | 'genre';
  id: string;
  name: string;
  enabled: boolean;
  addedAt: string;
  subtitle?: string;
  image?: string;
}[] = [
  { kind: 'genre', id: 'g-reggaeton', name: 'Reggaeton', enabled: true, addedAt: '2026-11-03T18:20:00Z', image: 'c3' },
  { kind: 'genre', id: 'g-electronic', name: 'Electronic', enabled: false, addedAt: '2026-11-20T08:05:00Z', image: 'c7' },
  { kind: 'genre', id: 'g-metal', name: 'Metal', enabled: true, addedAt: '2026-10-11T21:40:00Z', image: 'c6' },
  { kind: 'artist', id: 'brass-arcade', name: 'Brass Arcade', enabled: true, addedAt: '2026-11-18T19:12:00Z', image: 'c5' },
  { kind: 'artist', id: 'the-velvet-toll', name: 'The Velvet Toll', enabled: false, addedAt: '2026-09-02T10:00:00Z', image: 'c9' },
  {
    kind: 'track',
    id: 'summer-static-99',
    name: 'Summer Static (Radio Edit)',
    enabled: true,
    addedAt: '2026-11-25T07:45:00Z',
    subtitle: 'Brass Arcade',
    image: 'c2',
  },
];

/** The genre list of the demo, standing in for Deezer's (GET /api/blocklist/genres). Pictures are demo covers. */
export const mockBlockGenres: { id: string; name: string; image: string }[] = [
  { id: 'g-pop', name: 'Pop', image: 'c4' },
  { id: 'g-rap', name: 'Rap/Hip Hop', image: 'c1' },
  { id: 'g-reggaeton', name: 'Reggaeton', image: 'c3' },
  { id: 'g-rock', name: 'Rock', image: 'c5' },
  { id: 'g-indie', name: 'Indie Rock', image: 'c8' },
  { id: 'g-electronic', name: 'Electronic', image: 'c7' },
  { id: 'g-jazz', name: 'Jazz', image: 'c1' },
  { id: 'g-folk', name: 'Folk', image: 'c2' },
  { id: 'g-songwriter', name: 'Singer & Songwriter', image: 'c4' },
  { id: 'g-latin', name: 'Latin', image: 'c3' },
  { id: 'g-metal', name: 'Metal', image: 'c6' },
  { id: 'g-classical', name: 'Classical', image: 'c9' },
  { id: 'g-soul', name: 'Soul & Funk', image: 'c8' },
  { id: 'g-country', name: 'Country', image: 'c2' },
];

/* ---------- versions ---------- */

/** The preferences the demo opens with: one song kept to its original, one with no covers. */
export const mockVersionEntries: VersionEntry[] = [
  {
    id: 'v-ceilings',
    songKey: 'ceilings',
    title: 'Ceilings',
    mode: 'prefer',
    preferId: 'ceilings',
    composers: ['ines varga'],
    enabled: true,
    addedAt: '2026-11-21T20:10:00Z',
    subtitle: 'Ines Varga',
    image: 'c2',
  },
  {
    id: 'v-tin-roof',
    songKey: 'tin roof',
    title: 'Tin Roof',
    mode: 'noCovers',
    composers: ['dovetail union'],
    enabled: false,
    addedAt: '2026-10-30T09:00:00Z',
    subtitle: 'Dovetail Union',
    image: 'c3',
  },
];

const recording = (over: Partial<VersionTrack> & Pick<VersionTrack, 'id' | 'title' | 'artist'>): VersionTrack => ({
  artistId: '',
  album: '',
  image: '',
  durationMs: 240000,
  version: '',
  label: '',
  composers: [],
  composersKnown: true,
  relation: '',
  original: false,
  ...over,
});

/**
 * What the engine would make of a demo track. "Harbour Lights", the track
 * the demo opens on, is a cover: the control shows on Flow at once. "Ceniza"
 * comes without songwriters, so "No covers" cannot be offered for it.
 */
export function mockTrackVersions(trackId: string): TrackVersions {
  const t = tracks.find((x) => x.id === trackId);
  const title = t?.title ?? 'Unknown track';
  const base = recording({
    id: trackId,
    title,
    artist: t?.artistName ?? '',
    artistId: t?.artistId ?? '',
    album: t?.albumTitle ?? '',
    image: t?.cover ?? '',
    durationMs: (t?.duration ?? 240) * 1000,
    composers: [t?.artistName ?? ''],
  });
  if (trackId === 'harbour-lights') {
    const original = recording({ id: 'harbour-lights-ines', title, artist: 'Ines Varga', artistId: 'ines-varga', album: 'Field Notes', image: 'c7', composers: ['Ines Varga'], relation: 'cover', original: true });
    return {
      track: { ...base, composers: ['Ines Varga'] },
      songKey: 'harbour lights',
      generic: false,
      likely: 'cover',
      original,
      rule: null,
      candidates: [
        original,
        recording({ id: 'harbour-lights-dovetail', title, artist: 'Dovetail Union', artistId: 'dovetail-union', album: 'After Hours Radio', image: 'c3', composers: ['Ines Varga'], relation: 'cover' }),
        recording({ id: 'harbour-lights-live', title: `${title} (Live)`, version: '(Live)', label: 'live', artist: base.artist, artistId: base.artistId, album: 'Live at the Pier', image: 'c5', relation: 'version' }),
        recording({ id: 'harbour-lights-okabe', title, artist: 'Okabe & Renn', artistId: 'okabe-renn', album: 'Slow Cartography', image: 'c9', composersKnown: false }),
      ],
    };
  }
  const noWriters = trackId === 'ceniza-track';
  return {
    track: noWriters ? { ...base, composers: [], composersKnown: false } : base,
    songKey: title.toLowerCase(),
    generic: false,
    likely: '',
    original: null,
    rule: null,
    candidates: [recording({ id: `${trackId}-live`, title: `${title} (Live)`, version: '(Live)', label: 'live', artist: base.artist, artistId: base.artistId, album: 'Live', image: 'c5', relation: 'version' })],
  };
}
