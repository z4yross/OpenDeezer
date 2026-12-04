/**
 * Under the transport of the now-playing screen, while a podcast episode is
 * loaded: switch between its YouTube video and Deezer's audio, or give the
 * right video when the match is wrong. Only the computer's own window has
 * it; a joined device plays the audio (the engine's YouTube searches are for
 * the computer's own window only).
 */
import { useEffect, useState, useSyncExternalStore } from 'react';
import type { FormEvent } from 'react';
import { errorText } from '../api/client';
import { openExternal } from '../desktop/shell';
import { notify } from '../state/notice';
import { useCurrentTrack, usePlayer } from '../state/player';
import { useIsDevice } from '../state/session';
import { useVideo, video } from '../state/videoPlayback';
import { canOfferVideo } from '../state/videoSwitch';
import type { VideoRef } from '../state/videoSwitch';
import '../styles/video.css';

export function EpisodeVideoBar() {
  const track = useCurrentTrack();
  const source = usePlayer((s) => s.source);
  const device = useIsDevice();
  const view = useVideo();
  const episode = track.kind === 'episode' && track.id !== '' ? track.id : '';
  const match = useSyncExternalStore(video.subscribe, () => (episode ? video.known(episode) : undefined));
  const [fixing, setFixing] = useState(false);
  const [link, setLink] = useState('');
  const [busy, setBusy] = useState(false);

  // Ask once per episode; the answer is kept for the session.
  useEffect(() => {
    if (episode && !device) void video.ensure(episode);
    setFixing(false);
    setLink('');
  }, [episode, device]);

  if (!episode || device || !match?.configured) return null;
  const playingVideo = view?.episodeId === episode;
  const ref: VideoRef = { id: episode, label: track.artistName || source || 'Podcast', durationMs: Math.round(track.duration * 1000) };

  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!link.trim() || busy) return;
    setBusy(true);
    video
      .correct(ref, link.trim())
      .then(
        () => {
          setFixing(false);
          setLink('');
        },
        (error: unknown) => notify(`YouTube: ${errorText(error)}`),
      )
      .finally(() => setBusy(false));
  };

  return (
    <div className="episode-video">
      {playingVideo ? (
        <>
          <span className="episode-video-note">
            Playing the YouTube video{match.channel ? ` from ${match.channel}` : ''}.
          </span>
          <button type="button" className="chip" onClick={() => void video.useAudio()}>
            Play Deezer's audio instead
          </button>
          <button type="button" className="chip" onClick={() => openExternal(`https://www.youtube.com/watch?v=${encodeURIComponent(view.videoId)}`)}>
            Open on YouTube
          </button>
        </>
      ) : canOfferVideo(match) ? (
        <>
          <span className="episode-video-note">
            {match.confident || match.source === 'link' ? 'This episode has a YouTube video.' : 'This may be the episode on YouTube.'}{' '}
            {match.title}
            {match.channel ? ` · ${match.channel}` : ''}
          </span>
          <button
            type="button"
            className="chip"
            onClick={() =>
              void video.watchVideo(ref).then((ok) => {
                if (!ok) notify('The video cannot play here.');
              })
            }
          >
            Watch the video
          </button>
        </>
      ) : (
        <span className="episode-video-note">No YouTube video found for this episode.</span>
      )}
      {fixing ? (
        <form onSubmit={submit}>
          <input
            type="url"
            inputMode="url"
            placeholder="Paste a YouTube link"
            aria-label="YouTube link of this episode"
            value={link}
            autoFocus
            onChange={(e) => setLink(e.target.value)}
          />
          <button type="submit" className="chip" disabled={busy || !link.trim()}>
            {busy ? 'Checking' : 'Use this video'}
          </button>
          <button type="button" className="chip" onClick={() => setFixing(false)}>
            Cancel
          </button>
        </form>
      ) : (
        <button type="button" className="chip" onClick={() => setFixing(true)}>
          {match.videoId ? 'Wrong video?' : 'Add a YouTube link'}
        </button>
      )}
    </div>
  );
}
