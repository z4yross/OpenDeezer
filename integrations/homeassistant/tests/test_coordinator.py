"""State reducer, event stream reconnects and the polling fallback."""

from __future__ import annotations

from datetime import UTC, datetime, timedelta

from homeassistant.config_entries import SOURCE_REAUTH, ConfigEntryState
from homeassistant.core import HomeAssistant
from pytest_homeassistant_custom_component.common import MockConfigEntry

from custom_components.opendeezer.api import (
    OpenDeezerApiError,
    OpenDeezerAuthError,
    OpenDeezerConnectionError,
    SseEvent,
)
from custom_components.opendeezer.const import (
    POLL_INTERVAL_FALLBACK,
    POLL_INTERVAL_PUSH,
)
from custom_components.opendeezer.coordinator import (
    OpenDeezerData,
    reduce_document,
    reduce_event,
)

from .conftest import (
    ENTITY_ID,
    PLAYER_STATE,
    TRACK2,
    FakeClient,
    settle,
    state_document,
)

T0 = datetime(2026, 12, 2, 12, 0, 0, tzinfo=UTC)


def _at(seconds: float) -> datetime:
    return T0 + timedelta(seconds=seconds)


def test_reduce_document() -> None:
    data = reduce_document(OpenDeezerData(), state_document(), T0)
    assert data.logged_in is True
    assert data.account_name == "Private Person"
    assert data.state == "playing"
    assert data.track is not None and data.track["id"] == "101"
    assert (data.position_ms, data.position_at) == (30000, T0)
    assert (data.queue_index, data.queue_length) == (0, 2)
    assert "positionMs" not in data.player and "sleep" not in data.player


def test_reduce_ambient() -> None:
    data = reduce_document(OpenDeezerData(), state_document(), T0)
    assert data.ambient_supported and not data.ambient_enabled
    assert data.ambient_inks == ()
    on = {"enabled": True, "trackId": "101", "inks": ["#ff5a36", 3, "#3d39e0"]}
    data = reduce_event(data, "ambient", on, T0)
    assert data.ambient_enabled
    assert data.ambient_inks == ("#ff5a36", "#3d39e0")
    assert reduce_event(data, "ambient", on, T0) == data
    # An engine without the switch sends no "ambient" at all.
    doc = state_document()
    del doc["ambient"]
    old = reduce_document(OpenDeezerData(), doc, T0)
    assert not old.ambient_supported and not old.ambient_enabled


def test_position_anchor_is_stable_while_playing() -> None:
    """The 1 s position tick must not produce a new snapshot."""
    data = reduce_event(OpenDeezerData(), "state", PLAYER_STATE, T0)
    for second in range(1, 6):
        tick = {**PLAYER_STATE, "positionMs": 30000 + second * 1000 + 40}
        after = reduce_event(data, "state", tick, _at(second))
        assert after == data

    # A seek moves the anchor.
    seek = reduce_event(data, "state", {**PLAYER_STATE, "positionMs": 90000}, _at(6))
    assert (seek.position_ms, seek.position_at) == (90000, _at(6))

    # So does a pause, and a paused player stays equal on repeated reports.
    paused_state = {**PLAYER_STATE, "state": "paused", "positionMs": 91000}
    paused = reduce_event(seek, "state", paused_state, _at(7))
    assert (paused.position_ms, paused.position_at) == (91000, _at(7))
    assert reduce_event(paused, "state", paused_state, _at(60)) == paused

    # And a new track, even at a position that would extrapolate fine.
    other = {**PLAYER_STATE, "track": TRACK2, "positionMs": 31000}
    changed = reduce_event(data, "state", other, _at(1))
    assert (changed.position_ms, changed.position_at) == (31000, _at(1))


def test_reduce_other_events() -> None:
    data = reduce_document(OpenDeezerData(), state_document(), T0)
    out = reduce_event(data, "auth", {"loggedIn": False, "account": None}, T0)
    assert out.logged_in is False and out.account_name is None
    queue = reduce_event(data, "queue", {"index": 1, "tracks": [1, 2, 3]}, T0)
    assert (queue.queue_index, queue.queue_length) == (1, 3)
    # Unknown events and malformed payloads change nothing.
    assert reduce_event(data, "party", {"x": 1}, T0) is data
    assert reduce_event(data, "state", "nope", T0) is data
    bad = reduce_event(data, "state", {"state": "paused", "positionMs": "x"}, T0)
    assert bad.position_ms == 0


