"""Catalogue tree shared by the media player and the media source.

A location is a path: ``""`` (root), ``flow``, ``liked``, ``playlists``,
``charts``, ``charts/tracks|albums|playlists``, ``search/<query>``,
``track/<id>``, ``album/<id>``, ``playlist/<id>``, ``artist/<id>``,
``mix/<track id>``. Segments after the id are ignored (ids made by an earlier
version carried a title there).
"""

from __future__ import annotations

from dataclasses import dataclass, field
import re
from typing import Any
from urllib.parse import quote, unquote

from homeassistant.components.media_player import MediaClass, MediaType

from .api import OpenDeezerApiError, OpenDeezerClient

URI_PREFIX = "media-source://opendeezer/"

_ID_RE = re.compile(r"^-?[A-Za-z0-9_]{1,64}$")
_DEEZER_URL_RE = re.compile(
    r"^https?://(?:www\.)?deezer\.com/(?:[a-z]{2}(?:-[a-z]{2})?/)?"
    r"(track|album|playlist|artist)/(-?\d+)",
    re.IGNORECASE,
)

KIND_TRACK = "track"
KIND_ALBUM = "album"
KIND_PLAYLIST = "playlist"
KIND_ARTIST = "artist"
KIND_MIX = "mix"
KIND_FLOW = "flow"
KIND_LIKED = "liked"
KIND_CHARTS = "charts"

_KINDS_WITH_ID = frozenset(
    {KIND_TRACK, KIND_ALBUM, KIND_PLAYLIST, KIND_ARTIST, KIND_MIX}
)
_KINDS_WITHOUT_ID = frozenset({KIND_FLOW, KIND_LIKED, KIND_CHARTS})


class InvalidMediaRef(ValueError):
    """The media id does not name OpenDeezer content."""


@dataclass(frozen=True, slots=True)
class MediaRef:
    """Something playable: a track or a list of tracks."""

    kind: str
    id: str = ""
    entry_id: str | None = None

    @property
    def path(self) -> str:
        """Return the browse path."""
        return f"{self.kind}/{self.id}" if self.id else self.kind


@dataclass(slots=True)
class Node:
    """One item of the tree."""

    path: str
    title: str
    media_class: MediaClass
    content_type: MediaType | str
    can_play: bool
    can_expand: bool
    thumbnail: str | None = None
    children: list[Node] | None = None
    children_media_class: MediaClass | None = None
    can_search: bool = False
    # Track payload for leaves ({"id", "name", ...}); used when queueing.
    track: dict[str, Any] | None = field(default=None, repr=False)


def is_valid_id(value: str) -> bool:
    """Return True for a Deezer id as the API accepts it."""
    return bool(_ID_RE.match(value))


def parse_media_ref(media_type: str | None, media_id: str) -> MediaRef:
    """Parse what ``play_media`` and ``opendeezer.play_on`` accept.

    Accepted ids: ``media-source://opendeezer/<entry>/<path>``, a browse path
    (``album/123``), ``deezer:album:123`` or ``album:123``, a deezer.com URL,
    ``flow`` / ``liked`` / ``charts``, or a bare id together with a media type
    of track, album, playlist or artist (``music`` means track).
    """
    media_id = media_id.strip()
    entry_id: str | None = None
    if media_id.startswith(URI_PREFIX):
        entry_id, _, media_id = media_id[len(URI_PREFIX) :].partition("/")
        if not entry_id or not media_id:
            raise InvalidMediaRef("not a playable OpenDeezer item")
    elif match := _DEEZER_URL_RE.match(media_id):
        return MediaRef(match.group(1).lower(), match.group(2))

    lowered = media_id.lower()
    if lowered.startswith("deezer:"):
        media_id = media_id[len("deezer:") :]
    parts = [p for p in re.split(r"[/:]", media_id) if p]
    if not parts:
        raise InvalidMediaRef("empty media id")

    kind = parts[0].lower()
    if kind in _KINDS_WITHOUT_ID and len(parts) <= 2:
        # "charts/tracks" plays the chart's tracks.
        if len(parts) == 2 and (kind != KIND_CHARTS or parts[1] != "tracks"):
            raise InvalidMediaRef("not a playable OpenDeezer item")
        return MediaRef(kind, "", entry_id)
    if kind in _KINDS_WITH_ID and len(parts) >= 2 and is_valid_id(parts[1]):
        return MediaRef(kind, parts[1], entry_id)
    if len(parts) == 1 and is_valid_id(parts[0]):
        kind = (media_type or "").lower()
        if kind == MediaType.MUSIC:
            kind = KIND_TRACK
        if kind in (KIND_TRACK, KIND_ALBUM, KIND_PLAYLIST, KIND_ARTIST):
            return MediaRef(kind, parts[0], entry_id)
    raise InvalidMediaRef("not a playable OpenDeezer item")


