/** The whole "Not for me" list: genres, artists and songs kept out of Flow and the mixes. */
import { BLOCK_KINDS, countLine, countOf, entriesOf, kindTitle } from '../data/blocklist';
import type { BlockEntry, BlockKind } from '../data/blocklist';
import { formatDay } from '../data/format';
import { Toggle } from '../components/bits';
import { Icon } from '../components/Icon';
import { Empty, ErrorState, Loading } from '../components/states';
import { blocklist, useBlocklist } from '../state/blocklist';
import '../styles/blocklist.css';

const kindNote: Record<BlockKind, string> = {
  genre: 'Every track of an album filed under the genre.',
  artist: 'Every track the artist is on, also as a guest.',
  track: 'Just that song.',
};

function added(entry: BlockEntry): string {
  return Number.isFinite(Date.parse(entry.addedAt)) ? `Added ${formatDay(entry.addedAt)}` : '';
}

function Row({ entry }: { entry: BlockEntry }) {
  return (
    <li className={`tuned-row${entry.enabled ? '' : ' is-off'}`}>
      <div>
        <b>{entry.name}</b>
        <small>{[entry.enabled ? 'Tuned out' : 'Set aside: plays again', added(entry)].filter(Boolean).join(' · ')}</small>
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
  const count = countOf(entries, kind);
  return (
    <section className="tuned-group" aria-label={kindTitle[kind]}>
      <div className="tuned-group-head">
        <h2>{kindTitle[kind]}</h2>
        <span>{countLine(kind, count)} tuned out</span>
        {count.on > 0 ? (
          <button type="button" className="text-btn" onClick={() => void blocklist.setAllEnabled(kind, false)}>
            Bring all back
          </button>
        ) : (
          <button type="button" className="text-btn" onClick={() => void blocklist.setAllEnabled(kind, true)}>
            Tune all out
          </button>
        )}
      </div>
      <p className="tuned-note">{kindNote[kind]}</p>
      <ul className="tuned-list">
        {mine.map((entry) => (
          <Row key={`${entry.kind}:${entry.id}`} entry={entry} />
        ))}
      </ul>
    </section>
  );
}

export function TunedOut() {
  const { entries, status } = useBlocklist();
  const anyOn = entries.some((e) => e.enabled);

  let body;
  if (status === 'error') body = <ErrorState message="The list could not be loaded." onRetry={blocklist.ensure} />;
  else if (status !== 'ready') body = <Loading label="Loading the list" rows={4} />;
  else if (entries.length === 0) {
    body = (
      <Empty title="Nothing here yet">
        When Flow sends something you do not want, choose "Not for me" on the playing track and pick the song, the artist or the genre.
      </Empty>
    );
  } else {
    body = BLOCK_KINDS.map((kind) => <Group key={kind} kind={kind} entries={entries} />);
  }

  return (
    <div className="tuned-screen">
      <div className="tuned-top">
        <h1>Not for me</h1>
        {entries.length > 0 && (
          <button type="button" className="pill" onClick={() => void blocklist.setAllEnabled('', !anyOn)}>
            {anyOn ? 'Bring everything back' : 'Tune everything out again'}
          </button>
        )}
      </div>
      <p className="tuned-lead">
        Flow and mixes leave these out. Albums, playlists and anything you pick yourself still play. Switch an entry off to hear it again
        without losing it. The list stays on this computer; nothing is sent to Deezer.
      </p>
      {body}
    </div>
  );
}
