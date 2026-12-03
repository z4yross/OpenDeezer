"""The media player entity: state mapping, commands, play_media, browse."""

from __future__ import annotations

from typing import Any

from homeassistant.components.media_player import (
    BrowseError,
    MediaPlayerEntityFeature,
    SearchMediaQuery,
)
from homeassistant.config_entries import SOURCE_REAUTH
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import HomeAssistantError, ServiceValidationError
from homeassistant.helpers import entity_registry as er
from homeassistant.util import dt as dt_util
import pytest
from pytest_homeassistant_custom_component.common import MockConfigEntry

from custom_components.opendeezer.api import (
    OpenDeezerApiError,
    OpenDeezerAuthError,
    OpenDeezerNotLoggedInError,
    SseEvent,
)
from custom_components.opendeezer.browse import (
    InvalidMediaRef,
    MediaRef,
    parse_media_ref,
)

from .conftest import ENTITY_ID, INSTANCE_ID, PLAYER_STATE, TRACK, TRACK2, FakeClient


async def _call(hass: HomeAssistant, service: str, **data: Any) -> None:
    await hass.services.async_call(
        "media_player", service, {"entity_id": ENTITY_ID, **data}, blocking=True
    )


def _entity(hass: HomeAssistant) -> Any:
    return hass.data["entity_components"]["media_player"].get_entity(ENTITY_ID)


