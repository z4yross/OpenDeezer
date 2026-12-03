"""Ambient lights: the switch, the lights following the inks, the options."""

from __future__ import annotations

from datetime import timedelta
from typing import Any

from homeassistant.core import HomeAssistant, ServiceCall
from homeassistant.data_entry_flow import FlowResultType, InvalidData
from homeassistant.exceptions import HomeAssistantError
from homeassistant.util import dt as dt_util
import pytest
from pytest_homeassistant_custom_component.common import (
    MockConfigEntry,
    async_fire_time_changed,
    async_mock_service,
)

from custom_components.opendeezer.ambient import ink_to_rgb, spread
from custom_components.opendeezer.api import OpenDeezerConnectionError, SseEvent
from custom_components.opendeezer.const import (
    CONF_AMBIENT_LIGHTS,
    CONF_AMBIENT_TRANSITION,
    CONF_AMBIENT_TURN_ON,
    CONF_STREAM_QUALITY,
)

from .conftest import INKS, FakeClient, settle

SWITCH = "switch.opendeezer_192_168_1_20_ambient_lights"
COLOR = {"supported_color_modes": ["rgb"], "color_mode": "rgb"}
LIGHTS = ["light.sofa", "light.desk", "light.shelf"]
OTHER_INKS = ["#12b89a", "#f3ead6", "#0e8c76"]


def test_ink_to_rgb() -> None:
    assert ink_to_rgb("#ff5a36") == (255, 90, 54)
    # A dark ink keeps its hue at full value: the light's brightness stays.
    assert ink_to_rgb("#0c2f5e") == (33, 127, 255)
    assert ink_to_rgb("#000000") == (255, 255, 255)
    assert ink_to_rgb("hsl(1 2% 3%)") is None
    assert ink_to_rgb("#zzzzzz") is None


def test_spread_keeps_each_light_in_its_place() -> None:
    red, blue, gold = (255, 0, 0), (0, 0, 255), (255, 200, 0)
    lights = ["a", "b", "c", "d"]
    assert spread(lights, [red, blue, gold]) == {
        red: ["a", "d"],
        blue: ["b"],
        gold: ["c"],
    }
    # "b" is off: "c" still gets the third colour.
    assert spread(lights, [red, blue, gold], lambda e: e != "b") == {
        red: ["a", "d"],
        gold: ["c"],
    }
    assert spread(lights, []) == {}


@pytest.fixture
def services(hass: HomeAssistant) -> dict[str, list[ServiceCall]]:
    """Record the scene and light calls instead of running them."""
    return {
        "create": async_mock_service(hass, "scene", "create"),
        "scene_on": async_mock_service(hass, "scene", "turn_on"),
        "delete": async_mock_service(hass, "scene", "delete"),
        "light_on": async_mock_service(hass, "light", "turn_on"),
    }


@pytest.fixture
def lights(hass: HomeAssistant) -> None:
    """Three colour lights; the desk light is off."""
    hass.states.async_set("light.sofa", "on", COLOR)
    hass.states.async_set("light.desk", "off", {"supported_color_modes": ["hs"]})
    hass.states.async_set("light.shelf", "on", {"supported_color_modes": ["xy"]})
    hass.states.async_set("light.plain", "on", {"supported_color_modes": ["onoff"]})


async def _setup(hass: HomeAssistant, entry: MockConfigEntry, **options: Any) -> None:
    hass.config_entries.async_update_entry(
        entry,
        options={
            CONF_STREAM_QUALITY: "default",
            CONF_AMBIENT_LIGHTS: LIGHTS,
            CONF_AMBIENT_TRANSITION: 2.0,
            **options,
        },
    )
    assert await hass.config_entries.async_setup(entry.entry_id)
    await hass.async_block_till_done()


def _ambient(enabled: bool, inks: list[str], track: str = "101") -> SseEvent:
    return SseEvent(
        "ambient",
        {"enabled": enabled, "trackId": track if enabled else "", "inks": inks},
    )


async def _push(hass: HomeAssistant, client: FakeClient, event: SseEvent) -> None:
    await client.events.put(event)
    await settle(hass)


