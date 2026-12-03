/** Wording of the Discord Rich Presence setting (Settings › Account). */
import type { ApiDiscord } from '../api/types';

export type DiscordView =
  | { state: 'loading' }
  | { state: 'error'; error: string }
  | { state: 'ready'; status: ApiDiscord };

/** The line under "Show on Discord". */
export function discordLine(view: DiscordView): string {
  if (view.state === 'loading') return 'Checking Discord';
  if (view.state === 'error') return view.error;
  const { enabled, configured } = view.status;
  if (!configured) {
    return 'No Discord app id is set, so nothing is shown. Set OPENDEEZER_DISCORD_APP_ID or put the id in discord-app-id.txt in the config folder, then restart.';
  }
  return enabled
    ? 'Your profile shows what you play, with the cover and a link to the track. Needs the Discord app open on this computer.'
    : 'Off. Discord does not see what you play.';
}

/** Whether the switch can be used: it is pointless while loading or failed. */
export function discordSwitchable(view: DiscordView): boolean {
  return view.state === 'ready';
}
