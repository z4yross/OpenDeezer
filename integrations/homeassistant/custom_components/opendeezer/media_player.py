"""Media player entity for the OpenDeezer player on the PC."""

from __future__ import annotations

from collections.abc import Awaitable, Callable, Coroutine
from datetime import datetime
from functools import wraps
from typing import Any, Concatenate

from homeassistant.components.media_player import (
    BrowseError,
    BrowseMedia,
    MediaPlayerDeviceClass,
    MediaPlayerEnqueue,
    MediaPlayerEntity,
    MediaPlayerEntityFeature,
    MediaPlayerState,
    MediaType,
    RepeatMode,
    SearchMedia,
    SearchMediaQuery,
)
from homeassistant.const import CONF_HOST, CONF_PORT
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import HomeAssistantError, ServiceValidationError
from homeassistant.helpers.device_registry import DeviceEntryType, DeviceInfo
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .api import OpenDeezerAuthError, OpenDeezerError, OpenDeezerNotLoggedInError
from .browse import (
    URI_PREFIX,
    InvalidMediaRef,
    Node,
    async_build,
    async_resolve_tracks,
    parse_media_ref,
    play_request,
    search_nodes,
)
from .const import DOMAIN
from .coordinator import OpenDeezerConfigEntry, OpenDeezerCoordinator

PARALLEL_UPDATES = 0

_STATE_MAP: dict[str, MediaPlayerState] = {
    "playing": MediaPlayerState.PLAYING,
    "paused": MediaPlayerState.PAUSED,
    "loading": MediaPlayerState.BUFFERING,
    "stopped": MediaPlayerState.IDLE,
    "error": MediaPlayerState.IDLE,
}

_REPEAT_TO_HA: dict[str, RepeatMode] = {
    "off": RepeatMode.OFF,
    "all": RepeatMode.ALL,
    "one": RepeatMode.ONE,
}

_FEATURES = (
    MediaPlayerEntityFeature.PLAY
    | MediaPlayerEntityFeature.PAUSE
    | MediaPlayerEntityFeature.STOP
    | MediaPlayerEntityFeature.NEXT_TRACK
    | MediaPlayerEntityFeature.PREVIOUS_TRACK
    | MediaPlayerEntityFeature.SEEK
    | MediaPlayerEntityFeature.VOLUME_SET
    | MediaPlayerEntityFeature.VOLUME_STEP
    | MediaPlayerEntityFeature.SHUFFLE_SET
    | MediaPlayerEntityFeature.REPEAT_SET
    | MediaPlayerEntityFeature.PLAY_MEDIA
    | MediaPlayerEntityFeature.MEDIA_ENQUEUE
    | MediaPlayerEntityFeature.CLEAR_PLAYLIST
    | MediaPlayerEntityFeature.BROWSE_MEDIA
    | MediaPlayerEntityFeature.SEARCH_MEDIA
)


async def async_setup_entry(
    hass: HomeAssistant,
    entry: OpenDeezerConfigEntry,
    async_add_entities: AddConfigEntryEntitiesCallback,
) -> None:
    """Add the player of one engine."""
    async_add_entities([OpenDeezerMediaPlayer(entry.runtime_data)])


def _command[**P](
    func: Callable[Concatenate[OpenDeezerMediaPlayer, P], Awaitable[None]],
) -> Callable[Concatenate[OpenDeezerMediaPlayer, P], Coroutine[Any, Any, None]]:
    """Turn client errors into errors the UI can show."""

    @wraps(func)
    async def wrapper(
        self: OpenDeezerMediaPlayer, *args: P.args, **kwargs: P.kwargs
    ) -> None:
        try:
            await func(self, *args, **kwargs)
        except OpenDeezerNotLoggedInError as err:
            raise HomeAssistantError(
                translation_domain=DOMAIN, translation_key="not_logged_in"
            ) from err
        except OpenDeezerAuthError as err:
            self.coordinator.config_entry.async_start_reauth(self.hass)
            raise HomeAssistantError(
                translation_domain=DOMAIN, translation_key="invalid_token"
            ) from err
        except OpenDeezerError as err:
            raise HomeAssistantError(
                translation_domain=DOMAIN,
                translation_key="command_failed",
                translation_placeholders={"error": str(err)},
            ) from err

    return wrapper


def device_info(coordinator: OpenDeezerCoordinator) -> DeviceInfo:
    """Return the device every entity of one engine belongs to."""
    entry = coordinator.config_entry
    unique = entry.unique_id or entry.entry_id
    return DeviceInfo(
        identifiers={(DOMAIN, unique)},
        name=entry.title,
        manufacturer="OpenDeezer",
        model="Desktop player",
        sw_version=coordinator.version or None,
        entry_type=DeviceEntryType.SERVICE,
        configuration_url=f"http://{entry.data[CONF_HOST]}:{entry.data[CONF_PORT]}/",
    )


