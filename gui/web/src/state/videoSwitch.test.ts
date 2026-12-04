import assert from 'node:assert/strict';
import { test } from 'node:test';
import {
  canOfferVideo,
  createVideoSwitch,
  embedUrl,
  fallsBackToAudio,
  keyLine,
  resumeAt,
  settingLine,
  signInLine,
  startMode,
  watchedToTheEnd,
} from './videoSwitch.ts';
import type { EpisodeVideo, PodcastVideoStatus, QueueRow, StepTo, SwitchDeps, VideoController, VideoPatch, VideoRef } from './videoSwitch.ts';

const match = (over: Partial<EpisodeVideo> = {}): EpisodeVideo => ({
  episodeId: 'e1',
  configured: true,
  videoId: 'aaaaaaaaaaa',
  title: 'T',
  channel: 'C',
  durationSec: 600,
  confidence: 0.9,
  confident: true,
  source: 'search',
  useAudio: false,
  ...over,
});

const ref: VideoRef = { id: 'e1', label: 'Show', durationMs: 600_000 };

const clock = { t: 0 };
let engineWasPlaying = false;

function world(matches: Record<string, EpisodeVideo | null>, allowed = true, rows: Partial<Record<StepTo, QueueRow | null>> = {}) {
  const log: string[] = [];
  /** What the queue saw: loads and steps (kept apart from `log`). */
  const queueLog: string[] = [];
  const store = { playing: false, position: 0, duration: 0, currentId: '', status: 'stopped' };
  const choices: Record<string, boolean> = {};
  const deps: SwitchDeps = {
    queueEpisode: (r) => queueLog.push(`queue ${r.id}`),
    step: async (to) => {
      queueLog.push(`step ${to}`);
      return rows[to] ?? null;
    },
    playRow: (row) => queueLog.push(`row ${row.id}`),
    allowed: () => allowed,
    lookup: async (id) => {
      log.push(`lookup ${id}`);
      return matches[id] ?? null;
    },
    setUseAudio: async (id, on) => {
      choices[id] = on;
      log.push(`useAudio ${id} ${on}`);
      return { ...(matches[id] ?? match({ episodeId: id })), useAudio: on };
    },
    setLink: async (id, link) => {
      log.push(`link ${id} ${link}`);
      return match({ episodeId: id, videoId: 'bbbbbbbbbbb', source: 'link', confidence: 1 });
    },
    quietEngine: () => {
      log.push('quiet');
      return engineWasPlaying;
    },
    pauseEngine: () => log.push('pause engine'),
    now: () => clock.t,
    restoreEngine: () => log.push('restore'),
    playAudio: (r) => log.push(`audio ${r.id}`),
    patch: (p: VideoPatch) => Object.assign(store, p),
    state: () => store,
    showEpisode: (r) => log.push(`show ${r.id}`),
    notify: (t) => log.push(`notify ${t}`),
    markPlayed: (id) => log.push(`played ${id}`),
    savePosition: (id, videoId, sec) => log.push(`save ${id} ${videoId} ${sec}`),
    clearPosition: (id) => log.push(`clear ${id}`),
  };
  return { log, queueLog, store, choices, sw: createVideoSwitch(deps) };
}

function fakeController() {
  const calls: string[] = [];
  let time = 0;
  const c: VideoController = {
    play: () => calls.push('play'),
    pause: () => calls.push('pause'),
    seek: (s) => {
      calls.push(`seek ${s}`);
      time = s;
    },
    time: () => time,
    duration: () => 600,
    setVolume: (v) => calls.push(`volume ${v}`),
  };
  return { c, calls, at: (s: number) => (time = s) };
}

