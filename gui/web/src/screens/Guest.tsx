/**
 * The guest page (`/join`): what a friend sees on their phone. No account and
 * no shell: join with the code and a name, then search, add, vote and vote to
 * skip. The music plays on the host's computer, never here.
 *
 * Every name and title on this page comes from other people. They are only
 * ever rendered as text nodes.
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { ApiError, isAbort } from '../api/client';
import { isMock } from '../api/config';
import { clearToken } from '../api/token';
import type { PartyEndReason, PartyEntry, PartySnapshot, PartyTrack } from '../api/types';
import { Backdrop, backdropWords } from '../components/Backdrop';
import type { BackdropContent } from '../components/Backdrop';
import { Icon } from '../components/Icon';
import { Notice } from '../components/states';
import { IDLE_INKS } from '../cover/inks';
import { plural } from '../data/format';
import { linkCode } from '../entry';
import { guestParty } from '../party/backend';
import { isFinalStatus, newerSnapshot } from '../party/merge';
import { PartyCover, clockOf, explain, people, useCountdown, waitText } from '../party/ui';
import { notify } from '../state/notice';

/** Why it is over: what the host said, or "unknown" when it gave no reason. */
type Over = PartyEndReason | 'unknown';
type Stage = 'checking' | 'unreachable' | 'entry' | 'party' | 'over';

const NICK_KEY = 'opendeezer.party.nick';
const SEARCH_DELAY_MS = 450;

const readNick = (): string => {
  try {
    return window.localStorage.getItem(NICK_KEY) ?? '';
  } catch {
    return '';
  }
};

/* ---------- join ---------- */

function JoinForm({ onJoined }: { onJoined: (snapshot: PartySnapshot) => void }) {
  const [code, setCode] = useState(() => linkCode() || (isMock ? 'DEMO42' : ''));
  const [nick, setNick] = useState(readNick);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState('');
  const [blockedUntil, setBlockedUntil] = useState(0);
  const wait = useCountdown(blockedUntil);

  const submit = async (event: FormEvent) => {
    event.preventDefault();
    const name = nick.trim();
    if (busy || wait > 0 || !code.trim() || !name) return;
    setBusy(true);
    setFailure('');
    try {
      const snapshot = await guestParty.join(code.trim(), name);
      try {
        window.localStorage.setItem(NICK_KEY, name);
      } catch {
        // The name is simply asked for again next time.
      }
      onJoined(snapshot);
    } catch (error) {
      if (error instanceof ApiError && error.status === 429) setBlockedUntil(Date.now() + (error.retryAfter || 5) * 1000);
      setFailure(explain(error));
      setBusy(false);
    }
  };

  return (
    <main className="sheet pp-entry">
      <h1>Join the party</h1>
      <p>Add songs from your phone and vote on what plays next. The music plays on the host’s speakers. No account needed.</p>
      <form onSubmit={submit}>
        <label htmlFor="join-nick">Your name</label>
        <input
          id="join-nick"
          className="pp-input"
          maxLength={24}
          autoComplete="nickname"
          autoCapitalize="words"
          spellCheck={false}
          placeholder="What friends call you"
          value={nick}
          disabled={busy}
          autoFocus={!!code}
          onChange={(e) => setNick(e.target.value)}
        />
        <label htmlFor="join-code">Party code</label>
        <input
          id="join-code"
          className="pp-input pp-code-input"
          maxLength={32}
          autoComplete="off"
          autoCapitalize="characters"
          autoCorrect="off"
          spellCheck={false}
          placeholder="From the host’s screen"
          value={code}
          disabled={busy}
          onChange={(e) => setCode(e.target.value)}
        />
        <button type="submit" className="pp-primary" disabled={busy || wait > 0 || !code.trim() || !nick.trim()}>
          {busy ? 'Joining' : wait > 0 ? `Wait ${waitText(wait)}` : 'Join'}
        </button>
      </form>
      {failure && (
        <p className="pp-error" role="alert">
          {failure}
        </p>
      )}
      {isMock && <p className="pp-fine">Demo: nothing is sent anywhere. The code is DEMO42.</p>}
    </main>
  );
}

/* ---------- end states ---------- */

