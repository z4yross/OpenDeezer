"""Data coordinator: server-sent events with a polling fallback."""

from __future__ import annotations

import asyncio
from collections.abc import Mapping
from dataclasses import dataclass, field, replace
from datetime import datetime
import random
from typing import TYPE_CHECKING, Any

from homeassistant.config_entries import ConfigEntry
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import ConfigEntryAuthFailed
from homeassistant.helpers.update_coordinator import DataUpdateCoordinator, UpdateFailed
from homeassistant.util import dt as dt_util

from .api import (
    OpenDeezerApiError,
    OpenDeezerAuthError,
    OpenDeezerClient,
    OpenDeezerError,
    SseEvent,
)
from .const import (
    DOMAIN,
    LOGGER,
    POLL_INTERVAL_FALLBACK,
    POLL_INTERVAL_PUSH,
    POSITION_TOLERANCE_MS,
    SSE_BACKOFF_MAX,
    SSE_BACKOFF_MIN,
    SSE_UNSUPPORTED_RETRY,
)

if TYPE_CHECKING:
    from .ambient import AmbientController

type OpenDeezerConfigEntry = ConfigEntry[OpenDeezerCoordinator]

# PlayerState fields that change every second and are tracked separately (or
# not at all), so that two snapshots of a steadily playing track are equal.
_VOLATILE_PLAYER_KEYS = frozenset({"positionMs", "sleep"})


@dataclass(frozen=True, slots=True)
class OpenDeezerData:
    """Snapshot of the engine, reduced to what the entities use."""

    logged_in: bool = False
    account_name: str | None = None
    # PlayerState without the volatile keys.
    player: Mapping[str, Any] = field(default_factory=dict)
    # Position anchor: the position was ``position_ms`` at ``position_at``.
    position_ms: int = 0
    position_at: datetime | None = None
    queue_index: int = -1
    queue_length: int = 0
    # AmbientStatus ``{"enabled", "trackId", "inks"}``; None while the engine
    # has not reported one (an engine without the ambient lights switch).
    ambient: Mapping[str, Any] | None = None

    @property
    def state(self) -> str:
        """Return the engine player state."""
        return str(self.player.get("state") or "stopped")

    @property
    def ambient_supported(self) -> bool:
        """Return whether the engine has the ambient lights switch."""
        return self.ambient is not None

    @property
    def ambient_enabled(self) -> bool:
        """Return the engine's ambient lights switch."""
        return bool(self.ambient and self.ambient.get("enabled"))

    @property
    def ambient_inks(self) -> tuple[str, ...]:
        """Return the inks of the playing cover, ``()`` while there are none."""
        inks = self.ambient.get("inks") if self.ambient else None
        if not isinstance(inks, list):
            return ()
        return tuple(ink for ink in inks if isinstance(ink, str))

    @property
    def track(self) -> Mapping[str, Any] | None:
        """Return the current track, if any."""
        track = self.player.get("track")
        return track if isinstance(track, Mapping) else None


def _track_id(player: Mapping[str, Any]) -> str | None:
    track = player.get("track")
    return str(track.get("id")) if isinstance(track, Mapping) else None


def reduce_player(
    prev: OpenDeezerData, state: Mapping[str, Any], now: datetime
) -> OpenDeezerData:
    """Apply a PlayerState.

    The position anchor only moves when the reported position disagrees with
    the one extrapolated from the previous anchor (a seek, a stall), or when
    the track or the play state changed.
    """
    player = {k: v for k, v in state.items() if k not in _VOLATILE_PLAYER_KEYS}
    try:
        position = max(0, int(state.get("positionMs") or 0))
    except (TypeError, ValueError):
        position = 0

    keep = False
    if (
        prev.position_at is not None
        and _track_id(prev.player) == _track_id(player)
        and prev.player.get("state") == player.get("state")
    ):
        if player.get("state") == "playing":
            elapsed_ms = (now - prev.position_at).total_seconds() * 1000
            expected = prev.position_ms + elapsed_ms
            keep = abs(expected - position) <= POSITION_TOLERANCE_MS
        else:
            keep = prev.position_ms == position

    queue_length = state.get("queueLength")
    queue_index = state.get("queueIndex")
    return replace(
        prev,
        player=player,
        position_ms=prev.position_ms if keep else position,
        position_at=prev.position_at if keep else now,
        queue_index=queue_index if isinstance(queue_index, int) else prev.queue_index,
        queue_length=(
            queue_length if isinstance(queue_length, int) else prev.queue_length
        ),
    )


def reduce_auth(prev: OpenDeezerData, auth: Mapping[str, Any]) -> OpenDeezerData:
    """Apply an AuthStatus."""
    account = auth.get("account")
    name = account.get("name") if isinstance(account, Mapping) else None
    return replace(
        prev,
        logged_in=bool(auth.get("loggedIn")),
        account_name=str(name) if name else None,
    )


def reduce_queue(prev: OpenDeezerData, queue: Mapping[str, Any]) -> OpenDeezerData:
    """Apply a queue body; the track list itself is not kept."""
    tracks = queue.get("tracks")
    index = queue.get("index")
    return replace(
        prev,
        queue_index=index if isinstance(index, int) else prev.queue_index,
        queue_length=len(tracks) if isinstance(tracks, list) else prev.queue_length,
    )


def reduce_ambient(prev: OpenDeezerData, ambient: Mapping[str, Any]) -> OpenDeezerData:
    """Apply an AmbientStatus."""
    return replace(prev, ambient=dict(ambient))


