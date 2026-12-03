/** The whole "Not for me" list: genres, artists and songs kept out of Flow and the mixes, and the versions preferred per song. */
import { useEffect, useRef } from 'react';
import { BLOCK_KINDS, entriesOf, kindTitle } from '../data/blocklist';
import type { BlockEntry, BlockKind } from '../data/blocklist';
import { entryLine, newestVersions } from '../data/versions';
import type { VersionEntry } from '../data/versions';
import { Toggle } from '../components/bits';
import { Icon } from '../components/Icon';
import { BlockArtwork } from '../components/NotForMe';
import { Empty, ErrorState, Loading } from '../components/states';
import { useRoute } from '../router';
import { blocklist, useBlocklist } from '../state/blocklist';
import { useVersions, versions } from '../state/versions';
import '../styles/blocklist.css';

const kindLabel: Record<BlockKind, string> = { genre: 'Genre', artist: 'Artist', track: 'Song' };

function Row({ entry }: { entry: BlockEntry }) {
  const sub = entry.kind === 'track' && entry.subtitle ? entry.subtitle : kindLabel[entry.kind];
  return (
    <li className={`tuned-row${entry.enabled ? '' : ' is-off'}`}>
      <BlockArtwork kind={entry.kind} image={entry.image} name={entry.name} size={44} />
      <div className="tuned-row-text">
        <b>{entry.name}</b>
        <small>{entry.enabled ? sub : `${sub} · plays again`}</small>
      </div>
      <Toggle
        label={`Keep ${entry.name} out of Flow and mixes`}
        on={entry.enabled}
        onChange={(on) => void blocklist.setEnabled(entry.kind, entry.id, on)}
      />
      <button
        type="button"
        className="icon-btn tuned-remove"
        aria-label={`Take ${entry.name} off the list`}
        title="Take off the list"
        onClick={() => void blocklist.remove(entry.kind, entry.id)}
      >
        <Icon name="close" size={18} />
      </button>
    </li>
  );
}

function Group({ kind, entries }: { kind: BlockKind; entries: BlockEntry[] }) {
  const mine = entriesOf(entries, kind);
  if (mine.length === 0) return null;
  return (
    <section className="tuned-group" aria-label={kindTitle[kind]}>
      <h2>{kindTitle[kind]}</h2>
      <ul className="tuned-list">
        {mine.map((entry) => (
          <Row key={`${entry.kind}:${entry.id}`} entry={entry} />
        ))}
      </ul>
    </section>
  );
}

function VersionRow({ entry }: { entry: VersionEntry }) {
  const line = entryLine(entry);
  return (
    <li className={`tuned-row${entry.enabled ? '' : ' is-off'}`}>
      <BlockArtwork kind="track" image={entry.image} name={entry.title} size={44} />
      <div className="tuned-row-text">
        <b>{entry.title}</b>
        <small>{entry.enabled ? line : `${line} · any version plays`}</small>
      </div>
      <Toggle label={`Keep the preference for ${entry.title}`} on={entry.enabled} onChange={(on) => void versions.setEnabled(entry.id, on)} />
      <button
        type="button"
        className="icon-btn tuned-remove"
        aria-label={`Any version of ${entry.title}: take it off the list`}
        title="Take off the list"
        onClick={() => void versions.remove(entry.id)}
      >
        <Icon name="close" size={18} />
      </button>
    </li>
  );
}

/** The songs with a preferred recording, or no covers. Opened from a track's "Versions" menu with ?show=versions. */
function VersionsGroup({ entries }: { entries: VersionEntry[] }) {
  const ref = useRef<HTMLElement>(null);
  const shown = useRoute().query.get('show') === 'versions';
  useEffect(() => {
    if (shown && entries.length > 0) ref.current?.scrollIntoView({ block: 'start' });
  }, [shown, entries.length > 0]);
  if (entries.length === 0) return null;
  return (
    <section className="tuned-group" aria-label="Versions" ref={ref}>
      <h2>Versions</h2>
      <ul className="tuned-list">
        {newestVersions(entries).map((entry) => (
          <VersionRow key={entry.id} entry={entry} />
        ))}
      </ul>
    </section>
  );
}

export function TunedOut() {
  const { entries, status } = useBlocklist();
  const { entries: preferred } = useVersions();
  const anyOn = entries.some((e) => e.enabled);

  let body;
  if (status === 'error') body = <ErrorState message="The list could not be loaded." onRetry={blocklist.ensure} />;
  else if (status !== 'ready') body = <Loading label="Loading the list" rows={4} />;
  else if (entries.length === 0 && preferred.length === 0) {
    body = (
      <Empty title="Nothing here yet">
        On Flow, open "Not for me" to keep a genre out, or the song or artist that is playing. A track's "Versions" sets which recording of a song
        plays.
      </Empty>
    );
  } else {
    body = (
      <>
        {BLOCK_KINDS.map((kind) => (
          <Group key={kind} kind={kind} entries={entries} />
        ))}
        <VersionsGroup entries={preferred} />
      </>
    );
  }

  return (
    <div className="tuned-screen">
      <div className="tuned-top">
        <h1>Not for me</h1>
        {anyOn && (
          <button type="button" className="pill" onClick={() => void blocklist.setAllEnabled('', false)}>
            Bring everything back
          </button>
        )}
      </div>
      <p className="tuned-lead">
        Switched on: kept out of Flow and mixes. Switch off to hear it again without losing it. Albums, playlists and what you pick still play.
      </p>
      {body}
    </div>
  );
}
