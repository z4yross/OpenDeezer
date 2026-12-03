"""Media source browse/resolve, the play_on action and diagnostics."""

from __future__ import annotations

import json
import logging
from typing import Any
from unittest.mock import patch

from homeassistant.components import media_source
from homeassistant.components.media_player import (
    BrowseError,
    MediaPlayerEntityFeature,
    SearchMediaQuery,
)
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import HomeAssistantError, ServiceValidationError
import pytest
from pytest_homeassistant_custom_component.common import (
    MockConfigEntry,
    async_mock_service,
)

from custom_components.opendeezer.api import (
    OpenDeezerApiError,
    OpenDeezerNotLoggedInError,
    SseEvent,
)
from custom_components.opendeezer.const import (
    CONF_STREAM_BASE_URL,
    CONF_STREAM_QUALITY,
    DOMAIN,
)
from custom_components.opendeezer.diagnostics import (
    async_get_config_entry_diagnostics,
)

from .conftest import (
    ENTITY_ID,
    HOST,
    SIGNED_URL,
    TOKEN,
    TRACK,
    FakeClient,
    settle,
)

SONOS = "media_player.sonos"
DLNA = "media_player.old_dlna"


def _uri(entry: MockConfigEntry, path: str = "") -> str:
    suffix = f"/{path}" if path else ""
    return f"media-source://{DOMAIN}/{entry.entry_id}{suffix}"


async def test_source_is_listed(
    hass: HomeAssistant, setup_entry: MockConfigEntry
) -> None:
    root = await media_source.async_browse_media(hass, None)
    assert DOMAIN in [child.domain for child in root.children]


