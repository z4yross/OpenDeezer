/**
 * What a show page says in place of its episode list when there is none: a
 * show Deezer has disabled (and, when the engine found one, the show that
 * likely replaced it on a new feed), or a show with no episodes yet.
 */

/** The part of a show page this needs (data/source.ts PodcastShowView). */
export interface ShowStateInput {
  episodes: readonly unknown[];
  unavailable?: boolean;
  replacement?: { id: string; title: string; link: string };
  replacementFollowed?: boolean;
}

export type ShowState =
  | { kind: 'episodes' }
  | { kind: 'empty'; title: string; text: string }
  | {
      kind: 'unavailable';
      title: string;
      text: string;
      /** The likely new feed: a link to it, and a follow control unless it is followed already or that cannot be told. */
      replacement?: { id: string; title: string; link: string; canFollow: boolean };
    };

export function showState(view: ShowStateInput): ShowState {
  if (view.unavailable) {
    const r = view.replacement;
    if (!r) {
      return {
        kind: 'unavailable',
        title: 'This show is no longer available on Deezer',
        text: 'Deezer has taken it down, so its episodes cannot be listed or played. No show of the same name was found to replace it.',
      };
    }
    return {
      kind: 'unavailable',
      title: 'This show is no longer available on Deezer',
      text: `It looks like it moved to a new feed: "${r.title}" is on Deezer under a new page.`,
      replacement: { id: r.id, title: r.title, link: r.link, canFollow: view.replacementFollowed === false },
    };
  }
  if (view.episodes.length === 0) {
    return { kind: 'empty', title: 'No episodes yet', text: 'This show has no episodes on Deezer right now.' };
  }
  return { kind: 'episodes' };
}
