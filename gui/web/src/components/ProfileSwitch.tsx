/**
 * Who is listening, for a Deezer Family account: a top bar chip that opens the
 * list of profiles, and the same list as a row of Settings > Account. Both
 * render nothing when the account has no profiles.
 */
import { useEffect, useId, useRef, useState } from 'react';
import type { Profile } from '../api/types';
import { chooseProfile, useProfiles } from '../state/profiles';

function Avatar({ profile }: { profile: Profile }) {
  const [broken, setBroken] = useState(false);
  if (profile.picture && !broken) {
    return <img className="profile-avatar" src={profile.picture} alt="" width={22} height={22} onError={() => setBroken(true)} />;
  }
  return (
    <span className="profile-avatar" aria-hidden="true">
      {(profile.name.trim().charAt(0) || '?').toUpperCase()}
    </span>
  );
}

const captionOf = (p: Profile): string => (p.kid ? 'Kids profile' : p.admin ? 'Account owner' : '');

const NOTE = 'Switching stops the music and clears the queue.';

/** The profiles as radio buttons; `onPicked` runs when one was chosen. */
function ProfileOptions({ list, switching, onPicked }: { list: Profile[]; switching: string; onPicked?: () => void }) {
  return (
    <>
      {list.map((p) => {
        const caption = p.id === switching ? 'Switching' : captionOf(p);
        return (
          <button
            key={p.id}
            type="button"
            role="radio"
            aria-checked={p.current}
            className={`profile-option${p.current ? ' is-on' : ''}`}
            disabled={switching !== ''}
            onClick={() => {
              onPicked?.();
              void chooseProfile(p.id);
            }}
          >
            <Avatar profile={p} />
            <span>
              <b>{p.name}</b>
              {caption && <small>{caption}</small>}
            </span>
          </button>
        );
      })}
    </>
  );
}

export function ProfileChip() {
  const { list, current, switching } = useProfiles();
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const menuId = useId();

  useEffect(() => {
    if (!open) return;
    const onDown = (e: PointerEvent) => {
      if (root.current && !root.current.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setOpen(false);
    };
    document.addEventListener('pointerdown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('pointerdown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [open]);

  if (!current) return null;
  const target = list.find((p) => p.id === switching);

  return (
    <div className="chip-pop status-wide" ref={root}>
      <button
        type="button"
        className={`chip profile-chip${open ? ' is-open' : ''}`}
        aria-haspopup="true"
        aria-expanded={open}
        aria-controls={open ? menuId : undefined}
        aria-label={`Listening as ${current.name}. Switch profile`}
        title="Profile: who is listening"
        onClick={() => setOpen((v) => !v)}
      >
        <Avatar profile={target ?? current} />
        <span className="profile-chip-name">{target ? 'Switching' : current.name}</span>
      </button>
      {open && (
        <div className="sheet chip-menu" id={menuId} role="radiogroup" aria-label="Who is listening">
          <ProfileOptions list={list} switching={switching} onPicked={() => setOpen(false)} />
          <p className="chip-menu-note">{NOTE}</p>
        </div>
      )}
    </div>
  );
}

/** Settings > Account: the same choice where the top bar has no room for the chip (a phone). */
export function ProfileSetting() {
  const { list, current, switching } = useProfiles();
  if (!current) return null;
  return (
    <div className="setting profile-setting">
      <div>
        <b>Listening as {current.name}</b>
        <small>The profiles of this Deezer Family account. Each has its own Flow, kept tracks and playlists. {NOTE}</small>
      </div>
      <div className="profile-list" role="radiogroup" aria-label="Who is listening">
        <ProfileOptions list={list} switching={switching} />
      </div>
    </div>
  );
}
