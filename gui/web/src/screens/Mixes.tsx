/**
 * Mixes: the listener's own varied Flows. A mix plays lanes in turns (their
 * own Flow, the Flow of a Family profile, radios from artists they pick), and
 * the engine keeps it going like Flow. `/mixes` lists them, `/mixes/new` and
 * `/mixes/<id>` edit one. A joined device gets the list only, to start a mix: making, editing and deleting one,
 * the Family profiles and private mode are the computer's, and the engine refuses them to a device.
 */
import { useEffect, useMemo, useRef, useState } from 'react';
import { api, isAbort } from '../api/client';
import { isMock } from '../api/config';
import type { ApiMix, ApiMixLane, ApiMixProfile, ApiMixSeed } from '../api/types';
import {
  MAX_LABEL,
  MAX_LANES,
  MAX_NAME,
  MIX_MODES,
  WEIGHTS,
  addArtist,
  addSeedLane,
  draftBody,
  draftOf,
  draftProblem,
  hasFlow,
  hasProfile,
  hasSeedLane,
  laneLine,
  mixLine,
  privateLine,
  removeLane,
  setLane,
  spotifyBusy,
  spotifyLine,
  toggleFlow,
  toggleProfile,
} from '../data/mixes';
import type { MixDraft } from '../data/mixes';
import { Toggle } from '../components/bits';
import { Icon } from '../components/Icon';
import { ModeChoice } from '../components/MixMode';
import { startMix } from '../components/shell';
import { Empty, ErrorState, Loading } from '../components/states';
import { Link, goBack, navigate } from '../router';
import { mixes, useMixes } from '../state/mixes';
import { useIsDevice } from '../state/session';
import '../styles/blocklist.css';

export function Mixes({ id, fromSuggestion = false }: { id?: string; fromSuggestion?: boolean }) {
  const status = useMixes((s) => s.status);
  const error = useMixes((s) => s.error);
  const device = useIsDevice();
  useEffect(() => {
    mixes.ensure();
  }, []);
  if (status === 'error') return <ErrorState message={error || 'The mixes could not be loaded.'} onRetry={mixes.reload} />;
  if (status !== 'ready') return <Loading label={device ? 'Loading the mixes' : 'Loading your mixes'} rows={4} />;
  // The editor is the computer's: `/mixes/new` or `/mixes/<id>` on a joined device shows the list.
  if (device) return <DeviceMixList />;
  if (id) return <MixEditor key={id} id={id === 'new' ? '' : id} fromSuggestion={fromSuggestion} />;
  return <MixList />;
}

/* ---------- the list ---------- */

function PrivateSetting() {
  const state = useMixes((s) => s.private);
  const on = state.on && state.endsAt > Date.now();
  return (
    <div className="setting mixes-private">
      <div>
        <b>Private mode</b>
        <small>{privateLine(state)} Likes still count. Ends by itself after 6 hours.</small>
      </div>
      <Toggle label="Private mode" on={on} onChange={(next) => mixes.setPrivate(next)} />
    </div>
  );
}

function MixRow({ mix, suggested, playOnly }: { mix: ApiMix; suggested?: boolean; playOnly?: boolean }) {
  const [busy, setBusy] = useState(false);
  const keep = async (play: boolean) => {
    setBusy(true);
    const { id: _id, ...body } = mix;
    void _id;
    const saved = await mixes.save('', body);
    setBusy(false);
    if (saved && play) startMix(saved.id, saved.name);
  };
  return (
    <li className="tuned-row mixes-row">
      <span className="mixes-glyph" aria-hidden="true">
        <Icon name="flow" size={22} />
      </span>
      <div className="tuned-row-text">
        <b>{mix.name}</b>
        <small>{mixLine(mix)}</small>
      </div>
      {suggested ? (
        <>
          <button type="button" className="pill is-primary" disabled={busy} onClick={() => void keep(true)}>
            Save and play
          </button>
          <Link className="pill" to="/mixes/new?from=suggestion">
            Change
          </Link>
        </>
      ) : (
        <>
          <button type="button" className="pill is-primary" onClick={() => startMix(mix.id, mix.name)}>
            <Icon name="play" size={16} />
            Play
          </button>
          {!playOnly && (
            <Link className="pill" to={`/mixes/${encodeURIComponent(mix.id)}`}>
              Edit
            </Link>
          )}
        </>
      )}
    </li>
  );
}