test('startMode plays the video only when it is confident or set by the owner, and never against the owner', () => {
  assert.equal(startMode(match()), 'video');
  assert.equal(startMode(match({ confident: false, confidence: 0.6 })), 'audio');
  assert.equal(startMode(match({ confident: false, source: 'link' })), 'video');
  assert.equal(startMode(match({ useAudio: true })), 'audio');
  assert.equal(startMode(match({ configured: false })), 'audio');
  assert.equal(startMode(match({ videoId: '' })), 'audio');
  assert.equal(startMode(null), 'audio');
  assert.equal(canOfferVideo(match({ confident: false })), true);
  assert.equal(canOfferVideo(match({ videoId: '' })), false);
});

test('embed-blocked and missing videos fall back; other errors do not', () => {
  for (const code of [2, 5, 100, 101, 150, 153]) assert.equal(fallsBackToAudio(code), true, String(code));
  assert.equal(fallsBackToAudio(0), false);
  assert.equal(watchedToTheEnd(570, 600), true);
  assert.equal(watchedToTheEnd(560, 600), false);
  assert.equal(watchedToTheEnd(10, 0), false);
  // Long episodes: at most 3 minutes left, not 5 %.
  assert.equal(watchedToTheEnd(3 * 3600 - 180, 3 * 3600), true);
  assert.equal(watchedToTheEnd(3 * 3600 - 181, 3 * 3600), false);
});

test('embedUrl uses youtube.com with the JS API and the page origin', () => {
  const url = new URL(embedUrl('aaaaaaaaaaa', 'http://127.0.0.1:7655'));
  assert.equal(url.origin, 'https://www.youtube.com');
  assert.equal(url.pathname, '/embed/aaaaaaaaaaa');
  assert.equal(url.searchParams.get('enablejsapi'), '1');
  assert.equal(url.searchParams.get('origin'), 'http://127.0.0.1:7655');
});

test('an episode with a confident match plays as video: the engine is quieted, no Deezer audio', async () => {
  const { sw, log, store } = world({ e1: match() });
  assert.equal(await sw.start(ref), 'video');
  assert.deepEqual(log, ['lookup e1', 'quiet', 'show e1']);
  assert.equal(sw.current()?.videoId, 'aaaaaaaaaaa');
  assert.equal(store.currentId, 'e1');
  assert.equal(store.duration, 600);
  // Asked once per episode.
  sw.leave();
  await sw.start(ref);
  assert.equal(log.filter((l) => l.startsWith('lookup')).length, 1);
});

test('no match, a weak match, the audio choice or a joined device play Deezer audio', async () => {
  for (const [m, allowed] of [
    [null, true],
    [match({ confident: false, confidence: 0.55 }), true],
    [match({ useAudio: true }), true],
    [match(), false],
  ] as const) {
    const { sw, log } = world({ e1: m }, allowed);
    assert.equal(await sw.start(ref), 'audio');
    assert.ok(log.includes('audio e1'));
    assert.ok(!log.includes('quiet'));
    assert.equal(sw.current(), null);
  }
});

test('transport drives the video while it plays', async () => {
  const { sw, store } = world({ e1: match() });
  await sw.start(ref);
  const { c, calls, at } = fakeController();
  sw.attach(c);
  sw.onState('playing', 0, 600);
  assert.equal(store.playing, true);
  sw.toggle();
  assert.equal(store.playing, false);
  sw.toggle();
  sw.seek(130);
  sw.seek(9999);
  sw.setVolume(0.5);
  assert.deepEqual(calls, ['pause', 'play', 'seek 130', 'seek 600', 'volume 0.5']);
  at(42.3);
  sw.tick();
  assert.equal(store.position, 42.25);
});

test('the episode is marked listened at the end or with 5 % (at most 3 min) left, once, and never before', async () => {
  const { sw, log } = world({ e1: match() });
  await sw.start(ref);
  const { c, at } = fakeController();
  sw.attach(c);
  sw.onState('playing', 0, 600);
  at(300);
  sw.tick();
  assert.ok(!log.some((l) => l.startsWith('played')));
  at(575);
  sw.tick();
  sw.onState('ended', 600, 600);
  assert.deepEqual(
    log.filter((l) => l.startsWith('played')),
    ['played e1'],
  );
});