const overText: Record<Over, { title: string; body: string; again: boolean }> = {
  ended: { title: 'The party is over', body: 'The host ended it. Thanks for the songs.', again: false },
  kicked: {
    title: 'The host removed you',
    body: 'You are no longer in this party, and the songs you had waiting left with you. You can join again with the code on the host’s screen.',
    again: true,
  },
  banned: {
    title: 'The host blocked this device',
    body: 'You cannot join this party again from this device unless the host lifts the block.',
    again: false,
  },
  left: { title: 'You left the party', body: 'The songs you added that had not played yet may have left with you.', again: true },
  revoked: {
    title: 'The host signed this device out',
    body: 'Your place at the party was ended from the host’s device list. You can join again with the code on the host’s screen.',
    again: true,
  },
  replaced: {
    title: 'You joined from somewhere else',
    body: 'A newer join from the same network took this one’s place. Keep using that one, or join again here.',
    again: true,
  },
  expired: { title: 'Your place at the party ran out', body: 'A place lasts a day. Join again to keep adding songs.', again: true },
  unknown: {
    title: 'You are no longer in this party',
    body: 'The host ended the party or removed you from it. If it is still going, you can join again with the code on the host’s screen.',
    again: true,
  },
};

function OverCard({ why, onAgain }: { why: Over; onAgain: () => void }) {
  const text = overText[why];
  return (
    <main className="sheet pp-entry" role="status">
      <h1>{text.title}</h1>
      <p>{text.body}</p>
      {text.again && (
        <button type="button" className="pp-primary" onClick={onAgain}>
          Join again
        </button>
      )}
    </main>
  );
}

/* ---------- the party ---------- */

interface Actions {
  /** Run one call; a refusal becomes a message, a lost place an end state. Resolves false when it failed. */
  run(call: () => Promise<PartySnapshot | void>): Promise<boolean>;
  blocked: boolean;
}

function NowPlaying({ party, onSkip, skipWait, busy }: { party: PartySnapshot; onSkip: () => void; skipWait: number; busy: boolean }) {
  const now = party.nowPlaying;
  const { skip } = party;
  const voted = party.you.skipVoted;
  return (
    <section className="gp-now" aria-label="Playing now">
      <PartyCover track={now?.track ?? null} size={72} />
      <div className="gp-now-text">
        <small>Playing now on the host’s speakers</small>
        <b>{now ? now.track.title : 'Nothing yet'}</b>
        <small>
          {now ? now.track.artist : 'Add a song to get it going.'}
          {now && (now.fromFlow ? ' · picked by the host’s Flow' : now.proposerNick ? ` · added by ${now.proposerNick}` : '')}
        </small>
      </div>
      {skip.enabled && now && (
        <div className="gp-skip">
          <button
            type="button"
            className={`pp-btn${voted ? ' is-on' : ''}`}
            disabled={voted || busy || skipWait > 0}
            aria-pressed={voted}
            onClick={onSkip}
          >
            <Icon name="next" size={18} />
            {skipWait > 0 ? `Skip opens in ${waitText(skipWait)}` : voted ? 'You voted to skip' : 'Vote to skip'}
          </button>
          <small aria-live="polite">
            {skipWait > 0
              ? 'A song was just skipped.'
              : `${skip.votes} of ${skip.needed} votes needed · ${people(skip.present)} here`}
          </small>
        </div>
      )}
    </section>
  );
}