async def test_browse(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    root = await media_source.async_browse_media(hass, f"media-source://{DOMAIN}")
    assert root.title == f"OpenDeezer ({HOST})"
    assert [child.identifier for child in root.children] == [
        f"{setup_entry.entry_id}/flow",
        f"{setup_entry.entry_id}/liked",
        f"{setup_entry.entry_id}/playlists",
        f"{setup_entry.entry_id}/charts",
    ]
    # A media source answers one URL per item: containers are not playable.
    assert not any(child.can_play for child in root.children)

    liked = await media_source.async_browse_media(hass, _uri(setup_entry, "liked"))
    assert liked.can_play is False
    track = liked.children[0]
    assert track.can_play is True and track.can_expand is False
    assert track.media_content_id == _uri(setup_entry, "track/101")

    playlists = await media_source.async_browse_media(
        hass, _uri(setup_entry, "playlists")
    )
    detail = await media_source.async_browse_media(
        hass, playlists.children[0].media_content_id
    )
    assert detail.title == "Road: Trip/Mix"
    assert len(detail.children) == 2

    with pytest.raises(BrowseError):
        await media_source.async_browse_media(hass, _uri(setup_entry, "bogus/1"))
    with pytest.raises(BrowseError):
        await media_source.async_browse_media(
            hass, f"media-source://{DOMAIN}/not-an-entry/liked"
        )
    fake_client.errors["browse"] = OpenDeezerNotLoggedInError("not logged in")
    with pytest.raises(BrowseError, match="not signed in"):
        await media_source.async_browse_media(hass, _uri(setup_entry, "flow"))


async def test_browse_with_two_engines(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    other = MockConfigEntry(
        domain=DOMAIN,
        title="OpenDeezer (10.0.0.9)",
        unique_id="other",
        data=dict(setup_entry.data),
    )
    other.add_to_hass(hass)
    assert await hass.config_entries.async_setup(other.entry_id)
    await hass.async_block_till_done()
    root = await media_source.async_browse_media(hass, f"media-source://{DOMAIN}")
    assert sorted(child.identifier for child in root.children) == sorted(
        [setup_entry.entry_id, other.entry_id]
    )
    inner = await media_source.async_browse_media(hass, _uri(other))
    assert inner.children[0].identifier == f"{other.entry_id}/flow"


async def test_resolve(
    hass: HomeAssistant,
    setup_entry: MockConfigEntry,
    fake_client: FakeClient,
    caplog: pytest.LogCaptureFixture,
) -> None:
    caplog.set_level(logging.DEBUG)
    play = await media_source.async_resolve_media(
        hass, _uri(setup_entry, "track/101"), SONOS
    )
    assert play.url == SIGNED_URL
    assert play.mime_type == "audio/mpeg"
    assert fake_client.named("stream_url") == [("101", None, None)]

    hass.config_entries.async_update_entry(
        setup_entry,
        options={
            CONF_STREAM_QUALITY: "flac",
            CONF_STREAM_BASE_URL: "http://10.0.0.5:7655",
        },
    )
    play = await media_source.async_resolve_media(
        hass, _uri(setup_entry, "track/101"), SONOS
    )
    assert play.mime_type == "audio/flac"
    assert fake_client.named("stream_url")[-1] == (
        "101",
        "flac",
        "http://10.0.0.5:7655",
    )
    # Neither the signed URL nor the token reaches the log.
    assert "SIGSECRET" not in caplog.text
    assert TOKEN not in caplog.text


@pytest.mark.parametrize("path", ["album/301", "liked", "track/../x", "track", ""])
async def test_resolve_only_tracks(
    hass: HomeAssistant,
    setup_entry: MockConfigEntry,
    fake_client: FakeClient,
    path: str,
) -> None:
    with pytest.raises(media_source.Unresolvable):
        await media_source.async_resolve_media(hass, _uri(setup_entry, path), SONOS)
    assert fake_client.named("stream_url") == []


async def test_resolve_errors(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    fake_client.errors["stream"] = OpenDeezerNotLoggedInError("not logged in")
    with pytest.raises(media_source.Unresolvable, match="not signed in"):
        await media_source.async_resolve_media(
            hass, _uri(setup_entry, "track/1"), SONOS
        )
    fake_client.errors["stream"] = OpenDeezerApiError(403, "forbidden_scope")
    with pytest.raises(media_source.Unresolvable, match="forbidden_scope"):
        await media_source.async_resolve_media(
            hass, _uri(setup_entry, "track/1"), SONOS
        )
    with pytest.raises(media_source.Unresolvable):
        await media_source.async_resolve_media(
            hass, f"media-source://{DOMAIN}/gone/track/1", SONOS
        )


# -- opendeezer.play_on --------------------------------------------------------


def _speakers(hass: HomeAssistant) -> list[Any]:
    hass.states.async_set(
        SONOS,
        "idle",
        {
            "supported_features": MediaPlayerEntityFeature.PLAY_MEDIA
            | MediaPlayerEntityFeature.MEDIA_ENQUEUE
        },
    )
    hass.states.async_set(
        DLNA, "idle", {"supported_features": MediaPlayerEntityFeature.PLAY_MEDIA}
    )
    return async_mock_service(hass, "media_player", "play_media")


async def test_play_on_queues_a_playlist(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    calls = _speakers(hass)
    response = await hass.services.async_call(
        DOMAIN,
        "play_on",
        {"entity_id": [SONOS, DLNA], "media_content_id": "playlist/201"},
        blocking=True,
        return_response=True,
    )
    sonos = [call.data for call in calls if call.data["entity_id"] == SONOS]
    dlna = [call.data for call in calls if call.data["entity_id"] == DLNA]

    assert [c["media_content_id"] for c in sonos] == [
        _uri(setup_entry, "track/101"),
        _uri(setup_entry, "track/102"),
    ]
    assert [c["enqueue"] for c in sonos] == ["replace", "add"]
    assert sonos[0]["media_content_type"] == "music"
    assert sonos[0]["extra"]["title"] == "Song One"
    assert sonos[0]["extra"]["metadata"]["artist"] == "The Band"

    # No queue on this player: the first track only, and no enqueue argument.
    assert len(dlna) == 1 and "enqueue" not in dlna[0]
    assert response == {
        SONOS: {
            "tracks_sent": 2,
            "tracks_pending": 0,
            "tracks_requested": 2,
            "enqueue_supported": True,
        },
        DLNA: {
            "tracks_sent": 1,
            "tracks_pending": 0,
            "tracks_requested": 2,
            "enqueue_supported": False,
        },
    }
    # Media source ids are sent, so no signed URL was minted here.
    assert fake_client.named("stream_url") == []


async def test_play_on_modes(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    calls = _speakers(hass)
    await hass.services.async_call(
        DOMAIN,
        "play_on",
        {"entity_id": SONOS, "media_content_id": "album/301", "enqueue": "next"},
        blocking=True,
    )
    # "next" inserts after the playing item, so the list is sent backwards.
    assert [(c.data["media_content_id"][-3:], c.data["enqueue"]) for c in calls] == [
        ("102", "next"),
        ("101", "next"),
    ]

    calls.clear()
    await hass.services.async_call(
        DOMAIN,
        "play_on",
        {
            "entity_id": SONOS,
            "media_content_id": "liked",
            "limit": 1,
            "send_url": True,
            "enqueue": "add",
        },
        blocking=True,
    )
    assert len(calls) == 1
    assert calls[0].data["media_content_id"] == SIGNED_URL
    assert calls[0].data["media_content_type"] == "audio/mpeg"
    assert calls[0].data["enqueue"] == "add"

    calls.clear()
    await hass.services.async_call(
        DOMAIN,
        "play_on",
        {"entity_id": SONOS, "media_content_id": "777", "media_content_type": "track"},
        blocking=True,
    )
    # A bare track id gets its title and cover from /api/track/{id}.
    assert fake_client.named("track") == ["777"]
    assert calls[0].data["extra"]["title"] == "Song One"
    assert calls[0].data["extra"]["thumb"] == "https://cdn.example/cover101.jpg"

    calls.clear()
    fake_client.errors["track"] = OpenDeezerApiError(502, "metadata_unavailable")
    await hass.services.async_call(
        DOMAIN,
        "play_on",
        {"entity_id": SONOS, "media_content_id": "track/778"},
        blocking=True,
    )
    # No metadata is not a reason to refuse to play.
    assert calls[0].data["media_content_id"].endswith("/track/778")
    assert "extra" not in calls[0].data


async def test_play_on_validation(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    calls = _speakers(hass)

    async def play_on(**data: Any) -> None:
        await hass.services.async_call(DOMAIN, "play_on", data, blocking=True)

    with pytest.raises(ServiceValidationError) as err:
        await play_on(entity_id=ENTITY_ID, media_content_id="flow")
    assert err.value.translation_key == "target_is_self"
    with pytest.raises(ServiceValidationError) as err:
        await play_on(entity_id="media_player.ghost", media_content_id="flow")
    assert err.value.translation_key == "target_not_found"
    with pytest.raises(ServiceValidationError) as err:
        await play_on(entity_id=SONOS, media_content_id="https://example.com/a.mp3")
    assert err.value.translation_key == "unsupported_media"
    with pytest.raises(ServiceValidationError) as err:
        await play_on(
            entity_id=SONOS, media_content_id="flow", config_entry_id="missing"
        )
    assert err.value.translation_key == "entry_not_found"

    fake_client.errors["browse"] = OpenDeezerNotLoggedInError("not logged in")
    with pytest.raises(HomeAssistantError) as failed:
        await play_on(entity_id=SONOS, media_content_id="flow")
    assert failed.value.translation_key == "not_logged_in"
    assert calls == []


# -- diagnostics ---------------------------------------------------------------


async def test_diagnostics_redaction(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    hass.config_entries.async_update_entry(
        setup_entry, options={CONF_STREAM_BASE_URL: "http://10.9.8.7:7655"}
    )
    diag = await async_get_config_entry_diagnostics(hass, setup_entry)
    text = json.dumps(diag, default=str)
    assert TOKEN not in text
    assert "odt_" not in text
    assert HOST not in text
    assert "10.9.8.7" not in text
    assert "Private Person" not in text
    assert diag["entry"]["data"]["token"] == "**REDACTED**"
    assert diag["engine_version"] == "3.9.9"
    assert diag["data"]["player"]["state"] == "playing"
    assert diag["push"]["connected"] is False


async def test_resolve_when_signed_out(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    """The engine signs URLs while signed out; do not hand out dead links."""
    setup_entry.runtime_data.async_apply_event(
        SseEvent("auth", {"loggedIn": False, "account": None})
    )
    with pytest.raises(media_source.Unresolvable, match="not signed in"):
        await media_source.async_resolve_media(
            hass, _uri(setup_entry, "track/101"), SONOS
        )
    assert fake_client.named("stream_url") == []


async def test_source_search(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    if not hasattr(media_source, "async_search_media"):
        pytest.skip("this Home Assistant has no search in media sources")
    root = await media_source.async_browse_media(hass, f"media-source://{DOMAIN}")
    assert root.can_search is True
    found = await media_source.async_search_media(
        hass, root.media_content_id, SearchMediaQuery(search_query="band")
    )
    assert [(item.identifier, item.can_play) for item in found.result] == [
        (f"{setup_entry.entry_id}/track/101", True),
        (f"{setup_entry.entry_id}/album/301", False),
        (f"{setup_entry.entry_id}/playlist/201", False),
        (f"{setup_entry.entry_id}/artist/9", False),
    ]


async def test_play_on_paces_long_lists(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    """The head of the list is sent in the call, the rest in the background."""
    calls = _speakers(hass)
    many = [{**TRACK, "id": str(1000 + n)} for n in range(12)]
    with patch.object(fake_client, "async_playlist_tracks", return_value=many):
        response = await hass.services.async_call(
            DOMAIN,
            "play_on",
            {"entity_id": [SONOS, DLNA], "media_content_id": "playlist/201"},
            blocking=True,
            return_response=True,
        )
    # Round-robin: both speakers got their first track at once.
    assert [c.data["entity_id"] for c in calls[:2]] == [SONOS, DLNA]
    assert len(calls) == 8
    assert response[SONOS]["tracks_sent"] == 7
    assert response[SONOS]["tracks_pending"] == 5
    assert response[DLNA] == {
        "tracks_sent": 1,
        "tracks_pending": 0,
        "tracks_requested": 12,
        "enqueue_supported": False,
    }
    for _ in range(10):
        await settle(hass)
    sonos = [c.data for c in calls if c.data["entity_id"] == SONOS]
    assert [c["media_content_id"].rsplit("/", 1)[1] for c in sonos] == [
        str(1000 + n) for n in range(12)
    ]
    assert [c["enqueue"] for c in sonos] == ["replace"] + ["add"] * 11