test('an embed-blocked video falls back to Deezer audio with a notice and is remembered', async () => {
  const { sw, log, choices } = world({ e1: match() });
  await sw.start(ref);
  sw.onError(150);
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(sw.current(), null);
  assert.ok(log.includes('restore'));
  assert.ok(log.includes('audio e1'));
  assert.ok(log.some((l) => l.startsWith('notify') && l.includes("Deezer's audio")));
  assert.equal(choices.e1, true);
  // The next start plays the audio straight away.
  assert.equal(await sw.start(ref), 'audio');
});

test('switching audio and video both ways', async () => {
  const { sw, log, choices } = world({ e1: match() });
  await sw.start(ref);
  await sw.useAudio();
  assert.equal(sw.current(), null);
  assert.equal(choices.e1, true);
  assert.ok(log.includes('audio e1'));
  assert.equal(await sw.watchVideo(ref), true);
  assert.equal(choices.e1, false);
  assert.equal(sw.current()?.episodeId, 'e1');
});

test('a corrected link replaces the playing video', async () => {
  const { sw, store } = world({ e1: match() });
  await sw.start(ref);
  store.position = 100;
  await sw.correct(ref, 'https://youtu.be/bbbbbbbbbbb');
  assert.equal(sw.current()?.videoId, 'bbbbbbbbbbb');
  assert.equal(store.position, 0);
});

test('a start that is superseded while its match loads does nothing', async () => {
  const { sw, log } = world({ e1: match() });
  const pending = sw.start(ref);
  sw.supersede();
  assert.equal(await pending, 'audio');
  assert.equal(sw.current(), null);
  assert.ok(!log.includes('audio e1'));
  assert.ok(!log.includes('quiet'));
});

test('resumeAt goes back a few seconds, and starts over when nothing or the end was saved', () => {
  assert.equal(resumeAt({ resumeSec: 300 }, 600), 295);
  assert.equal(resumeAt({}, 600), 0);
  assert.equal(resumeAt({ resumeSec: 6 }, 600), 0);
  assert.equal(resumeAt({ resumeSec: 590 }, 600), 0);
  assert.equal(resumeAt({ resumeSec: 300 }, 0), 295);
});

test('the video resumes where it was left and saves its own position while it plays, on pause and on close', async () => {
  const { sw, log, store } = world({ e1: match({ resumeSec: 200 }) });
  await sw.start(ref);
  assert.equal(store.position, 195);
  const { c, calls, at } = fakeController();
  sw.attach(c);
  assert.deepEqual(calls, ['seek 195']);
  sw.onState('playing', 195, 600);
  at(199);
  sw.tick();
  assert.ok(!log.some((l) => l.startsWith('save')), 'saved before it moved enough');
  at(204);
  sw.tick();
  at(206);
  sw.onState('paused', 206, 600);
  at(230);
  sw.leave();
  assert.deepEqual(
    log.filter((l) => l.startsWith('save')),
    ['save e1 aaaaaaaaaaa 204', 'save e1 aaaaaaaaaaa 206', 'save e1 aaaaaaaaaaa 230'],
  );
  // Played again in the same session: from the last save, without asking the engine.
  await sw.start(ref);
  assert.equal(store.position, 225);
  assert.equal(log.filter((l) => l.startsWith('lookup')).length, 1);
  // Nothing of the video goes to Deezer's audio.
  assert.ok(!log.some((l) => l.startsWith('audio')));
});

test('a video watched to the end forgets its position and saves no more', async () => {
  const { sw, log } = world({ e1: match({ resumeSec: 100 }) });
  await sw.start(ref);
  const { c, at } = fakeController();
  sw.attach(c);
  at(580);
  sw.tick();
  at(599);
  sw.onState('paused', 599, 600);
  sw.leave();
  assert.deepEqual(
    log.filter((l) => /^(save|clear|played)/.test(l)),
    ['played e1', 'clear e1'],
  );
  await sw.start(ref);
  assert.equal(sw.current()?.episodeId, 'e1');
});