async def async_resolve_tracks(
    client: OpenDeezerClient, ref: MediaRef
) -> list[dict[str, Any]]:
    """Return the tracks a reference stands for, in play order.

    A single track comes back as ``{"id": ...}`` only: the API has no call
    that returns the metadata of one track.
    """
    if ref.kind == KIND_TRACK:
        return [{"id": ref.id}]
    if ref.kind == KIND_ALBUM:
        return await client.async_album_tracks(ref.id)
    if ref.kind == KIND_PLAYLIST:
        return await client.async_playlist_tracks(ref.id)
    if ref.kind == KIND_ARTIST:
        return await client.async_artist_top(ref.id)
    if ref.kind == KIND_MIX:
        return await client.async_track_mix(ref.id)
    if ref.kind == KIND_FLOW:
        return await client.async_flow()
    if ref.kind == KIND_LIKED:
        return await client.async_liked_tracks()
    if ref.kind == KIND_CHARTS:
        return _dicts((await client.async_charts()).get("tracks"))
    raise InvalidMediaRef("not a playable OpenDeezer item")


def play_request(ref: MediaRef) -> dict[str, Any] | None:
    """Return the engine PlayRequest for a reference, when one call does it."""
    if ref.kind == KIND_TRACK:
        return {"trackId": ref.id}
    if ref.kind == KIND_ALBUM:
        return {"albumId": ref.id}
    if ref.kind == KIND_PLAYLIST:
        return {"playlistId": ref.id}
    if ref.kind == KIND_MIX:
        return {"mixTrackId": ref.id}
    if ref.kind == KIND_FLOW:
        return {"flow": True}
    return None


# -- tree ---------------------------------------------------------------------


def _dicts(value: Any) -> list[dict[str, Any]]:
    if not isinstance(value, list):
        return []
    return [item for item in value if isinstance(item, dict) and item.get("id")]


async def _async_header_title(
    client: OpenDeezerClient, kind: str, item_id: str, fallback: str
) -> str:
    """Return the title of an album or playlist, or ``fallback``.

    The title is "" for a playlist outside the library, and the call can be
    refused (lookup budget, Deezer unreachable, an engine without the route):
    none of that should fail the listing.
    """
    try:
        header = await client.async_header(kind, item_id)
    except OpenDeezerApiError:
        return fallback
    return str(header.get("title") or fallback)


def track_node(track: dict[str, Any]) -> Node:
    """Build the leaf of one track."""
    title = str(track.get("name") or track.get("id"))
    if artist := track.get("artistLine"):
        title = f"{title} - {artist}"
    return Node(
        path=f"{KIND_TRACK}/{track['id']}",
        title=title,
        media_class=MediaClass.TRACK,
        content_type=MediaType.TRACK,
        can_play=True,
        can_expand=False,
        thumbnail=track.get("artworkUrl") or None,
        track=track,
    )


def _container(
    kind: str,
    item: dict[str, Any],
    media_class: MediaClass,
    content_type: MediaType,
) -> Node:
    title = str(item.get("name") or item["id"])
    return Node(
        path=f"{kind}/{item['id']}",
        title=title,
        media_class=media_class,
        content_type=content_type,
        can_play=True,
        can_expand=True,
        thumbnail=item.get("artworkUrl") or None,
    )


def album_node(album: dict[str, Any]) -> Node:
    """Build the node of one album."""
    return _container(KIND_ALBUM, album, MediaClass.ALBUM, MediaType.ALBUM)


def playlist_node(playlist: dict[str, Any]) -> Node:
    """Build the node of one playlist."""
    return _container(KIND_PLAYLIST, playlist, MediaClass.PLAYLIST, MediaType.PLAYLIST)


def artist_node(artist: dict[str, Any]) -> Node:
    """Build the node of one artist."""
    return _container(KIND_ARTIST, artist, MediaClass.ARTIST, MediaType.ARTIST)


def _folder(
    path: str,
    title: str,
    children: list[Node] | None = None,
    *,
    can_play: bool = False,
    media_class: MediaClass = MediaClass.DIRECTORY,
    content_type: MediaType | str = MediaType.MUSIC,
    children_media_class: MediaClass | None = None,
    can_search: bool = False,
) -> Node:
    return Node(
        path=path,
        title=title,
        media_class=media_class,
        content_type=content_type,
        can_play=can_play,
        can_expand=True,
        children=children,
        children_media_class=children_media_class,
        can_search=can_search,
    )


def _track_folder(
    path: str,
    title: str,
    tracks: list[dict[str, Any]],
    media_class: MediaClass = MediaClass.PLAYLIST,
    content_type: MediaType | str = MediaType.PLAYLIST,
) -> Node:
    return _folder(
        path,
        title,
        [track_node(t) for t in _dicts(tracks)],
        can_play=True,
        media_class=media_class,
        content_type=content_type,
        children_media_class=MediaClass.TRACK,
    )


