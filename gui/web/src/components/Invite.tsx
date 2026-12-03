/**
 * "Invite to play" on the owner's phone (o90): a QR code that friends on the
 * same Wi-Fi scan with a plain browser to put music on the device that plays,
 * usually the computer. They join that device like any phone that scans its
 * own Remote code, with the same limits: the music, never the account.
 *
 * - InviteCard: the Remote screen's card, on the phone app.
 * - InviteButton: a line under "Play on" (the Connect device list), on the phone app.
 * - InviteDialog: the code, full screen, mounted once by the app. It also asks the other devices, once, whether
 *   joining is on there, so an invite left open before the app restarted shows again with its Stop.
 */
import { useCallback, useEffect } from 'react';
import type { ConnectDevice } from '../api/connect';
import { BigCode } from '../remote/ui';
import { otherDevices, useConnect } from '../state/connect';
import { dismissInvite, hideInvite, openInvite, restoreInvite, stopInvite, useInvite } from '../state/invite';
import type { InviteView } from '../state/invite';
import { inviteTarget, isPhoneHere, stillOnText } from '../state/inviteTarget';
import { useSession } from '../state/session';

/**
 * On the phone app: whether to offer invites at all, and the device to invite to (null with none around).
 * Never in a browser that joined a device, nor on the computer (its Remote screen has its own code).
 */
function useInviteTarget(): { offered: boolean; target: ConnectDevice | null } {
  const joined = useSession((s) => s.device);
  const status = useConnect((v) => v.status);
  const offered = !joined && isPhoneHere(status) && !!status?.running;
  return { offered, target: offered ? inviteTarget(status) : null };
}

/** The line that says how the invite on screen is. */
function onText(invite: InviteView): string {
  if (invite.stopFailed) return `Still on: the last Stop did not reach ${invite.name}. Friends can join until it does. Try again.`;
  if (!invite.opened) return `Joining is on at ${invite.name}, switched on there: show its code to friends on the same Wi-Fi. It stays on until you turn off "Let phones join" in Remote on ${invite.name}.`;
  return `On. Friends on the same Wi-Fi as ${invite.name} scan the code and put music on it. Stop when you are done: they are disconnected.`;
}

/** Stop for an invite that switched joining on; for the owner's own link, only forgetting it here. */
function StopButton({ invite, primary = false }: { invite: InviteView; primary?: boolean }) {
  const cls = `pill pp-tap${primary ? ' is-primary' : ''}`;
  if (!invite.opened) {
    return (
      <button type="button" className={cls} disabled={invite.busy} onClick={dismissInvite} title={stillOnText(invite.name)}>
        Done
      </button>
    );
  }
  return (
    <button type="button" className={cls} disabled={invite.busy} onClick={() => void stopInvite()}>
      {invite.busy ? 'Stopping…' : invite.stopFailed ? 'Retry Stop' : 'Stop inviting'}
    </button>
  );
}

export function InviteCard() {
  const { offered, target } = useInviteTarget();
  const invite = useInvite((v) => v);
  if (!offered) return null;
  const on = invite.url !== '';
  return (
    <div className="pp-card">
      <div className="pp-line">
        <div>
          <b>Invite friends to play</b>
          <small role={invite.stopFailed ? 'alert' : undefined}>
            {on
              ? onText(invite)
              : target
                ? `Show a code your friends scan with their phone’s camera, no app needed. They join ${target.name}, where the music plays, and can search, queue and skip. Not your account or your settings.`
                : 'Open OpenDeezer on your computer, signed in to the same Deezer account and on the same Wi-Fi, to invite friends to play on it.'}
          </small>
        </div>
      </div>
      {on ? (
        <div className="actions">
          <button type="button" className="pill is-primary pp-tap" disabled={invite.busy} onClick={() => void openInvite(invite.device, invite.name)}>
            Show the code
          </button>
          <StopButton invite={invite} />
        </div>
      ) : (
        target && (
          <div className="actions">
            <button type="button" className="pill is-primary pp-tap" disabled={invite.busy} onClick={() => void openInvite(target.id, target.name)}>
              {invite.busy ? `Asking ${target.name}…` : 'Invite to play'}
            </button>
          </div>
        )
      )}
    </div>
  );
}

/** Under the device list: invite friends to the device that plays, or show the code of the invite that is on. */
export function InviteButton({ onDone }: { onDone?: () => void }) {
  const { offered, target } = useInviteTarget();
  const invite = useInvite((v) => v);
  if (!offered) return null;
  const on = invite.url !== '';
  const to = on ? { id: invite.device, name: invite.name } : target;
  if (!to) return null;
  return (
    <button
      type="button"
      className="text-btn connect-invite"
      disabled={invite.busy}
      onClick={() => {
        onDone?.();
        void openInvite(to.id, to.name);
      }}
    >
      {on ? `Show the invite code for ${to.name}` : `Invite friends to play on ${to.name}`}
    </button>
  );
}

export function InviteDialog() {
  const invite = useInvite((v) => v);
  const { offered } = useInviteTarget();
  const status = useConnect((v) => v.status);
  const others = otherDevices(status).filter((d) => d.online !== false);
  const ids = others.map((d) => d.id).join(',');
  useEffect(() => {
    if (offered && ids) void restoreInvite(others);
    // Asked again only when the devices around change; restoreInvite asks each device once.
  }, [offered, ids]);
  const close = useCallback(() => hideInvite(), []);
  if (!invite.shown || !invite.url) return null;
  return (
    <BigCode
      qr={invite.qr}
      title="Scan to play"
      text={`Same Wi-Fi as ${invite.name}. Point the phone’s camera at the code: the browser opens, and they can put music on ${invite.name}.`}
      label={`Invite to play on ${invite.name}`}
      onClose={close}
    >
      {invite.stopFailed && (
        <p role="alert">The last Stop did not reach {invite.name}. Friends can still join until it does.</p>
      )}
      <StopButton invite={invite} />
    </BigCode>
  );
}