async def test_state_mapping(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    state = hass.states.get(ENTITY_ID)
    assert state is not None
    assert state.state == "playing"
    attrs = state.attributes
    assert attrs["media_title"] == "Song One"
    assert attrs["media_artist"] == "The Band"
    assert attrs["media_album_name"] == "First Album"
    assert attrs["media_content_id"] == "101"
    assert attrs["media_content_type"] == "music"
    assert attrs["media_duration"] == 200
    assert attrs["media_position"] == 30
    assert (
        abs((dt_util.utcnow() - attrs["media_position_updated_at"]).total_seconds())
        < 30
    )
    assert attrs["volume_level"] == 0.5
    assert attrs["shuffle"] is True
    assert attrs["repeat"] == "all"
    assert attrs["entity_picture"] == "https://cdn.example/cover101.jpg"
    assert attrs["audio_format"] == "MP3 · 320 kbps"
    assert attrs["queue_position"] == 1
    assert attrs["queue_size"] == 2
    features = MediaPlayerEntityFeature(attrs["supported_features"])
    assert MediaPlayerEntityFeature.BROWSE_MEDIA in features
    assert MediaPlayerEntityFeature.SEEK in features
    assert MediaPlayerEntityFeature.VOLUME_MUTE not in features

    assert er.async_get(hass).async_get(ENTITY_ID).unique_id == INSTANCE_ID


@pytest.mark.parametrize(
    ("engine_state", "expected"),
    [
        ("stopped", "idle"),
        ("loading", "buffering"),
        ("paused", "paused"),
        ("error", "idle"),
        ("something-new", "idle"),
    ],
)
async def test_other_states(
    hass: HomeAssistant,
    setup_entry: MockConfigEntry,
    engine_state: str,
    expected: str,
) -> None:
    setup_entry.runtime_data.async_apply_event(
        SseEvent("state", {**PLAYER_STATE, "state": engine_state})
    )
    await hass.async_block_till_done()
    assert hass.states.get(ENTITY_ID).state == expected


async def test_no_track_and_episode(
    hass: HomeAssistant, setup_entry: MockConfigEntry
) -> None:
    coordinator = setup_entry.runtime_data
    coordinator.async_apply_event(
        SseEvent("state", {**PLAYER_STATE, "state": "stopped", "track": None})
    )
    await hass.async_block_till_done()
    attrs = hass.states.get(ENTITY_ID).attributes
    for key in ("media_title", "media_position", "media_duration", "entity_picture"):
        assert key not in attrs

    episode = {"id": "e1", "title": "Episode 1", "podcastName": "The Show"}
    coordinator.async_apply_event(
        SseEvent("state", {**PLAYER_STATE, "track": episode, "kind": "episode"})
    )
    await hass.async_block_till_done()
    attrs = hass.states.get(ENTITY_ID).attributes
    assert attrs["media_title"] == "Episode 1"
    assert attrs["media_artist"] == "The Show"
    assert attrs["media_content_type"] == "podcast"


async def test_commands(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    fake_client.calls.clear()
    await _call(hass, "media_pause")
    # The command's answer is applied at once, without waiting for an event.
    assert hass.states.get(ENTITY_ID).state == "paused"
    await _call(hass, "media_play")
    assert hass.states.get(ENTITY_ID).state == "playing"
    await _call(hass, "media_stop")
    await _call(hass, "media_next_track")
    await _call(hass, "media_previous_track")
    await _call(hass, "media_seek", seek_position=12.5)
    await _call(hass, "volume_set", volume_level=0.3)
    await _call(hass, "shuffle_set", shuffle=False)
    await _call(hass, "repeat_set", repeat="one")
    await _call(hass, "clear_playlist")
    commands = [call for call in fake_client.calls if call[0] != "state"]
    assert commands == [
        ("pause", None),
        ("resume", None),
        ("stop", None),
        ("next", None),
        ("prev", None),
        ("seek", {"positionMs": 12500}),
        ("volume", {"volume": 0.3}),
        ("shuffle", {"on": False}),
        ("repeat", {"mode": "one"}),
        ("queue_clear", None),
    ]
    assert hass.states.get(ENTITY_ID).attributes["volume_level"] == 0.3
    assert hass.states.get(ENTITY_ID).attributes["media_position"] == 12


@pytest.mark.parametrize(
    ("media_type", "media_id", "request_body"),
    [
        ("track", "101", {"trackId": "101"}),
        ("music", "101", {"trackId": "101"}),
        ("album", "301", {"albumId": "301"}),
        ("playlist", "deezer:playlist:201", {"playlistId": "201"}),
        ("music", "album/301/First%20Album", {"albumId": "301"}),
        ("music", "https://www.deezer.com/es/album/301?utm=x", {"albumId": "301"}),
        ("music", "flow", {"flow": True}),
        ("music", "mix/101", {"mixTrackId": "101"}),
        ("music", "liked", {"tracks": [TRACK, TRACK2], "index": 0}),
        ("artist", "9", {"tracks": [TRACK], "index": 0}),
        (
            "music",
            "media-source://opendeezer/someentry/playlist/201/Road",
            {"playlistId": "201"},
        ),
    ],
)
async def test_play_media(
    hass: HomeAssistant,
    setup_entry: MockConfigEntry,
    fake_client: FakeClient,
    media_type: str,
    media_id: str,
    request_body: dict[str, Any],
) -> None:
    await _call(
        hass, "play_media", media_content_type=media_type, media_content_id=media_id
    )
    assert fake_client.named("play") == [request_body]


async def test_play_media_enqueue(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    await _call(
        hass,
        "play_media",
        media_content_type="album",
        media_content_id="301",
        enqueue="next",
    )
    await _call(
        hass,
        "play_media",
        media_content_type="track",
        media_content_id="55",
        enqueue="add",
    )
    assert fake_client.named("queue_add") == [
        {"tracks": [TRACK, TRACK2], "next": True},
        {"tracks": [{"id": "55"}], "next": False},
    ]
    assert fake_client.named("play") == []


@pytest.mark.parametrize(
    "media_id",
    [
        "https://example.com/song.mp3",
        "media-source://radio_browser/abc",
        "album/../../etc",
        "charts/albums",
        "",
    ],
)
async def test_play_media_rejects_foreign_content(
    hass: HomeAssistant,
    setup_entry: MockConfigEntry,
    fake_client: FakeClient,
    media_id: str,
) -> None:
    with pytest.raises(ServiceValidationError):
        await _call(
            hass, "play_media", media_content_type="music", media_content_id=media_id
        )
    assert fake_client.named("play") == []


def test_parse_media_ref() -> None:
    assert parse_media_ref(None, "track:5") == MediaRef("track", "5")
    assert parse_media_ref("playlist", "-12") == MediaRef("playlist", "-12")
    assert parse_media_ref(None, "charts/tracks") == MediaRef("charts")
    assert parse_media_ref(None, "media-source://opendeezer/e1/liked") == MediaRef(
        "liked", "", "e1"
    )
    for bad in ("5", "album/a b", "playlists", "search/foo", "track/" + "9" * 65):
        with pytest.raises(InvalidMediaRef):
            parse_media_ref(None, bad)


async def test_command_errors(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    fake_client.errors["player"] = OpenDeezerNotLoggedInError("not logged in")
    with pytest.raises(HomeAssistantError) as err:
        await _call(hass, "media_pause")
    assert err.value.translation_key == "not_logged_in"
    # A missing Deezer session is not a reason to ask for a new token.
    assert hass.config_entries.flow.async_progress() == []

    fake_client.errors["player"] = OpenDeezerApiError(502, "playback failed")
    with pytest.raises(HomeAssistantError) as err:
        await _call(hass, "media_play")
    assert err.value.translation_key == "command_failed"

    fake_client.errors["player"] = OpenDeezerAuthError("invalid_token")
    with pytest.raises(HomeAssistantError) as err:
        await _call(hass, "media_play")
    assert err.value.translation_key == "invalid_token"
    await hass.async_block_till_done()
    flows = hass.config_entries.flow.async_progress()
    assert [flow["context"]["source"] for flow in flows] == [SOURCE_REAUTH]


async def test_browse(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    entity = _entity(hass)
    root = await entity.async_browse_media()
    assert root.can_search is True
    assert [child.media_content_id for child in root.children] == [
        "flow",
        "liked",
        "playlists",
        "charts",
    ]

    playlists = await entity.async_browse_media("music", "playlists")
    playlist = playlists.children[0]
    assert playlist.media_content_id == "playlist/201"
    assert playlist.can_play and playlist.can_expand

    detail = await entity.async_browse_media("playlist", playlist.media_content_id)
    assert detail.title == "Road: Trip/Mix"
    assert [child.media_content_id for child in detail.children] == [
        "track/101",
        "track/102",
    ]
    assert detail.children[0].title == "Song One - The Band"
    assert detail.children[0].thumbnail == "https://cdn.example/cover101.jpg"
    assert detail.children[0].can_expand is False

    artist = await entity.async_browse_media("artist", "artist/9")
    assert artist.title == "The Band"
    assert [c.media_content_id for c in artist.children] == [
        "track/101",
        "album/301",
    ]
    charts = await entity.async_browse_media("music", "charts/albums")
    assert charts.children[0].media_content_id == "album/301"

    # Everything the browser offers as playable is accepted by play_media.
    for item in (playlist, detail.children[0], artist, root.children[0]):
        parse_media_ref(item.media_content_type, item.media_content_id)

    # The title comes from the header route; without it the list still loads.
    assert ("playlist", "201") in fake_client.named("header")
    album = await entity.async_browse_media("album", "album/301")
    assert album.title == "First Album"
    fake_client.errors["header"] = OpenDeezerApiError(429, "rate_limited", 2.0)
    album = await entity.async_browse_media("album", "album/301")
    assert album.title == "Album" and len(album.children) == 2
    del fake_client.errors["header"]

    with pytest.raises(BrowseError):
        await entity.async_browse_media("music", "nowhere/1")
    fake_client.errors["browse"] = OpenDeezerNotLoggedInError("not logged in")
    with pytest.raises(BrowseError, match="not signed in"):
        await entity.async_browse_media("music", "liked")


async def test_search(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    entity = _entity(hass)
    found = await entity.async_search_media(SearchMediaQuery(search_query="band"))
    assert [item.media_content_id.split("/")[0] for item in found.result] == [
        "track",
        "album",
        "playlist",
        "artist",
    ]
    only_albums = await entity.async_search_media(
        SearchMediaQuery(search_query="band", media_filter_classes=["album"])
    )
    assert [item.media_content_id for item in only_albums.result] == ["album/301"]
    assert fake_client.named("search") == ["band", "band"]
