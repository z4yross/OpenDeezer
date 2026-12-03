/**
 * Who this browser is to the engine: the computer's own window, or a device
 * that joined through the link. The session sets it (state/session.ts) from
 * what `GET /api/session` answers; it lives apart so the data layer can ask
 * without importing the session.
 *
 * A device controls the music and browses the catalogue. The account, the
 * settings, the equalizer, the output device, downloads and the listening
 * history stay with the computer: the engine refuses those calls
 * (`403 forbidden_for_devices`), so the app does not make them or offer them.
 */

let device = false;

export const isDevice = (): boolean => device;

export function setDevice(next: boolean): void {
  device = next;
}