function Search({ party, actions }: { party: PartySnapshot; actions: Actions }) {
  const [query, setQuery] = useState('');
  const [result, setResult] = useState<{ q: string; tracks?: PartyTrack[]; error?: string } | null>(null);
  const [adding, setAdding] = useState('');
  const [searchBlockedUntil, setSearchBlockedUntil] = useState(0);
  const [again, setAgain] = useState(0);
  const q = query.trim();

  useEffect(() => {
    if (q.length < 2) return setResult(null);
    const control = new AbortController();
    // Guests may search about once a second; typing waits for a pause, and a refusal waits out its Retry-After.
    const delay = Math.max(SEARCH_DELAY_MS, searchBlockedUntil - Date.now());
    const timer = window.setTimeout(() => {
      guestParty.search(q, control.signal).then(
        (tracks) => setResult({ q, tracks }),
        (error: unknown) => {
          if (isAbort(error) || control.signal.aborted) return;
          if (error instanceof ApiError && error.status === 429) {
            setSearchBlockedUntil(Date.now() + (error.retryAfter || 2) * 1000);
            return;
          }
          // A lost place is noticed by the page through the stream or the next action.
          setResult({ q, error: explain(error) });
        },
      );
    }, delay);
    return () => {
      window.clearTimeout(timer);
      control.abort();
    };
  }, [q, searchBlockedUntil, again]);

  const waiting = useMemo(() => new Set((party.entries ?? []).map((e) => e.track.id)), [party.entries]);
  const playingId = party.nowPlaying?.track.id ?? '';
  const { you } = party;
  const full = !you.canPropose;
  const loading = q.length >= 2 && result?.q !== q;

  const add = async (track: PartyTrack) => {
    setAdding(track.id);
    const ok = await actions.run(() => guestParty.propose(track.id));
    setAdding('');
    if (ok) notify(`Added “${track.title}”.`);
  };

  return (
    <section aria-label="Add a song">
      <label className="find gp-find">
        <Icon name="search" />
        <input
          type="search"
          value={query}
          placeholder="Find a song to add"
          aria-label="Find a song to add"
          autoComplete="off"
          spellCheck={false}
          enterKeyHint="search"
          onChange={(e) => setQuery(e.target.value)}
        />
        {query && (
          <button type="button" className="gp-clear" aria-label="Clear the search" onClick={() => setQuery('')}>
            <Icon name="close" size={18} />
          </button>
        )}
      </label>
      {full && (
        <p className="gp-hint" role="status">
          You have {plural(you.pending, 'song')} waiting, the most the host allows. Add another once one has played.
        </p>
      )}
      <div className="gp-results" aria-busy={loading}>
        {loading && !result?.error && (
          <p className="gp-hint" role="status">
            Searching…
          </p>
        )}
        {result?.q === q && result.error && (
          <div className="gp-hint" role="alert">
            <p>{result.error}</p>
            <button type="button" className="pp-btn" onClick={() => setAgain((n) => n + 1)}>
              Try again
            </button>
          </div>
        )}
        {result?.q === q && result.tracks?.length === 0 && <p className="gp-hint">Nothing matches “{q}”.</p>}
        {result?.q === q &&
          result.tracks?.map((track) => {
            const there = waiting.has(track.id) || track.id === playingId;
            return (
              <div className="gp-row" key={track.id}>
                <PartyCover track={track} size={44} />
                <div className="gp-row-text">
                  <b>{track.title}</b>
                  <small>
                    {track.artist}
                    {track.durationSec > 0 && ` · ${clockOf(track.durationSec)}`}
                  </small>
                </div>
                <button
                  type="button"
                  className={`gp-add${there ? ' is-done' : ''}`}
                  disabled={there || full || actions.blocked || adding !== ''}
                  aria-label={there ? `${track.title} is already in the list` : `Add ${track.title} to the party`}
                  onClick={() => void add(track)}
                >
                  <Icon name={there ? 'check' : 'plus'} />
                </button>
              </div>
            );
          })}
      </div>
    </section>
  );
}

function EntryRow({ entry, votes, actions }: { entry: PartyEntry; votes: boolean; actions: Actions }) {
  const vote = (value: -1 | 0 | 1) => void actions.run(() => guestParty.vote(entry.id, value));
  const up = entry.yourVote > 0;
  const down = entry.yourVote < 0;
  return (
    <li className={`gp-row${entry.pinned ? ' is-next' : ''}`}>
      <PartyCover track={entry.track} size={44} />
      <div className="gp-row-text">
        <b>{entry.track.title}</b>
        <small>
          {entry.pinned && <span className="gp-tag">Next</span>}
          {entry.yours ? 'Yours' : entry.proposerNick} · {entry.track.artist}
        </small>
      </div>
      {entry.yours && !entry.pinned && (
        <button
          type="button"
          className="gp-icon"
          disabled={actions.blocked}
          aria-label={`Take ${entry.track.title} back`}
          title="Take it back"
          onClick={() => void actions.run(() => guestParty.withdraw(entry.id))}
        >
          <Icon name="close" />
        </button>
      )}
      {votes && !entry.pinned && !entry.yours && (
        <button
          type="button"
          className={`gp-icon gp-down${down ? ' is-on' : ''}`}
          disabled={actions.blocked}
          aria-pressed={down}
          aria-label={`Vote ${entry.track.title} down`}
          onClick={() => vote(down ? 0 : -1)}
        >
          <Icon name="down" />
        </button>
      )}
      {votes && !entry.pinned && (
        <button
          type="button"
          className={`gp-vote${up ? ' is-on' : ''}`}
          disabled={actions.blocked || entry.yours}
          aria-pressed={up}
          aria-label={`Vote ${entry.track.title} up. Score ${entry.score}`}
          onClick={() => vote(up ? 0 : 1)}
        >
          <Icon name="up" size={18} />
          {entry.score > 0 ? `+${entry.score}` : entry.score}
        </button>
      )}
    </li>
  );
}

