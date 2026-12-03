/**
 * A paired phone while the computer has no Deezer session. Signing in means
 * handing over the account's ARL cookie, and from a phone that would cross the
 * Wi-Fi unencrypted: so there is no sign-in form here, only where to do it.
 * The screen goes away on its own when the computer signs in (the event
 * stream reports it); the button asks again for the impatient.
 */
import { useState } from 'react';
import { session, useSession } from '../state/session';

export function RemoteSignedOut() {
  const signingIn = useSession((s) => s.auth?.loggingIn ?? false);
  const [checking, setChecking] = useState(false);
  const busy = signingIn || checking;

  const check = () => {
    setChecking(true);
    session.retry();
    // `retry` reconnects; the screen is replaced if it finds a session. Otherwise the button comes back.
    window.setTimeout(() => setChecking(false), 1500);
  };

  return (
    <main className="sheet pp-entry" role="status">
      <h1>Sign in on the computer</h1>
      <p>
        This phone is paired, but the computer is not signed in to Deezer. Open OpenDeezer on the computer and sign in there. This
        screen moves on by itself once it is done.
      </p>
      <button type="button" className="pp-primary" disabled={busy} onClick={check}>
        {signingIn ? 'The computer is signing in' : checking ? 'Checking' : 'Check again'}
      </button>
      <button type="button" className="text-btn pp-more" onClick={() => void session.unpair()}>
        Disconnect this phone
      </button>
      <p className="pp-fine">
        The sign-in is not offered here on purpose: the account cookie would travel over your Wi-Fi without encryption.
      </p>
    </main>
  );
}
