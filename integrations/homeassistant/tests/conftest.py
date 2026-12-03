"""Fixtures: a fake engine client for the Home Assistant level tests."""

from __future__ import annotations

import asyncio
from collections.abc import AsyncIterator, Iterator
from copy import deepcopy
from datetime import UTC, datetime
from typing import Any
from unittest.mock import patch

from homeassistant.const import CONF_HOST, CONF_PORT, CONF_TOKEN
from homeassistant.core import HomeAssistant
import pytest
from pytest_homeassistant_custom_component.common import MockConfigEntry

from custom_components.opendeezer.api import SseEvent, StreamUrl
from custom_components.opendeezer.const import DOMAIN

HOST = "192.168.1.20"
PORT = 7655
TOKEN = "odt_SECRETSECRETSECRETSECRETSECRETSECRETSECRET1"
INSTANCE_ID = "0123456789abcdef0123456789abcdef"
SIGNED_URL = f"http://{HOST}:{PORT}/api/stream/101?q=1&exp=1&t=abc&sig=SIGSECRET"
ENTITY_ID = "media_player.opendeezer_192_168_1_20"

TRACK = {
    "id": "101",
    "name": "Song One",
    "durationMs": 200000,
    "artists": [{"id": "9", "name": "The Band"}],
    "artistLine": "The Band",
    "artistId": "9",
    "albumName": "First Album",
    "artworkUrl": "https://cdn.example/cover101.jpg",
    "explicit": False,
}
TRACK2 = {**TRACK, "id": "102", "name": "Song Two"}
ALBUM = {"id": "301", "name": "First Album", "artworkUrl": "https://cdn.example/a.jpg"}
PLAYLIST = {"id": "201", "name": "Road: Trip/Mix", "owner": "me", "trackCount": 2}
ARTIST = {"id": "9", "name": "The Band", "artworkUrl": "", "nbFans": 3}

PLAYER_STATE: dict[str, Any] = {
    "state": "playing",
    "positionMs": 30000,
    "durationMs": 200000,
    "volume": 0.5,
    "format": "MP3_320",
    "formatLabel": "MP3 · 320 kbps",
    "isPreview": False,
    "repeat": "all",
    "shuffle": True,
    "track": TRACK,
    "kind": "track",
    "queueIndex": 0,
    "queueLength": 2,
    "queueVersion": 3,
    "sleep": {"active": False, "endOfTrack": False, "remainingMs": 0},
    "error": "",
}
AUTH = {
    "loggedIn": True,
    "loggingIn": False,
    "account": {"userId": "555", "name": "Private Person", "loggedIn": True},
    "loginError": "",
}


INKS = ["#ff5a36", "#3d39e0", "#ffb347"]
AMBIENT_OFF: dict[str, Any] = {"enabled": False, "trackId": "", "inks": []}


def state_document(**player: Any) -> dict[str, Any]:
    """Return a GET /api/state document."""
    return {
        "auth": deepcopy(AUTH),
        "queue": {"version": 3, "index": 0, "tracks": [TRACK, TRACK2]},
        "state": {**deepcopy(PLAYER_STATE), **player},
        "ambient": deepcopy(AMBIENT_OFF),
    }


async def settle(hass: HomeAssistant) -> None:
    """Let the event stream task (a background task) and its effects run."""
    for _ in range(5):
        await asyncio.sleep(0)
        await hass.async_block_till_done()