function PartyView({ party, actions, onLeave }: { party: PartySnapshot; actions: Actions; onLeave: () => void }) {
  const [skipBlockedUntil, setSkipBlockedUntil] = useState(0);
  const [skipping, setSkipping] = useState(false);
  const skipWait = useCountdown(skipBlockedUntil);
  const [confirmLeave, setConfirmLeave] = useState(false);
  const entries = party.entries ?? [];
  const here = (party.guests ?? []).filter((g) => g.present).length;

  const skip = async () => {
    setSkipping(true);
    await actions.run(async () => {
      try {
        const tally = await guestParty.skip();
        notify(tally.passed ? 'Skipped. On to the next song.' : `Your skip vote counts: ${tally.votes} of ${tally.needed}.`);
      } catch (error) {
        if (error instanceof ApiError && error.message === 'skip_cooldown') {
          setSkipBlockedUntil(Date.now() + (error.retryAfter || 30) * 1000);
        }
        throw error;
      }
    });
    setSkipping(false);
  };

  return (
    <main className="sheet gp">
      <header className="gp-head">
        <div>
          <h1>{party.name || 'Party'}</h1>
          <small>
            {people(here)} here · you are <b>{party.you.nick}</b>
          </small>
        </div>
        {confirmLeave ? (
          <span className="gp-leave">
            <button type="button" className="pp-btn is-on" onClick={onLeave}>
              Leave
            </button>
            <button type="button" className="pp-btn" onClick={() => setConfirmLeave(false)}>
              Stay
            </button>
          </span>
        ) : (
          <button type="button" className="pp-btn" onClick={() => setConfirmLeave(true)}>
            Leave
          </button>
        )}
      </header>

      <NowPlaying party={party} onSkip={() => void skip()} skipWait={skipWait} busy={skipping || actions.blocked} />
      <Search party={party} actions={actions} />

      <section aria-label="Coming up">
        <h2>Coming up</h2>
        {entries.length === 0 ? (
          <p className="gp-hint">
            Nothing is waiting. {party.rules.flowFill ? 'The host’s Flow fills in until someone adds a song.' : 'Search above and add the first song.'}
          </p>
        ) : (
          <ol className="gp-list">
            {entries.map((entry) => (
              <EntryRow key={entry.id} entry={entry} votes={party.rules.votes} actions={actions} />
            ))}
          </ol>
        )}
        {party.you.maxPending > 0 && (
          <p className="gp-fine">
            {party.you.pending} of {party.you.maxPending} of your songs waiting.
          </p>
        )}
      </section>
      {isMock && <p className="gp-fine">Demo party: the friends, the votes and the songs are made up, and nothing plays.</p>}
    </main>
  );
}

/* ---------- page ---------- */