async def test_push_updates_entity(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    coordinator = setup_entry.runtime_data
    assert hass.states.get(ENTITY_ID).state == "playing"
    assert coordinator.push_connected is False
    assert coordinator.update_interval == POLL_INTERVAL_FALLBACK

    fake_client.events.put_nowait(
        SseEvent("state", {**PLAYER_STATE, "state": "paused", "volume": 0.25})
    )
    await settle(hass)
    state = hass.states.get(ENTITY_ID)
    assert state.state == "paused"
    assert state.attributes["volume_level"] == 0.25
    # Connected: polling drops to the slow safety interval.
    assert coordinator.push_connected is True
    assert coordinator.update_interval == POLL_INTERVAL_PUSH


async def test_push_reconnects(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    coordinator = setup_entry.runtime_data
    assert fake_client.event_connects == 1

    fake_client.events.put_nowait(SseEvent("state", PLAYER_STATE))
    await settle(hass)
    assert coordinator.push_connected is True

    # Server closes the stream: reconnect, and poll fast in the meantime.
    fake_client.events.put_nowait(None)
    await settle(hass)
    assert fake_client.event_connects == 2
    assert coordinator.push_connected is False
    assert coordinator.update_interval == POLL_INTERVAL_FALLBACK

    # A network error and a 501 are survived too.
    fake_client.events.put_nowait(OpenDeezerConnectionError("timeout"))
    await settle(hass)
    assert fake_client.event_connects == 3
    assert coordinator.push_reconnects == 2

    fake_client.events.put_nowait(
        SseEvent("state", {**PLAYER_STATE, "state": "paused"})
    )
    await settle(hass)
    assert hass.states.get(ENTITY_ID).state == "paused"
    assert coordinator.push_connected is True

    fake_client.events.put_nowait(OpenDeezerApiError(501, "no streaming"))
    await settle(hass)
    # Polling is in charge; the next attempt is minutes away.
    assert fake_client.event_connects == 3
    assert coordinator.push_connected is False
    assert setup_entry.state is ConfigEntryState.LOADED


async def test_push_auth_error_starts_reauth(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    fake_client.events.put_nowait(OpenDeezerAuthError("invalid_token"))
    await settle(hass)
    flows = hass.config_entries.flow.async_progress()
    assert [flow["context"]["source"] for flow in flows] == [SOURCE_REAUTH]
    # The stream is not retried with a dead token.
    assert fake_client.event_connects == 1


async def test_poll_auth_error_starts_reauth(
    hass: HomeAssistant, config_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    fake_client.errors["state"] = OpenDeezerAuthError("invalid_token")
    assert not await hass.config_entries.async_setup(config_entry.entry_id)
    await settle(hass)
    assert config_entry.state is ConfigEntryState.SETUP_ERROR
    flows = hass.config_entries.flow.async_progress()
    assert [flow["context"]["source"] for flow in flows] == [SOURCE_REAUTH]


async def test_unreachable_retries_setup(
    hass: HomeAssistant, config_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    fake_client.errors["*"] = OpenDeezerConnectionError("timeout")
    assert not await hass.config_entries.async_setup(config_entry.entry_id)
    assert config_entry.state is ConfigEntryState.SETUP_RETRY


async def test_poll_failure_marks_unavailable_and_recovers(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    coordinator = setup_entry.runtime_data
    fake_client.errors["state"] = OpenDeezerConnectionError("timeout")
    await coordinator.async_refresh()
    await settle(hass)
    assert hass.states.get(ENTITY_ID).state == "unavailable"

    del fake_client.errors["state"]
    await coordinator.async_refresh()
    await settle(hass)
    assert hass.states.get(ENTITY_ID).state == "playing"


async def test_unload(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    assert await hass.config_entries.async_unload(setup_entry.entry_id)
    await settle(hass)
    assert setup_entry.state is ConfigEntryState.NOT_LOADED