def node_to_browse_media(node: Node) -> BrowseMedia:
    """Convert a tree node for the entity's browser."""
    return BrowseMedia(
        media_class=node.media_class,
        media_content_id=node.path,
        media_content_type=node.content_type,
        title=node.title,
        can_play=node.can_play,
        can_expand=node.can_expand,
        thumbnail=node.thumbnail,
        children=(
            None
            if node.children is None
            else [node_to_browse_media(child) for child in node.children]
        ),
        children_media_class=node.children_media_class,
        can_search=node.can_search,
    )


class OpenDeezerMediaPlayer(
    CoordinatorEntity[OpenDeezerCoordinator], MediaPlayerEntity
):
    """The engine's own player: what the PC is playing."""

    _attr_has_entity_name = True
    _attr_name = None
    _attr_device_class = MediaPlayerDeviceClass.SPEAKER
    _attr_supported_features = _FEATURES
    _attr_volume_step = 0.05
    _attr_media_image_remotely_accessible = True
    _attr_app_name = "OpenDeezer"

    def __init__(self, coordinator: OpenDeezerCoordinator) -> None:
        """Initialize."""
        super().__init__(coordinator)
        entry = coordinator.config_entry
        unique = entry.unique_id or entry.entry_id
        self._attr_unique_id = unique
        self._attr_device_info = device_info(coordinator)

    # -- state -------------------------------------------------------------

    @property
    def state(self) -> MediaPlayerState:
        """Return the playback state."""
        return _STATE_MAP.get(self.coordinator.data.state, MediaPlayerState.IDLE)

    @property
    def volume_level(self) -> float | None:
        """Return the volume, 0..1."""
        volume = self.coordinator.data.player.get("volume")
        return float(volume) if isinstance(volume, int | float) else None

    @property
    def shuffle(self) -> bool | None:
        """Return whether shuffle is on."""
        return bool(self.coordinator.data.player.get("shuffle"))

    @property
    def repeat(self) -> RepeatMode | None:
        """Return the repeat mode."""
        return _REPEAT_TO_HA.get(str(self.coordinator.data.player.get("repeat")))

    @property
    def media_content_id(self) -> str | None:
        """Return the Deezer id of the current item."""
        track = self.coordinator.data.track
        return str(track["id"]) if track and track.get("id") else None

    @property
    def media_content_type(self) -> MediaType | None:
        """Return music, or podcast for an episode."""
        if self.coordinator.data.track is None:
            return None
        if self.coordinator.data.player.get("kind") == "episode":
            return MediaType.PODCAST
        return MediaType.MUSIC

    def _track_field(self, *keys: str) -> str | None:
        track = self.coordinator.data.track
        if not track:
            return None
        for key in keys:
            if value := track.get(key):
                return str(value)
        return None

    @property
    def media_title(self) -> str | None:
        """Return the title (episodes use ``title``, tracks ``name``)."""
        return self._track_field("name", "title")

    @property
    def media_artist(self) -> str | None:
        """Return the artist line."""
        return self._track_field("artistLine", "podcastName")

    @property
    def media_album_name(self) -> str | None:
        """Return the album name."""
        return self._track_field("albumName")

    @property
    def media_image_url(self) -> str | None:
        """Return the artwork URL (Deezer's CDN, reachable by any client)."""
        return self._track_field("artworkUrl")

    @property
    def media_duration(self) -> int | None:
        """Return the duration in seconds."""
        if self.coordinator.data.track is None:
            return None
        duration = self.coordinator.data.player.get("durationMs")
        if not isinstance(duration, int | float) or duration <= 0:
            return None
        return int(duration / 1000)

    @property
    def media_position(self) -> int | None:
        """Return the position, in seconds, at ``media_position_updated_at``."""
        if self.coordinator.data.track is None:
            return None
        return int(self.coordinator.data.position_ms / 1000)

    @property
    def media_position_updated_at(self) -> datetime | None:
        """Return when the position was sampled."""
        if self.coordinator.data.track is None:
            return None
        return self.coordinator.data.position_at

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        """Return engine details that have no standard attribute."""
        data = self.coordinator.data
        return {
            "audio_format": data.player.get("formatLabel") or None,
            "is_preview": bool(data.player.get("isPreview")),
            "queue_position": data.queue_index + 1 if data.queue_index >= 0 else None,
            "queue_size": data.queue_length,
            "deezer_logged_in": data.logged_in,
        }

    # -- commands ----------------------------------------------------------

    async def _player(self, command: str, body: dict[str, Any] | None = None) -> None:
        state = await self.coordinator.client.async_player_command(command, body)
        self.coordinator.async_apply_player_state(state)

    @_command
    async def async_media_play(self) -> None:
        """Resume playback."""
        await self._player("resume")

    @_command
    async def async_media_pause(self) -> None:
        """Pause playback."""
        await self._player("pause")

    @_command
    async def async_media_stop(self) -> None:
        """Stop playback."""
        await self._player("stop")

    @_command
    async def async_media_next_track(self) -> None:
        """Skip to the next queue row."""
        await self._player("next")

    @_command
    async def async_media_previous_track(self) -> None:
        """Go back to the previous queue row."""
        await self._player("prev")

    @_command
    async def async_media_seek(self, position: float) -> None:
        """Seek to a position in seconds."""
        await self._player("seek", {"positionMs": max(0, int(position * 1000))})

    @_command
    async def async_set_volume_level(self, volume: float) -> None:
        """Set the volume, 0..1."""
        await self._player("volume", {"volume": min(1.0, max(0.0, volume))})

    @_command
    async def async_set_shuffle(self, shuffle: bool) -> None:
        """Turn shuffle on or off."""
        await self._player("shuffle", {"on": shuffle})

    @_command
    async def async_set_repeat(self, repeat: RepeatMode) -> None:
        """Set the repeat mode."""
        await self._player("repeat", {"mode": RepeatMode(repeat).value})

    @_command
    async def async_clear_playlist(self) -> None:
        """Clear the queue (the playing row is kept by the engine)."""
        await self.coordinator.client.async_queue_clear()
        await self.coordinator.async_request_refresh()

    @_command
    async def async_play_media(
        self, media_type: MediaType | str, media_id: str, **kwargs: Any
    ) -> None:
        """Play Deezer content on the PC.

        The engine plays Deezer ids only; a URL or another integration's media
        source cannot be played here.
        """
        try:
            ref = parse_media_ref(str(media_type), media_id)
        except InvalidMediaRef as err:
            raise ServiceValidationError(
                translation_domain=DOMAIN, translation_key="unsupported_media"
            ) from err

        client = self.coordinator.client
        enqueue = kwargs.get("enqueue")
        if enqueue in (MediaPlayerEnqueue.ADD, MediaPlayerEnqueue.NEXT):
            tracks = await async_resolve_tracks(client, ref)
            if tracks:
                await client.async_queue_add(
                    tracks, play_next=enqueue == MediaPlayerEnqueue.NEXT
                )
            await self.coordinator.async_request_refresh()
            return

        # "play" and "replace" both replace the queue: that is what the
        # engine's play call does.
        request = play_request(ref)
        if request is None:
            tracks = await async_resolve_tracks(client, ref)
            if not tracks:
                raise ServiceValidationError(
                    translation_domain=DOMAIN, translation_key="nothing_to_play"
                )
            request = {"tracks": tracks, "index": 0}
        self.coordinator.async_apply_player_state(await client.async_play(request))

    # -- browse and search -------------------------------------------------

    async def async_browse_media(
        self,
        media_content_type: MediaType | str | None = None,
        media_content_id: str | None = None,
    ) -> BrowseMedia:
        """Browse the Deezer catalogue and library of the engine."""
        path = _local_path(media_content_id)
        try:
            node = await async_build(
                self.coordinator.client, path, self.coordinator.config_entry.title
            )
        except (InvalidMediaRef, OpenDeezerError) as err:
            raise BrowseError(_browse_error(err)) from err
        return node_to_browse_media(node)

    async def async_search_media(self, query: SearchMediaQuery) -> SearchMedia:
        """Search tracks, albums, playlists and artists."""
        try:
            result = await self.coordinator.client.async_search(query.search_query)
        except OpenDeezerError as err:
            raise BrowseError(_browse_error(err)) from err
        nodes = search_nodes(result)
        if query.media_filter_classes:
            wanted = set(query.media_filter_classes)
            nodes = [node for node in nodes if node.media_class in wanted]
        return SearchMedia(result=[node_to_browse_media(node) for node in nodes])


def _local_path(media_content_id: str | None) -> str:
    """Accept both a tree path and this integration's media source id."""
    if not media_content_id:
        return ""
    if media_content_id.startswith(URI_PREFIX):
        return media_content_id[len(URI_PREFIX) :].partition("/")[2]
    return media_content_id


def _browse_error(err: Exception) -> str:
    if isinstance(err, OpenDeezerNotLoggedInError):
        return "OpenDeezer is not signed in to Deezer"
    if isinstance(err, InvalidMediaRef):
        return "Unknown OpenDeezer location"
    return f"OpenDeezer request failed: {err}"