def _colours(calls: list[ServiceCall]) -> dict[str, tuple[int, ...]]:
    out = {}
    for call in calls:
        for entity_id in call.data["entity_id"]:
            out[entity_id] = tuple(call.data["rgb_color"])
    return out


async def test_switch_mirrors_the_engine(
    hass: HomeAssistant,
    config_entry: MockConfigEntry,
    fake_client: FakeClient,
    services: dict[str, list[ServiceCall]],
) -> None:
    await _setup(hass, config_entry, **{CONF_AMBIENT_LIGHTS: []})
    state = hass.states.get(SWITCH)
    assert state is not None and state.state == "off"

    # Switched on in the desktop app: the event stream says so.
    await _push(hass, fake_client, _ambient(True, INKS))
    state = hass.states.get(SWITCH)
    assert state.state == "on"
    assert state.attributes["colors"] == INKS

    # Switched off here: the engine is told and its answer applied.
    await hass.services.async_call(
        "switch", "turn_off", {"entity_id": SWITCH}, blocking=True
    )
    assert fake_client.named("set_ambient") == [False]
    assert hass.states.get(SWITCH).state == "off"
    await hass.services.async_call(
        "switch", "turn_on", {"entity_id": SWITCH}, blocking=True
    )
    assert fake_client.named("set_ambient") == [False, True]
    assert hass.states.get(SWITCH).state == "on"
    # No lights chosen: nothing is touched.
    await settle(hass)
    assert not services["create"] and not services["light_on"]


