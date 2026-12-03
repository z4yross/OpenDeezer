/**
 * What a device sees on its way in, and when it is not in.
 *
 * Joining needs nothing from the person holding the phone: the link from the
 * computer's code carries the key, and the session exchanges it by itself
 * (state/session.ts). So there is no form here, only what is happening and,
 * when it did not work, what to do about it. In every case that is the same
 * thing: scan the code shown on the computer.
 */
import { waitText, useCountdown } from '../remote/ui';
import { session, useSession } from '../state/session';
import type { Outside as Why } from '../state/session';

/** The key of the opened link is being exchanged for a session. */
export function Joining() {
  return (
    <main className="sheet pp-entry" role="status" aria-live="polite">
      <h1>Joining</h1>
      <p>Connecting this phone to the music on the computer.</p>
    </main>
  );
}

const WHERE = 'On the computer, open Remote in OpenDeezer and scan the code shown there with this phone’s camera.';

const words: Record<Why, { title: string; body: string }> = {
  none: { title: 'Scan the code on the computer', body: `This phone is not connected yet. ${WHERE}` },
  link: {
    title: 'This link no longer works',
    body: `The code on the computer was replaced or switched off since this link was made. ${WHERE}`,
  },
  wait: {
    title: 'Wait a moment',
    body: 'There were too many attempts to join from this network, so the computer is holding new ones back for a bit.',
  },
  full: {
    title: 'No room for another device',
    body: 'As many devices as the computer takes are connected. Remove one under Remote on the computer, then try again.',
  },
  ended: {
    title: 'This phone is no longer connected',
    body: `It was removed on the computer, or the code there was replaced or switched off. ${WHERE}`,
  },
  left: { title: 'Disconnected', body: 'This phone no longer controls the music. To join again, scan the code under Remote on the computer.' },
};

/** Not connected to the computer: never joined, a link that no longer works, or a session that ended. */
export function Outside() {
  const why = useSession((s) => s.outside);
  const retryAt = useSession((s) => s.retryAt);
  const left = useCountdown(retryAt);
  const text = words[why];
  // Only these two can change by trying the same link again; it is still in memory for that.
  const again = why === 'wait' || why === 'full';
  return (
    <main className="sheet pp-entry" role="status">
      <h1>{text.title}</h1>
      <p>{text.body}</p>
      {again && (
        <button type="button" className="pp-primary" disabled={left > 0} onClick={session.retry}>
          {left > 0 ? `Try again in ${waitText(left)}` : 'Try again'}
        </button>
      )}
      <p className="pp-fine">It works only on the same Wi-Fi as the computer.</p>
    </main>
  );
}
