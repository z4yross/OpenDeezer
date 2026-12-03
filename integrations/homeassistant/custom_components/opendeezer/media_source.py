"""Media source: play OpenDeezer tracks on any Home Assistant media player.

Identifiers are ``<config entry id>/<tree path>`` (see browse.py). Only a
track resolves to a URL: a media source answers one URL per item, so albums
and playlists are browsable but not playable here. The ``opendeezer.play_on``
action plays a whole list on another player.
"""

from __future__ import annotations

from homeassistant.components.media_player import (
    BrowseError,
    MediaClass,
    MediaType,
    SearchMedia,
    SearchMediaQuery,
)
from homeassistant.components.media_source import (
    BrowseMediaSource,
    MediaSource,
    MediaSourceItem,
    PlayMedia,
    Unresolvable,
)
from homeassistant.config_entries import ConfigEntryState
from homeassistant.core import HomeAssistant, callback

from .api import OpenDeezerError, OpenDeezerNotLoggedInError, StreamUrl
from .browse import (
    KIND_TRACK,
    InvalidMediaRef,
    Node,
    async_build,
    is_valid_id,
    search_nodes,
)
from .const import (
    CONF_STREAM_BASE_URL,
    CONF_STREAM_QUALITY,
    DOMAIN,
    LOGGER,
    QUALITY_DEFAULT,
)
from .coordinator import OpenDeezerConfigEntry

# Search inside a media source arrived after browse and resolve; advertise it
# only where the running Home Assistant can call it.
_SOURCE_SEARCH = hasattr(MediaSource, "async_search_media")


async def async_get_media_source(hass: HomeAssistant) -> OpenDeezerMediaSource:
    """Set up the OpenDeezer media source."""
    return OpenDeezerMediaSource(hass)


@callback
def async_loaded_entries(hass: HomeAssistant) -> list[OpenDeezerConfigEntry]:
    """Return the config entries that are set up."""
    return [
        entry
        for entry in hass.config_entries.async_entries(DOMAIN)
        if entry.state is ConfigEntryState.LOADED
    ]


async def async_mint_stream_url(
    entry: OpenDeezerConfigEntry, track_id: str
) -> StreamUrl:
    """Mint a signed URL for a track with the entry's stream options."""
    # The engine signs a URL even while signed out of Deezer; it would only
    # fail later, on the speaker.
    if not entry.runtime_data.data.logged_in:
        raise OpenDeezerNotLoggedInError("not logged in")
    quality = entry.options.get(CONF_STREAM_QUALITY, QUALITY_DEFAULT)
    stream = await entry.runtime_data.client.async_stream_url(
        track_id,
        None if quality == QUALITY_DEFAULT else quality,
        public_base=entry.options.get(CONF_STREAM_BASE_URL) or None,
    )
    if stream.preview:
        LOGGER.warning(
            "Track %s is only available as a 30 s preview on this Deezer account",
            track_id,
        )
    return stream


class OpenDeezerMediaSource(MediaSource):
    """Expose the engine's library and catalogue to every media player."""

    name = "OpenDeezer"

    def __init__(self, hass: HomeAssistant) -> None:
        """Initialize."""
        super().__init__(DOMAIN)
        self.hass = hass

    def _entry(self, entry_id: str) -> OpenDeezerConfigEntry | None:
        for entry in async_loaded_entries(self.hass):
            if entry.entry_id == entry_id:
                return entry
        return None

    async def async_resolve_media(self, item: MediaSourceItem) -> PlayMedia:
        """Resolve a track to a signed, expiring stream URL."""
        entry_id, _, path = (item.identifier or "").partition("/")
        parts = [p for p in path.split("/") if p]
        if (entry := self._entry(entry_id)) is None:
            raise Unresolvable("OpenDeezer is not set up or not reachable")
        if len(parts) < 2 or parts[0] != KIND_TRACK or not is_valid_id(parts[1]):
            raise Unresolvable(
                "Only single tracks can be played from the media browser; use "
                "the opendeezer.play_on action for albums and playlists"
            )
        try:
            stream = await async_mint_stream_url(entry, parts[1])
        except OpenDeezerNotLoggedInError as err:
            raise Unresolvable("OpenDeezer is not signed in to Deezer") from err
        except OpenDeezerError as err:
            raise Unresolvable(f"OpenDeezer could not provide a stream: {err}") from err
        return PlayMedia(stream.url, stream.mime_type)

    async def async_browse_media(self, item: MediaSourceItem) -> BrowseMediaSource:
        """Browse; with several engines the root lists them."""
        entries = async_loaded_entries(self.hass)
        if not entries:
            raise BrowseError("OpenDeezer is not set up or not reachable")

        entry_id, _, path = (item.identifier or "").partition("/")
        if not entry_id:
            if len(entries) > 1:
                return self._entries_root(entries)
            entry_id = entries[0].entry_id
        if (entry := self._entry(entry_id)) is None:
            raise BrowseError("Unknown OpenDeezer instance")

        try:
            node = await async_build(entry.runtime_data.client, path, entry.title)
        except OpenDeezerNotLoggedInError as err:
            raise BrowseError("OpenDeezer is not signed in to Deezer") from err
        except (InvalidMediaRef, OpenDeezerError) as err:
            raise BrowseError(f"OpenDeezer browse failed: {err}") from err
        return _to_source(node, entry.entry_id)

    async def async_search_media(
        self, item: MediaSourceItem, query: SearchMediaQuery
    ) -> SearchMedia:
        """Search tracks, albums, playlists and artists."""
        entries = async_loaded_entries(self.hass)
        entry_id = (item.identifier or "").partition("/")[0]
        entry = self._entry(entry_id) if entry_id else (entries[0] if entries else None)
        if entry is None:
            raise BrowseError("OpenDeezer is not set up or not reachable")
        try:
            result = await entry.runtime_data.client.async_search(query.search_query)
        except OpenDeezerError as err:
            raise BrowseError(f"OpenDeezer search failed: {err}") from err
        nodes = search_nodes(result)
        if query.media_filter_classes:
            wanted = set(query.media_filter_classes)
            nodes = [node for node in nodes if node.media_class in wanted]
        return SearchMedia(result=[_to_source(node, entry.entry_id) for node in nodes])

    def _entries_root(self, entries: list[OpenDeezerConfigEntry]) -> BrowseMediaSource:
        return BrowseMediaSource(
            domain=DOMAIN,
            identifier=None,
            media_class=MediaClass.APP,
            media_content_type=MediaType.APP,
            title="OpenDeezer",
            can_play=False,
            can_expand=True,
            children_media_class=MediaClass.DIRECTORY,
            children=[
                BrowseMediaSource(
                    domain=DOMAIN,
                    identifier=entry.entry_id,
                    media_class=MediaClass.DIRECTORY,
                    media_content_type=MediaType.MUSIC,
                    title=entry.title,
                    can_play=False,
                    can_expand=True,
                )
                for entry in entries
            ],
        )


def _to_source(node: Node, entry_id: str) -> BrowseMediaSource:
    """Convert a tree node; only tracks are playable through a media source."""
    return BrowseMediaSource(
        domain=DOMAIN,
        identifier=f"{entry_id}/{node.path}" if node.path else entry_id,
        media_class=node.media_class,
        media_content_type=node.content_type,
        title=node.title,
        can_play=node.media_class == MediaClass.TRACK,
        can_expand=node.can_expand,
        thumbnail=node.thumbnail,
        children=(
            None
            if node.children is None
            else [_to_source(child, entry_id) for child in node.children]
        ),
        children_media_class=node.children_media_class,
        can_search=node.can_search and _SOURCE_SEARCH,
    )