def reduce_event(
    prev: OpenDeezerData, event: str, payload: Any, now: datetime
) -> OpenDeezerData:
    """Apply one event of GET /api/events. Unknown events change nothing."""
    if not isinstance(payload, Mapping):
        return prev
    if event == "state":
        return reduce_player(prev, payload, now)
    if event == "auth":
        return reduce_auth(prev, payload)
    if event == "queue":
        return reduce_queue(prev, payload)
    if event == "ambient":
        return reduce_ambient(prev, payload)
    return prev


def reduce_document(
    prev: OpenDeezerData, doc: Mapping[str, Any], now: datetime
) -> OpenDeezerData:
    """Apply the GET /api/state document."""
    data = prev
    # The queue goes first: PlayerState carries its own queueIndex/queueLength.
    for key in ("auth", "queue", "state", "ambient"):
        data = reduce_event(data, key, doc.get(key), now)
    return data


class OpenDeezerCoordinator(DataUpdateCoordinator[OpenDeezerData]):
    """Keep one engine's state current."""

    config_entry: OpenDeezerConfigEntry

    def __init__(
        self,
        hass: HomeAssistant,
        entry: OpenDeezerConfigEntry,
        client: OpenDeezerClient,
    ) -> None:
        """Initialize in polling mode; ``async_start_push`` adds the stream."""
        super().__init__(
            hass,
            LOGGER,
            config_entry=entry,
            name=DOMAIN,
            update_interval=POLL_INTERVAL_FALLBACK,
            always_update=False,
        )
        self.client = client
        self.version: str = ""
        self.push_connected = False
        self.push_reconnects = 0
        self._etag: str | None = None
        self._push_task: asyncio.Task[None] | None = None
        # The ambient lights controller (ambient.py), set once set up.
        self.ambient: AmbientController | None = None

    async def _async_setup(self) -> None:
        """Fetch what does not change while running."""
        try:
            self.version = await self.client.async_get_version()
        except OpenDeezerAuthError as err:
            raise ConfigEntryAuthFailed from err
        except OpenDeezerError as err:
            raise UpdateFailed(str(err)) from err

    async def _async_update_data(self) -> OpenDeezerData:
        """Poll GET /api/state (answers 304 while nothing changed)."""
        try:
            doc, etag = await self.client.async_get_state(
                self._etag if self.data is not None else None
            )
        except OpenDeezerAuthError as err:
            raise ConfigEntryAuthFailed from err
        except OpenDeezerError as err:
            self._etag = None
            raise UpdateFailed(str(err)) from err
        if doc is None:
            return self.data
        self._etag = etag
        return reduce_document(self.data or OpenDeezerData(), doc, dt_util.utcnow())

    # -- push --------------------------------------------------------------

    def async_start_push(self) -> None:
        """Start the event stream task; it ends with the config entry."""
        if self._push_task is None or self._push_task.done():
            self._push_task = self.config_entry.async_create_background_task(
                self.hass, self._push_loop(), name=f"{DOMAIN} event stream"
            )

    def async_apply_event(self, event: SseEvent) -> None:
        """Reduce one event and notify listeners if anything changed."""
        current = self.data or OpenDeezerData()
        updated = reduce_event(current, event.event, event.data, dt_util.utcnow())
        if updated != current or not self.last_update_success:
            self.async_set_updated_data(updated)

    def async_apply_ambient(self, status: Mapping[str, Any]) -> None:
        """Apply the AmbientStatus a switch command answered with."""
        if status:
            self.async_apply_event(SseEvent("ambient", status))

    def async_apply_player_state(self, state: Mapping[str, Any]) -> None:
        """Apply the PlayerState a player command answered with."""
        if state:
            self.async_apply_event(SseEvent("state", state))

    def _set_push_connected(self, connected: bool) -> None:
        if connected == self.push_connected:
            return
        self.push_connected = connected
        self.update_interval = (
            POLL_INTERVAL_PUSH if connected else POLL_INTERVAL_FALLBACK
        )
        if connected:
            LOGGER.debug("Event stream connected")
        else:
            # Re-arms the refresh timer with the fast interval.
            self.hass.async_create_task(self.async_request_refresh(), eager_start=False)

    async def _push_loop(self) -> None:
        backoff = SSE_BACKOFF_MIN
        while True:
            delay: float | None = None
            try:
                async for event in self.client.async_events():
                    if not self.push_connected:
                        self._set_push_connected(True)
                        backoff = SSE_BACKOFF_MIN
                    self.async_apply_event(event)
                LOGGER.debug("Event stream closed by the engine")
            except OpenDeezerAuthError:
                self._set_push_connected(False)
                self.config_entry.async_start_reauth(self.hass)
                return
            except OpenDeezerApiError as err:
                if err.status == 501:
                    # This host cannot stream; polling stays in charge.
                    delay = SSE_UNSUPPORTED_RETRY
                elif err.retry_after is not None:
                    # 503: too many event streams for this token.
                    delay = min(
                        max(err.retry_after, SSE_BACKOFF_MIN), SSE_UNSUPPORTED_RETRY
                    )
                LOGGER.debug("Event stream refused: %s", err)
            except OpenDeezerError as err:
                LOGGER.debug("Event stream lost: %s", err)
            self._set_push_connected(False)
            self.push_reconnects += 1
            if delay is None:
                delay = backoff + random.uniform(0, backoff / 2)
                backoff = min(backoff * 2, SSE_BACKOFF_MAX)
            await asyncio.sleep(delay)