async def test_switch_unavailable_on_an_old_engine(
    hass: HomeAssistant, config_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    del fake_client.document["ambient"]
    await _setup(hass, config_entry)
    assert hass.states.get(SWITCH).state == "unavailable"


async def test_lights_follow_the_inks_and_are_put_back(
    hass: HomeAssistant,
    config_entry: MockConfigEntry,
    fake_client: FakeClient,
    services: dict[str, list[ServiceCall]],
    lights: None,
) -> None:
    await _setup(hass, config_entry)
    scene = f"scene.opendeezer_ambient_{config_entry.entry_id.lower()}"

    await _push(hass, fake_client, _ambient(True, INKS))
    # A snapshot first, of every chosen light.
    assert len(services["create"]) == 1
    assert services["create"][0].data == {
        "scene_id": scene.removeprefix("scene."),
        "snapshot_entities": LIGHTS,
    }
    # The lights that are on get their ink; the one that is off stays off.
    assert _colours(services["light_on"]) == {
        "light.sofa": ink_to_rgb(INKS[0]),
        "light.shelf": ink_to_rgb(INKS[2]),
    }
    assert all(c.data["transition"] == 2.0 for c in services["light_on"])

    # A new track right away: held back by the rate limit, then sent.
    calls = len(services["light_on"])
    await _push(hass, fake_client, _ambient(True, ["#000001", "#000002", "#000003"]))
    await _push(hass, fake_client, _ambient(True, OTHER_INKS, "102"))
    assert len(services["light_on"]) == calls
    async_fire_time_changed(hass, dt_util.utcnow() + timedelta(seconds=3))
    await settle(hass)
    assert _colours(services["light_on"][calls:]) == {
        "light.sofa": ink_to_rgb(OTHER_INKS[0]),
        "light.shelf": ink_to_rgb(OTHER_INKS[2]),
    }
    # The same inks again change nothing.
    calls = len(services["light_on"])
    await _push(hass, fake_client, _ambient(True, OTHER_INKS, "102"))
    async_fire_time_changed(hass, dt_util.utcnow() + timedelta(seconds=6))
    await settle(hass)
    assert len(services["light_on"]) == calls

    # Off: the snapshot is restored and dropped.
    await _push(hass, fake_client, _ambient(False, []))
    assert [c.data for c in services["scene_on"]] == [
        {"entity_id": scene, "transition": 2.0}
    ]
    assert [c.data["entity_id"] for c in services["delete"]] == [scene]
    assert len(services["light_on"]) == calls


async def test_lights_that_are_off_can_be_switched_on(
    hass: HomeAssistant,
    config_entry: MockConfigEntry,
    fake_client: FakeClient,
    services: dict[str, list[ServiceCall]],
    lights: None,
) -> None:
    await _setup(hass, config_entry, **{CONF_AMBIENT_TURN_ON: True})
    await _push(hass, fake_client, _ambient(True, INKS))
    assert _colours(services["light_on"]) == {
        "light.sofa": ink_to_rgb(INKS[0]),
        "light.desk": ink_to_rgb(INKS[1]),
        "light.shelf": ink_to_rgb(INKS[2]),
    }


async def test_unload_puts_the_lights_back(
    hass: HomeAssistant,
    config_entry: MockConfigEntry,
    fake_client: FakeClient,
    services: dict[str, list[ServiceCall]],
    lights: None,
) -> None:
    fake_client.document["ambient"] = {
        "enabled": True,
        "trackId": "101",
        "inks": INKS,
    }
    await _setup(hass, config_entry)
    await settle(hass)
    # Already on at start: snapshot and colours at once.
    assert len(services["create"]) == 1
    assert services["light_on"]
    assert await hass.config_entries.async_unload(config_entry.entry_id)
    await hass.async_block_till_done()
    assert len(services["scene_on"]) == 1


async def test_new_lights_in_the_options_start_over(
    hass: HomeAssistant,
    config_entry: MockConfigEntry,
    fake_client: FakeClient,
    services: dict[str, list[ServiceCall]],
    lights: None,
) -> None:
    await _setup(hass, config_entry)
    await _push(hass, fake_client, _ambient(True, INKS))
    assert len(services["create"]) == 1
    hass.config_entries.async_update_entry(
        config_entry,
        options={**config_entry.options, CONF_AMBIENT_LIGHTS: ["light.sofa"]},
    )
    await settle(hass)
    # The old lights are put back, the new set is snapshotted.
    assert len(services["scene_on"]) == 1
    assert len(services["create"]) == 2
    assert services["create"][1].data["snapshot_entities"] == ["light.sofa"]


async def test_options_pick_colour_lights(
    hass: HomeAssistant,
    setup_entry: MockConfigEntry,
    fake_client: FakeClient,
    lights: None,
) -> None:
    # The picker only offers lights with colour.
    result = await hass.config_entries.options.async_init(setup_entry.entry_id)
    with pytest.raises(InvalidData):
        await hass.config_entries.options.async_configure(
            result["flow_id"],
            {
                CONF_STREAM_QUALITY: "default",
                CONF_AMBIENT_LIGHTS: ["light.sofa", "light.plain"],
            },
        )

    # A light chosen earlier stays offered; if it lost its colour, it is named.
    hass.config_entries.async_update_entry(
        setup_entry, options={CONF_AMBIENT_LIGHTS: ["light.plain"]}
    )
    await hass.async_block_till_done()
    result = await hass.config_entries.options.async_init(setup_entry.entry_id)
    result = await hass.config_entries.options.async_configure(
        result["flow_id"],
        {
            CONF_STREAM_QUALITY: "default",
            CONF_AMBIENT_LIGHTS: ["light.sofa", "light.plain"],
        },
    )
    assert result["type"] is FlowResultType.FORM
    assert result["errors"] == {CONF_AMBIENT_LIGHTS: "not_color_light"}
    assert result["description_placeholders"] == {"lights": "light.plain"}

    result = await hass.config_entries.options.async_configure(
        result["flow_id"],
        {
            CONF_STREAM_QUALITY: "default",
            CONF_AMBIENT_LIGHTS: ["light.shelf", "light.sofa"],
            CONF_AMBIENT_TURN_ON: True,
            CONF_AMBIENT_TRANSITION: 4,
        },
    )
    assert result["type"] is FlowResultType.CREATE_ENTRY
    assert setup_entry.options == {
        CONF_STREAM_QUALITY: "default",
        CONF_AMBIENT_LIGHTS: ["light.shelf", "light.sofa"],
        CONF_AMBIENT_TURN_ON: True,
        CONF_AMBIENT_TRANSITION: 4.0,
    }


async def test_a_light_back_later_is_saved_before_it_is_coloured(
    hass: HomeAssistant,
    config_entry: MockConfigEntry,
    fake_client: FakeClient,
    services: dict[str, list[ServiceCall]],
    lights: None,
) -> None:
    hass.states.async_set("light.shelf", "unavailable", {})
    await _setup(hass, config_entry)
    scene = f"scene.opendeezer_ambient_{config_entry.entry_id.lower()}"
    await _push(hass, fake_client, _ambient(True, INKS))
    assert services["create"][0].data["snapshot_entities"] == [
        "light.sofa",
        "light.desk",
    ]
    assert "light.shelf" not in _colours(services["light_on"])

    # Back: saved in a scene of its own first, then coloured.
    hass.states.async_set("light.shelf", "on", {"supported_color_modes": ["xy"]})
    calls = len(services["light_on"])
    await _push(hass, fake_client, _ambient(True, OTHER_INKS, "102"))
    async_fire_time_changed(hass, dt_util.utcnow() + timedelta(seconds=3))
    await settle(hass)
    assert services["create"][1].data == {
        "scene_id": scene.removeprefix("scene.") + "_2",
        "snapshot_entities": ["light.shelf"],
    }
    assert _colours(services["light_on"][calls:])["light.shelf"] == ink_to_rgb(
        OTHER_INKS[2]
    )

    # Off: both scenes are put back.
    await _push(hass, fake_client, _ambient(False, []))
    assert [c.data["entity_id"] for c in services["scene_on"]] == [
        scene,
        scene + "_2",
    ]


async def test_no_snapshot_no_colours(
    hass: HomeAssistant,
    config_entry: MockConfigEntry,
    fake_client: FakeClient,
    lights: None,
) -> None:
    def refuse(call: ServiceCall) -> None:
        raise HomeAssistantError("no scenes here")

    hass.services.async_register("scene", "create", refuse)
    light_on = async_mock_service(hass, "light", "turn_on")
    await _setup(hass, config_entry)
    await _push(hass, fake_client, _ambient(True, INKS))
    # A light that could not be saved could not be put back: it is left alone.
    assert light_on == []


async def test_other_options_keep_the_snapshot(
    hass: HomeAssistant,
    config_entry: MockConfigEntry,
    fake_client: FakeClient,
    services: dict[str, list[ServiceCall]],
    lights: None,
) -> None:
    await _setup(hass, config_entry)
    await _push(hass, fake_client, _ambient(True, INKS))
    calls = len(services["light_on"])
    hass.config_entries.async_update_entry(
        config_entry,
        options={**config_entry.options, CONF_AMBIENT_TRANSITION: 5.0},
    )
    await settle(hass)
    async_fire_time_changed(hass, dt_util.utcnow() + timedelta(seconds=3))
    await settle(hass)
    assert services["scene_on"] == []
    assert len(services["create"]) == 1
    # The colours are sent again with the new transition.
    assert services["light_on"][calls:]
    assert all(c.data["transition"] == 5.0 for c in services["light_on"][calls:])


async def test_lights_are_put_back_when_the_engine_is_gone(
    hass: HomeAssistant,
    config_entry: MockConfigEntry,
    fake_client: FakeClient,
    services: dict[str, list[ServiceCall]],
    lights: None,
) -> None:
    await _setup(hass, config_entry)
    await _push(hass, fake_client, _ambient(True, INKS))
    coordinator = config_entry.runtime_data
    fake_client.errors["state"] = OpenDeezerConnectionError("gone")
    await coordinator.async_refresh()
    await settle(hass)
    assert not coordinator.last_update_success
    # A short outage changes nothing.
    async_fire_time_changed(hass, dt_util.utcnow() + timedelta(seconds=60))
    await settle(hass)
    assert services["scene_on"] == []
    # Two minutes: the lights are put back.
    async_fire_time_changed(hass, dt_util.utcnow() + timedelta(seconds=125))
    await settle(hass)
    assert len(services["scene_on"]) == 1

    # The engine is back, still on: the lights are saved and coloured again.
    del fake_client.errors["state"]
    fake_client.document["ambient"] = {"enabled": True, "trackId": "101", "inks": INKS}
    await coordinator.async_refresh()
    await settle(hass)
    assert len(services["create"]) == 2