function MixList() {
  const data = useMixes((s) => s.data);
  const saved = data.mixes ?? [];
  return (
    <div className="tuned-screen mixes-screen">
      <div className="tuned-top">
        <h1>Mixes</h1>
        <Link className="pill is-primary" to="/mixes/new">
          <Icon name="plus" size={16} />
          New mix
        </Link>
      </div>
      <p className="tuned-lead">
        A mix takes turns between lanes you pick: your Flow, the Flow of a Family profile, radios from artists you like. Never more than three in a
        row from one lane, and never the same artist twice in ten tracks.
      </p>
      <PrivateSetting />
      {data.suggestion && saved.length === 0 && (
        <section className="tuned-group" aria-label="Suggested">
          <h2>Suggested</h2>
          <ul className="tuned-list">
            <MixRow mix={data.suggestion} suggested />
          </ul>
        </section>
      )}
      <section className="tuned-group" aria-label="Your mixes">
        <h2>Your mixes</h2>
        {saved.length === 0 ? (
          <Empty title="No mixes yet">Make one with New mix, or keep the suggestion above.</Empty>
        ) : (
          <ul className="tuned-list">
            {saved.map((m) => (
              <MixRow key={m.id} mix={m} />
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}

/** The list on a joined device: the mixes saved on the computer, to start one. */
function DeviceMixList() {
  const saved = useMixes((s) => s.data.mixes) ?? [];
  return (
    <div className="tuned-screen mixes-screen">
      <div className="tuned-top">
        <h1>Mixes</h1>
      </div>
      <p className="tuned-lead">
        The Flow mixes saved on the computer. Start one here; while it plays, Flow has the switch between Comfy and Discover. Mixes are made and
        changed on the computer.
      </p>
      <section className="tuned-group" aria-label="Mixes">
        {saved.length === 0 ? (
          <Empty title="No mixes yet">Mixes are made on the computer.</Empty>
        ) : (
          <ul className="tuned-list">
            {saved.map((m) => (
              <MixRow key={m.id} mix={m} playOnly />
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}

/* ---------- the editor ---------- */

function WeightChips({ lane, onChange }: { lane: ApiMixLane; onChange: (weight: number) => void }) {
  const weight = lane.weight && lane.weight > 0 ? lane.weight : 1;
  return (
    <div className="mixes-weights" role="radiogroup" aria-label={`How often ${lane.label} plays`}>
      {WEIGHTS.map((w) => (
        <button key={w} type="button" role="radio" aria-checked={weight === w} className={`chip${weight === w ? ' is-on' : ''}`} onClick={() => onChange(w)}>
          ×{w}
        </button>
      ))}
    </div>
  );
}

/** Find artists to seed a lane with. */
function ArtistSearch({ onPick }: { onPick: (artist: ApiMixSeed) => void }) {
  const [query, setQuery] = useState('');
  const [found, setFound] = useState<ApiMixSeed[]>([]);
  useEffect(() => {
    const q = query.trim();
    if (q.length < 2 || isMock) {
      setFound([]);
      return;
    }
    const control = new AbortController();
    const timer = window.setTimeout(() => {
      api.search(q, control.signal).then(
        (r) => setFound((r.artists ?? []).slice(0, 5).map((a) => ({ id: a.id, name: a.name }))),
        (error: unknown) => {
          if (!isAbort(error)) setFound([]);
        },
      );
    }, 300);
    return () => {
      window.clearTimeout(timer);
      control.abort();
    };
  }, [query]);
  return (
    <div className="mixes-search">
      <input className="mixes-input" type="search" placeholder="Add an artist" aria-label="Search for an artist to add" value={query} onChange={(e) => setQuery(e.target.value)} />
      {found.length > 0 && (
        <div className="chip-row">
          {found.map((a) => (
            <button
              key={a.id}
              type="button"
              className="chip"
              onClick={() => {
                onPick(a);
                setQuery('');
              }}
            >
              <Icon name="plus" size={16} />
              {a.name}
            </button>
          ))}
        </div>
      )}
    </div>
  );
}

function LaneRow({
  lane,
  profiles,
  onChange,
  onPick,
  onRemove,
}: {
  lane: ApiMixLane;
  profiles: ApiMixProfile[];
  onChange: (patch: Partial<ApiMixLane>) => void;
  onPick: (artist: ApiMixSeed) => void;
  onRemove: () => void;
}) {
  return (
    <li className="mixes-lane">
      <div className="mixes-lane-head">
        <input
          className="mixes-input mixes-label"
          value={lane.label}
          maxLength={MAX_LABEL}
          aria-label="Lane name, shown as “from …” on the queue"
          onChange={(e) => onChange({ label: e.target.value })}
        />
        <WeightChips lane={lane} onChange={(weight) => onChange({ weight })} />
        <button type="button" className="icon-btn tuned-remove" aria-label={`Remove the ${lane.label} lane`} title="Remove lane" onClick={onRemove}>
          <Icon name="close" size={18} />
        </button>
      </div>
      <small className="mixes-lane-line">{laneLine(lane, profiles)}</small>
      {lane.kind === 'seeds' && <ArtistSearch onPick={onPick} />}
    </li>
  );
}

/** One Family profile: in the mix or not, with the listener's style label for it. */
function ProfileRow({ profile, draft, setDraft }: { profile: ApiMixProfile; draft: MixDraft; setDraft: (d: MixDraft) => void }) {
  const [label, setLabel] = useState(profile.label);
  const on = hasProfile(draft, profile.id);
  const commit = () => {
    const next = label.trim().slice(0, MAX_LABEL);
    if (next === profile.label) return;
    mixes.setProfile(profile.id, { label: next });
    // The lane of this profile, when it is in the mix, takes the new label too.
    const at = draft.lanes.findIndex((l) => l.kind === 'profile' && l.profileId === profile.id);
    if (at >= 0) setDraft(setLane(draft, at, { label: next || profile.name }));
  };
  return (
    <li className="tuned-row mixes-profile">
      <span className="mixes-glyph" aria-hidden="true">
        {profile.picture ? <img src={profile.picture} alt="" width={44} height={44} /> : profile.name.charAt(0).toUpperCase()}
      </span>
      <div className="tuned-row-text">
        <b>{profile.name}</b>
        <input
          className="mixes-input"
          placeholder="Style, for example Techno"
          aria-label={`Style of ${profile.name}`}
          value={label}
          maxLength={MAX_LABEL}
          onChange={(e) => setLabel(e.target.value)}
          onBlur={commit}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault();
              commit();
            }
          }}
        />
      </div>
      <Toggle
        label={`${profile.name}'s Flow in this mix`}
        on={on}
        onChange={(next) => setDraft(toggleProfile(draft, { ...profile, label: label.trim() }, next))}
      />
    </li>
  );
}

function SpotifyImport({ draft, setDraft }: { draft: MixDraft; setDraft: (d: MixDraft) => void }) {
  const status = useMixes((s) => s.spotify);
  const imported = useMixes((s) => s.data.import);
  useEffect(() => {
    mixes.spotifyCheck();
    return mixes.spotifyStopWatching;
  }, []);
  const busy = spotifyBusy(status);
  const lanes = imported?.lanes ?? [];
  return (
    <section className="tuned-group" aria-label="From Spotify">
      <h2>From Spotify</h2>
      <div className="setting">
        <div>
          <b>Import from Spotify</b>
          <small>{spotifyLine(status)}</small>
        </div>
        {busy ? (
          <button type="button" className="pill" onClick={mixes.spotifyCancel}>
            Cancel
          </button>
        ) : (
          <button type="button" className="pill" disabled={status?.configured === false} onClick={mixes.spotifyStart}>
            {imported ? 'Import again' : 'Import from Spotify'}
          </button>
        )}
      </div>
      {lanes.length > 0 && (
        <ul className="tuned-list">
          {lanes.map((lane) => {
            const added = hasSeedLane(draft, lane);
            return (
              <li key={lane.id ?? lane.label} className="tuned-row mixes-row">
                <span className="mixes-glyph" aria-hidden="true">
                  <Icon name="radio" size={22} />
                </span>
                <div className="tuned-row-text">
                  <b>{lane.label}</b>
                  <small>{laneLine(lane, [])}</small>
                </div>
                <button
                  type="button"
                  className={`chip${added ? ' is-on' : ''}`}
                  disabled={added || draft.lanes.length >= MAX_LANES}
                  onClick={() => setDraft(addSeedLane(draft, lane))}
                >
                  <Icon name={added ? 'check' : 'plus'} size={16} />
                  {added ? 'Added' : 'Add lane'}
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

function MixEditor({ id, fromSuggestion }: { id: string; fromSuggestion: boolean }) {
  const data = useMixes((s) => s.data);
  const profiles = useMemo(() => (data.profiles ?? []).filter((p) => !p.hidden), [data.profiles]);
  const existing = id ? (data.mixes ?? []).find((m) => m.id === id) ?? null : null;
  const [draft, setDraft] = useState<MixDraft>(() => draftOf(existing ?? (fromSuggestion && !id ? data.suggestion : null)));
  const [saving, setSaving] = useState(false);
  const nameRef = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (!id) nameRef.current?.focus();
  }, [id]);

  if (id && !existing) {
    return (
      <div className="tuned-screen mixes-screen">
        <Empty title="This mix is gone">It was deleted, maybe from another window.</Empty>
      </div>
    );
  }

  const problem = draftProblem(draft);
  const save = async (play: boolean) => {
    if (problem || saving) return;
    setSaving(true);
    const saved = await mixes.save(id, draftBody(draft));
    setSaving(false);
    if (!saved) return;
    if (play) startMix(saved.id, saved.name);
    else navigate('/mixes', { replace: true });
  };
  const remove = async () => {
    if (!existing || saving) return;
    setSaving(true);
    const ok = await mixes.remove(existing.id);
    setSaving(false);
    if (ok) navigate('/mixes', { replace: true });
  };
  const full = draft.lanes.length >= MAX_LANES;

  return (
    <form
      className="tuned-screen mixes-screen mixes-editor"
      onSubmit={(e) => {
        e.preventDefault();
        void save(false);
      }}
    >
      <div className="tuned-top">
        <h1>{id ? 'Edit mix' : 'New mix'}</h1>
      </div>
      <label className="mixes-name">
        <span>Name</span>
        <input
          ref={nameRef}
          className="mixes-input"
          value={draft.name}
          maxLength={MAX_NAME}
          placeholder="Metal + Techno + Chill"
          onChange={(e) => setDraft({ ...draft, name: e.target.value })}
        />
      </label>

      <section className="tuned-group" aria-label="Lanes">
        <h2>Lanes</h2>
        <p className="tuned-lead">They take turns. ×2 and ×3 play a lane more often.</p>
        <div className="setting">
          <div>
            <b>Your Flow</b>
            <small>What Deezer picks for you</small>
          </div>
          <Toggle label="Your Flow in this mix" on={hasFlow(draft)} onChange={(on) => setDraft(toggleFlow(draft, on))} />
        </div>
        {draft.lanes.length > 0 && (
          <ul className="tuned-list mixes-lanes">
            {draft.lanes.map((lane, i) => (
              <LaneRow
                key={`${lane.kind}:${lane.profileId ?? ''}:${i}`}
                lane={lane}
                profiles={data.profiles ?? []}
                onChange={(patch) => setDraft(setLane(draft, i, patch))}
                onPick={(artist) => setDraft(addArtist(draft, i, artist))}
                onRemove={() => setDraft(removeLane(draft, i))}
              />
            ))}
          </ul>
        )}
        <button
          type="button"
          className="pill mixes-add"
          disabled={full}
          onClick={() => setDraft(addSeedLane(draft, { kind: 'seeds', label: 'Picked', artists: [] }))}
        >
          <Icon name="plus" size={16} />
          Lane from artists
        </button>
      </section>

      {profiles.length > 0 && (
        <section className="tuned-group" aria-label="Family profiles">
          <h2>Family profiles</h2>
          <p className="tuned-lead">Their Flow joins the mix. Name the style of each one; the name shows on the queue.</p>
          <ul className="tuned-list">
            {profiles.map((p) => (
              <ProfileRow key={p.id} profile={p} draft={draft} setDraft={setDraft} />
            ))}
          </ul>
        </section>
      )}

      <SpotifyImport draft={draft} setDraft={setDraft} />

      <section className="tuned-group" aria-label="Listening">
        <h2>Listening</h2>
        <div className="setting">
          <div>
            <b>Mode</b>
            <small>{MIX_MODES.find((m) => m.mode === draft.mode)?.hint}</small>
          </div>
          <ModeChoice value={draft.mode} onChange={(mode) => setDraft({ ...draft, mode })} label="Mode of this mix" />
        </div>
        <div className="setting">
          <div>
            <b>Don't learn from this mix</b>
            <small>Its plays are not reported to Deezer and not kept in your history, so your Flow stays as it is.</small>
          </div>
          <Toggle label="Don't learn from this mix" on={!draft.learn} onChange={(off) => setDraft({ ...draft, learn: !off })} />
        </div>
      </section>

      <div className="mixes-actions">
        {problem && <small className="mixes-problem">{problem}</small>}
        <span className="spacer" />
        {existing && (
          <button type="button" className="pill" disabled={saving} onClick={() => void remove()}>
            Delete
          </button>
        )}
        <button type="button" className="pill" onClick={() => goBack('/mixes')}>
          Cancel
        </button>
        <button type="submit" className="pill" disabled={!!problem || saving}>
          Save
        </button>
        <button type="button" className="pill is-primary" disabled={!!problem || saving} onClick={() => void save(true)}>
          <Icon name="play" size={16} />
          Save and play
        </button>
      </div>
    </form>
  );
}