export function Guest() {
  const [stage, setStage] = useState<Stage>('checking');
  const [why, setWhy] = useState<Over>('unknown');
  const [problem, setProblem] = useState('');
  const [party, setParty] = useState<PartySnapshot | null>(null);
  const [blockedUntil, setBlockedUntil] = useState(0);
  const blockedFor = useCountdown(blockedUntil);
  const ended = useRef(false);
  const stageNow = useRef(stage);
  stageNow.current = stage;

  const over = useCallback((reason: Over) => {
    // Leaving lets go of the token itself (see PartyBackend.leave).
    if (reason !== 'left') clearToken();
    setWhy(reason);
    setStage('over');
  }, []);

  /** Answers and stream events race: only a snapshot at least as new as the one on screen is taken. */
  const show = useCallback((snapshot: PartySnapshot) => {
    setParty((current) => {
      const kept = newerSnapshot(current, snapshot);
      ended.current = kept.ended;
      return kept;
    });
  }, []);

  /** What a failed call says about this guest's place at the party; true when it settled the matter. */
  const settle = useCallback(
    (error: unknown): boolean => {
      if (!(error instanceof ApiError)) return false;
      if (error.status === 410) over('ended');
      // 401: the session is gone. A bare 403 (no party reason): this token is not a guest of a running party.
      // The stream is about to say why; it gets a moment to do so before this settles for "unknown".
      else if (error.status === 401 || (error.status === 403 && error.message !== 'not_allowed')) {
        window.setTimeout(() => stageNow.current === 'party' && over('unknown'), 1500);
      } else return false;
      return true;
    },
    [over],
  );

  const check = useCallback(() => {
    setStage('checking');
    const control = new AbortController();
    guestParty.resume(control.signal).then(
      (snapshot) => {
        if (!snapshot) return setStage('entry');
        if (snapshot.ended) return over('ended');
        show(snapshot);
        setStage('party');
      },
      (error: unknown) => {
        if (isAbort(error) || control.signal.aborted) return;
        if (error instanceof ApiError && error.status === 410) return over('ended');
        // Only an answer that says the place is gone gives the token up (an old token from a
        // party that is over, a kicked guest): then the form is the way back in.
        if (error instanceof ApiError && isFinalStatus(error.status)) {
          clearToken();
          return setStage('entry');
        }
        // Anything else (no answer, a busy or failing host) may pass: keep the place and offer a retry.
        setProblem(explain(error));
        setStage('unreachable');
      },
    );
    return () => control.abort();
  }, [over, show]);

  useEffect(check, [check]);

  // Live snapshots while at the party.
  useEffect(() => {
    if (stage !== 'party') return;
    return guestParty.follow({
      onParty: (snapshot) => (snapshot.ended ? over('ended') : show(snapshot)),
      // The host says why. An older host does not: then the last snapshot tells when the party itself is over.
      onEnd: (reason) => over(reason || (ended.current ? 'ended' : 'unknown')),
    });
  }, [stage, over, show]);

  const actions = useMemo<Actions>(
    () => ({
      blocked: blockedFor > 0,
      async run(call) {
        try {
          const snapshot = await call();
          if (snapshot) show(snapshot);
          return true;
        } catch (error) {
          if (settle(error)) return false;
          if (error instanceof ApiError && error.status === 429 && error.message !== 'skip_cooldown') {
            setBlockedUntil(Date.now() + (error.retryAfter || 2) * 1000);
          }
          notify(explain(error));
          return false;
        }
      },
    }),
    [blockedFor, settle, show],
  );

  const leave = () => {
    over('left');
    void guestParty.leave();
  };

  const backdrop = useMemo<BackdropContent>(() => {
    const title = stage === 'party' ? (party?.nowPlaying?.track.title ?? '') : '';
    return title
      ? { id: party?.nowPlaying?.playId || title, words: backdropWords(title), inks: IDLE_INKS }
      : { id: 'party', words: ['Join', 'The', 'Party'], inks: IDLE_INKS };
  }, [stage, party?.nowPlaying?.playId, party?.nowPlaying?.track.title]);

  return (
    <>
      <Backdrop content={backdrop} />
      <div className={`solo gp-page${stage === 'party' ? ' is-party' : ''}`}>
        {stage === 'checking' && (
          <main className="sheet pp-entry" role="status">
            <h1>One moment</h1>
            <p>Looking for the party…</p>
          </main>
        )}
        {stage === 'unreachable' && (
          <main className="sheet pp-entry" role="alert">
            <h1>Cannot reach the party</h1>
            <p>{problem} Your place at the party is kept; try again in a moment.</p>
            <button type="button" className="pp-primary" onClick={check}>
              Try again
            </button>
          </main>
        )}
        {stage === 'entry' && (
          <JoinForm
            onJoined={(snapshot) => {
              show(snapshot);
              setStage('party');
            }}
          />
        )}
        {stage === 'party' && party && <PartyView party={party} actions={actions} onLeave={leave} />}
        {stage === 'over' && <OverCard why={why} onAgain={() => setStage('entry')} />}
      </div>
      <Notice />
    </>
  );
}