test('engine audio never plays under the video: stale reports get the pause again, a later play closes the video', async () => {
  engineWasPlaying = true;
  clock.t = 0;
  try {
    const { sw, log } = world({ e1: match() });
    await sw.start(ref);
    // Reports from before the pause took effect.
    clock.t = 200;
    assert.equal(sw.onEngineReport('playing'), 'ignored', 'our pause is on its way');
    clock.t = 1300;
    assert.equal(sw.onEngineReport('playing'), 'paused-again');
    clock.t = 1500;
    assert.equal(sw.onEngineReport('playing'), 'ignored', 'at most one pause a second');
    clock.t = 1600;
    assert.equal(sw.onEngineReport('paused'), 'ignored');
    assert.equal(sw.current()?.episodeId, 'e1');
    // Paused for real; now a phone presses play.
    clock.t = 2000;
    assert.equal(sw.onEngineReport('playing'), 'left');
    assert.equal(sw.current(), null);
    assert.ok(log.includes('restore'));
    assert.ok(log.some((l) => l.startsWith('notify Playing on the computer again')));
    assert.equal(log.filter((l) => l === 'pause engine').length, 1);
  } finally {
    engineWasPlaying = false;
  }
});

test('an engine that keeps playing past the stale window means a play from elsewhere', async () => {
  engineWasPlaying = true;
  clock.t = 0;
  try {
    const { sw } = world({ e1: match() });
    await sw.start(ref);
    clock.t = 3500;
    assert.equal(sw.onEngineReport('playing'), 'left');
  } finally {
    engineWasPlaying = false;
  }
});

test('an engine that was paused already: any play report closes the video', async () => {
  clock.t = 0;
  const { sw } = world({ e1: match() });
  await sw.start(ref);
  assert.equal(sw.onEngineReport('paused'), 'ignored');
  clock.t = 100;
  assert.equal(sw.onEngineReport('playing'), 'left');
  assert.equal(sw.onEngineReport('playing'), 'ignored', 'nothing to leave twice');
});

test('a load under way counts as playing: it gets the pause while it lasts, and does not close the video', async () => {
  engineWasPlaying = true; // the store shows a loading engine as playing
  clock.t = 0;
  try {
    const { sw, log } = world({ e1: match() });
    await sw.start(ref);
    // The audio of the episode was still loading when "Watch the video" was pressed.
    clock.t = 1200;
    assert.equal(sw.onEngineReport('loading'), 'paused-again');
    clock.t = 2500;
    assert.equal(sw.onEngineReport('loading'), 'paused-again');
    // A slow load: well past the stale window, still not a play from elsewhere.
    clock.t = 6000;
    assert.equal(sw.onEngineReport('loading'), 'paused-again');
    clock.t = 6500;
    assert.equal(sw.onEngineReport('paused'), 'ignored', 'the engine kept the pause for when the load ended');
    assert.equal(sw.current()?.episodeId, 'e1');
    // Quiet now: a new load from elsewhere is a play from elsewhere.
    clock.t = 9000;
    assert.equal(sw.onEngineReport('loading'), 'left');
    assert.equal(log.filter((l) => l === 'pause engine').length, 3);
  } finally {
    engineWasPlaying = false;
  }
});

const videoStatus = (over: Partial<PodcastVideoStatus> = {}): PodcastVideoStatus => ({
  configured: true,
  hasKey: false,
  search: 'web',
  keyFromEnv: false,
  signIn: { available: true, open: false, last: '' },
  ...over,
});

test('the setting needs no key and says so', () => {
  assert.match(settingLine(videoStatus()), /no key is needed/);
  assert.match(settingLine(videoStatus({ configured: false })), /^Off\./);
  assert.match(keyLine(videoStatus()), /^Optional\./);
  assert.match(keyLine(videoStatus({ hasKey: true, search: 'api' })), /your YouTube Data API key/);
  assert.match(keyLine(videoStatus({ hasKey: true, keyFromEnv: true })), /OPENDEEZER_YOUTUBE_API_KEY/);
});

