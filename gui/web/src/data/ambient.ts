/** Wording and rules of the ambient lights switch (Settings › Account and the top bar chip). */
import type { ApiAmbient, IntegrationToken } from '../api/types';

export interface AmbientView {
  /** null: the engine has not said (loading), or it has no switch (older engine). */
  status: ApiAmbient | null;
  /** An integration token that can follow the player holds an event stream open: Home Assistant is running. */
  connected: boolean;
}

/** Whether an integration that can drive the lights is running: a `control` token with an open event stream. */
export function integrationConnected(tokens: readonly IntegrationToken[]): boolean {
  return tokens.some((t) => t.connected === true && (t.scopes ?? []).includes('control'));
}

/** The line under "Ambient lights". */
export function ambientLine(view: AmbientView): string {
  if (!view.status) return 'This version of the engine has no ambient lights.';
  if (!view.connected) {
    return 'Needs Home Assistant: connect it in Remote › Other apps, then pick the lights in the options of its OpenDeezer integration.';
  }
  return view.status.enabled
    ? 'Your Home Assistant lights take the colours of the cover, and go back to how they were when you switch this off.'
    : 'Off. Your lights are left alone.';
}

/** The chip near the player only shows when it can do something. */
export function showAmbientChip(view: AmbientView): boolean {
  return view.status !== null && view.connected;
}
