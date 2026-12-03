/**
 * Shown to a browser that reaches the engine over the network without a
 * session: a phone that is not paired yet, or whose pairing ended. Pairing
 * makes it a remote control with everything the desktop app can do.
 */
import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { linkCode, spendLinkCode } from '../entry';
import { explain } from '../party/ui';
import { session } from '../state/session';

const NAME_KEY = 'opendeezer.remote.name';
/** The engine keeps 40 characters of a device name. */
const NAME_MAX = 40;

const digitsOf = (text: string): string => text.replace(/\D/g, '').slice(0, 6);

const readName = (): string => {
  try {
    return window.localStorage.getItem(NAME_KEY) ?? '';
  } catch {
    return '';
  }
};

export function Pair() {
  const [code, setCode] = useState(() => digitsOf(linkCode()));
  const [name, setName] = useState(readName);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState('');
  const field = useRef<HTMLInputElement>(null);

  const pair = async (value: string) => {
    const digits = digitsOf(value);
    if (!digits) return field.current?.focus();
    setBusy(true);
    setFailure('');
    const label = name.trim();
    try {
      try {
        if (label) window.localStorage.setItem(NAME_KEY, label);
      } catch {
        // The name is simply asked for again next time.
      }
      await session.pair(digits, label);
    } catch (error) {
      setFailure(explain(error));
      setBusy(false);
      field.current?.focus();
    }
  };

  // Opened from the QR code: the code is already here, so pair straight away. It is tried
  // once: spent here, and by the session as soon as there is one, so a later return to
  // this screen (a disconnect, a revoked pairing) never sends an old code again.
  useEffect(() => {
    const fromLink = digitsOf(linkCode());
    if (!fromLink) return;
    spendLinkCode();
    void pair(fromLink);
  }, []);

  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!busy) void pair(code);
  };

  return (
    <main className="sheet pp-entry">
      <h1>Pair this phone</h1>
      <p>
        On the computer, open <b>Phone &amp; party</b>, choose <b>Pair a phone</b> and type the six digits shown there. This phone then
        controls the music playing on that computer.
      </p>
      <form onSubmit={submit}>
        <label htmlFor="pair-code">Pairing code</label>
        <input
          id="pair-code"
          ref={field}
          className="pp-input pp-code-input"
          inputMode="numeric"
          autoComplete="one-time-code"
          placeholder="000000"
          value={code}
          disabled={busy}
          aria-describedby={failure ? 'pair-error' : undefined}
          aria-invalid={failure ? true : undefined}
          // Anything that is not a digit is dropped first, so a pasted "123 456 " keeps all six.
          onChange={(e) => setCode(digitsOf(e.target.value))}
        />
        <label htmlFor="pair-name">Name for this phone (optional)</label>
        <input
          id="pair-name"
          className="pp-input"
          maxLength={NAME_MAX}
          autoComplete="off"
          spellCheck={false}
          placeholder="Shown in the computer’s device list"
          value={name}
          disabled={busy}
          onChange={(e) => setName(e.target.value)}
        />
        <button type="submit" className="pp-primary" disabled={busy}>
          {busy ? 'Pairing' : 'Pair'}
        </button>
      </form>
      {failure && (
        <p id="pair-error" className="pp-error" role="alert">
          {failure}
        </p>
      )}
      <p className="pp-fine">
        The connection stays inside your Wi-Fi and is not encrypted. Pair only on a network you trust. Here to add songs to a party
        instead? Ask the host for the party link.
      </p>
    </main>
  );
}