test('the YouTube Premium line says whether the app is signed in', () => {
  assert.equal(signInLine(videoStatus()), 'Not signed in. Sign in with your YouTube Premium account to play episode videos without ads.');
  assert.match(signInLine(videoStatus({ signIn: { available: true, open: false, last: 'signed_in' } })), /^Signed in to YouTube\./);
  assert.match(signInLine(videoStatus({ signIn: { available: true, open: false, last: 'closed' } })), /^Not signed in\./);
  assert.match(signInLine(videoStatus({ signIn: { available: true, open: true, last: '' } })), /^Signing in\./);
  assert.match(signInLine(videoStatus({ signIn: { available: false, open: false, last: '' } })), /only possible in the Windows app/);
  // It does not depend on a key.
  assert.equal(signInLine(videoStatus({ hasKey: true })), signInLine(videoStatus()));
});

const row = (id: string, episode = true): QueueRow => ({ id, episode, label: 'Show', durationMs: 600_000 });
const settle = () => new Promise((r) => setTimeout(r, 0));

test('an episode that plays as its video still loads its show as the queue', async () => {
  const { sw, queueLog } = world({ e1: match() });
  await sw.start(ref);
  assert.deepEqual(queueLog, ['queue e1']);
  // Audio needs no load of its own: the engine's play does it.
  const audio = world({ e1: match({ useAudio: true }) });
  await audio.sw.start(ref);
  assert.deepEqual(audio.queueLog, []);
});

test('at the end of a video the queue goes on past heard episodes: a video plays as video', async () => {
  const e2 = match({ episodeId: 'e2', videoId: 'ccccccccccc' });
  const { sw, log, queueLog } = world({ e1: match(), e2 }, true, { 'next-unheard': row('e2') });
  await sw.start(ref);
  sw.attach(fakeController().c);
  sw.onState('ended', 600, 600);
  sw.onState('ended', 600, 600); // YouTube may say it twice: one step
  await settle();
  await settle();
  assert.deepEqual(queueLog, ['queue e1', 'step next-unheard', 'queue e2']);
  assert.ok(log.includes('played e1'));
  assert.equal(sw.current()?.episodeId, 'e2');
  assert.equal(sw.current()?.videoId, 'ccccccccccc');
});

test('at the end of a video the next episode without a video plays as Deezer audio', async () => {
  const { sw, log } = world({ e1: match(), e2: null }, true, { 'next-unheard': row('e2') });
  await sw.start(ref);
  sw.onState('ended', 600, 600);
  await settle();
  await settle();
  assert.equal(sw.current(), null);
  assert.ok(log.includes('audio e2'));
});

test('at the end of a video with nothing left to hear, the video stays where it ended', async () => {
  const { sw, log } = world({ e1: match() });
  await sw.start(ref);
  sw.onState('ended', 600, 600);
  await settle();
  assert.equal(sw.current()?.episodeId, 'e1');
  assert.ok(!log.some((l) => l.startsWith('audio')));
});

test('next and previous during a video move through the queue; a late previous restarts the video', async () => {
  const e0 = match({ episodeId: 'e0', videoId: 'ddddddddddd' });
  const { sw, store, queueLog } = world({ e1: match(), e0 }, true, { prev: row('e0'), next: row('s1', false) });
  await sw.start(ref);
  const { c, calls } = fakeController();
  sw.attach(c);
  store.position = 120;
  assert.equal(await sw.prev(), true);
  assert.deepEqual(calls.slice(-1), ['seek 0']);
  assert.equal(sw.current()?.episodeId, 'e1');
  store.position = 2;
  await sw.prev();
  assert.equal(sw.current()?.episodeId, 'e0');
  // A song in the queue plays on the engine and the video goes.
  await sw.next();
  assert.equal(sw.current(), null);
  assert.deepEqual(queueLog, ['queue e1', 'step prev', 'queue e0', 'step next', 'row s1']);
});