def search_nodes(result: dict[str, Any]) -> list[Node]:
    """Flatten a search result: tracks, then albums, playlists and artists."""
    return [
        *(track_node(t) for t in _dicts(result.get("tracks"))),
        *(album_node(a) for a in _dicts(result.get("albums"))),
        *(playlist_node(p) for p in _dicts(result.get("playlists"))),
        *(artist_node(a) for a in _dicts(result.get("artists"))),
    ]


async def async_build(client: OpenDeezerClient, path: str, root_title: str) -> Node:
    """Return the node at ``path`` with its children.

    Raises InvalidMediaRef for an unknown path and the client's errors for a
    failed call.
    """
    parts = [p for p in path.split("/") if p]
    if not parts:
        return _folder(
            "",
            root_title,
            [
                _folder("flow", "Flow", can_play=True, media_class=MediaClass.PLAYLIST),
                _folder(
                    "liked",
                    "Liked tracks",
                    can_play=True,
                    media_class=MediaClass.PLAYLIST,
                ),
                _folder("playlists", "Playlists"),
                _folder("charts", "Charts"),
            ],
            media_class=MediaClass.APP,
            content_type=MediaType.APP,
            can_search=True,
        )

    kind = parts[0]

    if kind == KIND_FLOW and len(parts) == 1:
        return _track_folder("flow", "Flow", await client.async_flow())
    if kind == KIND_LIKED and len(parts) == 1:
        return _track_folder("liked", "Liked tracks", await client.async_liked_tracks())
    if kind == "playlists" and len(parts) == 1:
        playlists = await client.async_library_playlists()
        return _folder(
            "playlists",
            "Playlists",
            [playlist_node(p) for p in _dicts(playlists)],
            children_media_class=MediaClass.PLAYLIST,
        )
    if kind == KIND_CHARTS:
        return await _async_build_charts(client, parts)
    if kind == "search" and len(parts) == 2:
        query = unquote(parts[1])
        return _folder(
            f"search/{quote(query, safe='')}",
            query,
            search_nodes(await client.async_search(query)),
        )

    if len(parts) < 2 or not is_valid_id(parts[1]):
        raise InvalidMediaRef("unknown location")
    item_id = parts[1]
    node_path = f"{kind}/{item_id}"
    if kind == KIND_ALBUM:
        # Tracks first: the header is derived from the same list.
        tracks = await client.async_album_tracks(item_id)
        return _track_folder(
            node_path,
            await _async_header_title(client, KIND_ALBUM, item_id, "Album"),
            tracks,
            MediaClass.ALBUM,
            MediaType.ALBUM,
        )
    if kind == KIND_PLAYLIST:
        tracks = await client.async_playlist_tracks(item_id)
        return _track_folder(
            node_path,
            await _async_header_title(client, KIND_PLAYLIST, item_id, "Playlist"),
            tracks,
        )
    if kind == KIND_MIX:
        return _track_folder(node_path, "Mix", await client.async_track_mix(item_id))
    if kind == KIND_ARTIST:
        doc = await client.async_artist(item_id)
        artist = doc.get("artist") if isinstance(doc.get("artist"), dict) else {}
        return _folder(
            node_path,
            str(artist.get("name") or "Artist"),
            [
                *(track_node(t) for t in _dicts(doc.get("top"))),
                *(album_node(a) for a in _dicts(doc.get("albums"))),
            ],
            can_play=True,
            media_class=MediaClass.ARTIST,
            content_type=MediaType.ARTIST,
        )
    raise InvalidMediaRef("unknown location")


async def _async_build_charts(client: OpenDeezerClient, parts: list[str]) -> Node:
    if len(parts) == 1:
        return _folder(
            "charts",
            "Charts",
            [
                _folder(
                    "charts/tracks",
                    "Top tracks",
                    can_play=True,
                    media_class=MediaClass.PLAYLIST,
                ),
                _folder("charts/albums", "Top albums"),
                _folder("charts/playlists", "Top playlists"),
            ],
        )
    charts = await client.async_charts()
    if len(parts) == 2 and parts[1] == "tracks":
        return _track_folder("charts/tracks", "Top tracks", charts.get("tracks") or [])
    if len(parts) == 2 and parts[1] == "albums":
        return _folder(
            "charts/albums",
            "Top albums",
            [album_node(a) for a in _dicts(charts.get("albums"))],
            children_media_class=MediaClass.ALBUM,
        )
    if len(parts) == 2 and parts[1] == "playlists":
        return _folder(
            "charts/playlists",
            "Top playlists",
            [playlist_node(p) for p in _dicts(charts.get("playlists"))],
            children_media_class=MediaClass.PLAYLIST,
        )
    raise InvalidMediaRef("unknown location")