class FakeClient:
    """In-memory stand-in for OpenDeezerClient."""

    def __init__(self) -> None:
        self.base_url = f"http://{HOST}:{PORT}"
        self.document = state_document()
        self.session_info: dict[str, Any] = {
            "role": "integration",
            "local": False,
            "scopes": ["control", "stream"],
            "instanceId": INSTANCE_ID,
        }
        self.calls: list[tuple[str, Any]] = []
        self.errors: dict[str, Exception] = {}
        self.events: asyncio.Queue[SseEvent | Exception | None] = asyncio.Queue()
        self.event_connects = 0
        self.tokens: list[str] = []

    def _check(self, name: str) -> None:
        if (err := self.errors.get(name)) or (err := self.errors.get("*")):
            raise err

    def named(self, name: str) -> list[Any]:
        """Return the arguments of the recorded calls with that name."""
        return [args for call, args in self.calls if call == name]

    async def async_get_version(self) -> str:
        self._check("version")
        return "3.9.9"

    async def async_get_session(self) -> dict[str, Any]:
        self._check("session")
        return self.session_info

    async def async_get_state(self, etag: str | None = None) -> tuple[Any, str | None]:
        self._check("state")
        self.calls.append(("state", etag))
        return deepcopy(self.document), "etag-1"

    async def async_get_ambient(self) -> dict:
        self._check("ambient")
        return deepcopy(self.document.get("ambient") or {})

    async def async_set_ambient(self, enabled: bool) -> dict:
        self._check("ambient")
        self.calls.append(("set_ambient", enabled))
        ambient = self.document.setdefault("ambient", deepcopy(AMBIENT_OFF))
        ambient["enabled"] = enabled
        ambient["inks"] = list(INKS) if enabled else []
        ambient["trackId"] = "101" if enabled else ""
        return deepcopy(ambient)

    async def async_player_command(self, command: str, body: Any = None) -> dict:
        self._check("player")
        self.calls.append((command, body))
        state = self.document["state"]
        if command == "pause":
            state["state"] = "paused"
        elif command == "resume":
            state["state"] = "playing"
        elif command == "volume":
            state["volume"] = body["volume"]
        elif command == "seek":
            state["positionMs"] = body["positionMs"]
        return deepcopy(state)

    async def async_play(self, request: Any) -> dict:
        return await self.async_player_command("play", request)

    async def async_queue_add(self, tracks: list, *, play_next: bool = False) -> dict:
        self._check("queue")
        self.calls.append(("queue_add", {"tracks": tracks, "next": play_next}))
        return {}

    async def async_queue_clear(self) -> None:
        self.calls.append(("queue_clear", None))

    async def async_flow(self) -> list:
        self._check("browse")
        return [TRACK, TRACK2]

    async def async_liked_tracks(self) -> list:
        self._check("browse")
        return [TRACK, TRACK2]

    async def async_library_playlists(self) -> list:
        self._check("browse")
        return [PLAYLIST]

    async def async_album_tracks(self, album_id: str) -> list:
        self._check("browse")
        return [TRACK, TRACK2]

    async def async_playlist_tracks(self, playlist_id: str) -> list:
        self._check("browse")
        return [TRACK, TRACK2]

    async def async_track(self, track_id: str) -> dict:
        self._check("track")
        self.calls.append(("track", track_id))
        return {**TRACK, "id": track_id}

    async def async_header(self, kind: str, item_id: str) -> dict:
        self._check("header")
        self.calls.append(("header", (kind, item_id)))
        if kind == "playlist":
            return {"id": item_id, "kind": kind, "title": PLAYLIST["name"]}
        return {"id": item_id, "kind": kind, "title": ALBUM["name"]}

    async def async_artist(self, artist_id: str) -> dict:
        return {"artist": ARTIST, "top": [TRACK], "albums": [ALBUM], "related": []}

    async def async_artist_top(self, artist_id: str) -> list:
        return [TRACK]

    async def async_track_mix(self, track_id: str) -> list:
        return [TRACK, TRACK2]

    async def async_charts(self) -> dict:
        return {"tracks": [TRACK], "albums": [ALBUM], "playlists": [PLAYLIST]}

    async def async_search(self, query: str) -> dict:
        self._check("browse")
        self.calls.append(("search", query))
        return {
            "tracks": [TRACK],
            "albums": [ALBUM],
            "artists": [ARTIST],
            "playlists": [PLAYLIST],
        }

    async def async_stream_url(
        self, track_id: str, quality: str | None = None, *, public_base: Any = None
    ) -> StreamUrl:
        self._check("stream")
        self.calls.append(("stream_url", (track_id, quality, public_base)))
        return StreamUrl(
            SIGNED_URL.replace("/101?", f"/{track_id}?"),
            "audio/flac" if quality == "flac" else "audio/mpeg",
            datetime(2030, 1, 1, tzinfo=UTC),
        )

    async def async_events(self) -> AsyncIterator[SseEvent]:
        self.event_connects += 1
        self._check("events")
        while True:
            item = await self.events.get()
            if item is None:
                return
            if isinstance(item, Exception):
                raise item
            yield item


@pytest.fixture(autouse=True)
def auto_enable_custom_integrations(enable_custom_integrations: None) -> None:
    """Let Home Assistant load custom_components/opendeezer."""


@pytest.fixture(autouse=True)
def fast_reconnect() -> Iterator[None]:
    """Do not wait between event stream reconnects."""
    with (
        patch("custom_components.opendeezer.coordinator.SSE_BACKOFF_MIN", 0.0),
        patch("custom_components.opendeezer.coordinator.SSE_BACKOFF_MAX", 0.0),
        patch("custom_components.opendeezer.services.PLAY_ON_INTERVAL", 0.0),
    ):
        yield


@pytest.fixture
def fake_client() -> Iterator[FakeClient]:
    """Replace the HTTP client everywhere it is constructed."""
    client = FakeClient()

    def _make(_session: Any, _host: str, _port: int, token: str) -> FakeClient:
        client.tokens.append(token)
        return client

    with (
        patch("custom_components.opendeezer.OpenDeezerClient", side_effect=_make),
        patch(
            "custom_components.opendeezer.config_flow.OpenDeezerClient",
            side_effect=_make,
        ),
    ):
        yield client


@pytest.fixture
def config_entry(hass: HomeAssistant) -> MockConfigEntry:
    """Return a config entry added to hass, not set up."""
    entry = MockConfigEntry(
        domain=DOMAIN,
        title=f"OpenDeezer ({HOST})",
        unique_id=INSTANCE_ID,
        data={CONF_HOST: HOST, CONF_PORT: PORT, CONF_TOKEN: TOKEN},
    )
    entry.add_to_hass(hass)
    return entry


@pytest.fixture
async def setup_entry(
    hass: HomeAssistant, config_entry: MockConfigEntry, fake_client: FakeClient
) -> MockConfigEntry:
    """Set the integration up against the fake client."""
    assert await hass.config_entries.async_setup(config_entry.entry_id)
    await hass.async_block_till_done()
    return config_entry
