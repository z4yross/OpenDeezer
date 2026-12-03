"""Ambient lights: the chosen lights follow the colours of the playing cover.

The engine publishes the cover's three inks (the colours the desktop app
tints its background with) and the owner's on/off switch. While the switch is
on, this controller:

- takes a snapshot of the chosen lights first (``scene.create`` with
  ``snapshot_entities``), so they can be put back;
- on every new set of inks, gives each light one of them (light 1 the first
  ink, light 2 the second, and so on, round again after the third) with
  ``light.turn_on`` and a transition, at most once every
  ``AMBIENT_MIN_INTERVAL`` seconds;
- leaves lights that are off alone unless the options say otherwise.

When the switch goes off, the integration unloads or the engine has not
answered for ``AMBIENT_ENGINE_LOST_AFTER`` seconds, the snapshot is restored
and dropped. Only lights in a snapshot are ever coloured.
"""

from __future__ import annotations

import asyncio
from collections.abc import Callable, Sequence
import colorsys
import time
from typing import Any

from homeassistant.components.light import ATTR_SUPPORTED_COLOR_MODES, ColorMode
from homeassistant.const import STATE_ON, STATE_UNAVAILABLE, STATE_UNKNOWN
from homeassistant.core import CALLBACK_TYPE, HomeAssistant, callback
from homeassistant.exceptions import HomeAssistantError
from homeassistant.helpers.event import async_call_later

from .const import (
    AMBIENT_ENGINE_LOST_AFTER,
    AMBIENT_MIN_INTERVAL,
    CONF_AMBIENT_LIGHTS,
    CONF_AMBIENT_TRANSITION,
    CONF_AMBIENT_TURN_ON,
    DEFAULT_AMBIENT_TRANSITION,
    LOGGER,
)
from .coordinator import OpenDeezerConfigEntry, OpenDeezerCoordinator

# Colour modes that take an rgb_color (Home Assistant converts for xy and hs).
COLOR_MODES = frozenset(
    {ColorMode.HS, ColorMode.RGB, ColorMode.RGBW, ColorMode.RGBWW, ColorMode.XY}
)


def supports_color(attributes: dict[str, Any] | Any) -> bool:
    """Return whether a light's state attributes allow an rgb_color."""
    modes = attributes.get(ATTR_SUPPORTED_COLOR_MODES) if attributes else None
    if not modes:
        return False
    return any(mode in COLOR_MODES for mode in modes)


def ink_to_rgb(ink: str) -> tuple[int, int, int] | None:
    """Turn ``#rrggbb`` into the colour for a light, at full value.

    The inks are screen colours, often dark (a navy, a deep red). A light
    shows the hue and saturation; its brightness stays the light's own, so
    the value is raised to the top. Grey and black give white.
    """
    value = ink.strip().removeprefix("#")
    if len(value) != 6:
        return None
    try:
        r, g, b = (int(value[i : i + 2], 16) / 255 for i in (0, 2, 4))
    except ValueError:
        return None
    hue, sat, _ = colorsys.rgb_to_hsv(r, g, b)
    rf, gf, bf = colorsys.hsv_to_rgb(hue, sat, 1.0)
    return round(rf * 255), round(gf * 255), round(bf * 255)


def spread(
    lights: Sequence[str],
    colors: Sequence[tuple[int, int, int]],
    include: Callable[[str], bool] = lambda _: True,
) -> dict[tuple[int, int, int], list[str]]:
    """Give the lights the colours in turn, grouped by colour.

    A light's colour depends on its place among all chosen lights, not only
    the included ones, so it keeps its place in the pattern while another
    light is off.
    """
    out: dict[tuple[int, int, int], list[str]] = {}
    if not colors:
        return out
    for i, entity_id in enumerate(lights):
        if include(entity_id):
            out.setdefault(colors[i % len(colors)], []).append(entity_id)
    return out


class AmbientController:
    """Drive the chosen lights of one config entry from the engine's inks."""

    def __init__(
        self,
        hass: HomeAssistant,
        entry: OpenDeezerConfigEntry,
        coordinator: OpenDeezerCoordinator,
    ) -> None:
        """Initialize; nothing happens before ``async_start``."""
        self.hass = hass
        self.entry = entry
        self.coordinator = coordinator
        # A scene_id must be a slug; entry ids are letters and digits.
        self.scene_id = f"opendeezer_ambient_{entry.entry_id.lower()}"
        self.active = False
        # Lights saved in a snapshot scene, and those scenes: only these
        # lights are ever coloured, so every coloured light can be put back.
        # A light that was unavailable at the start gets a scene of its own
        # once it is back.
        self._snapshot: set[str] = set()
        self._scenes: list[str] = []
        # The chosen lights when the lights started following.
        self._active_lights: tuple[str, ...] = ()
        self._applied: tuple[str, ...] | None = None
        self._last_push = 0.0
        self._timer: CALLBACK_TYPE | None = None
        # The rate limit's wait is over: the next sync pushes at once.
        self._due = False
        # The engine stopped answering; after AMBIENT_ENGINE_LOST_AFTER the
        # lights are put back (_engine_lost) until it answers again.
        self._engine_down = False
        self._lost_timer: CALLBACK_TYPE | None = None
        self._engine_lost = False
        self._lock = asyncio.Lock()
        self._unsub: Callable[[], None] | None = None
        self._clock: Callable[[], float] = time.monotonic
        self._stopped = False

    @property
    def scene_entity_id(self) -> str:
        """Return the entity id of the first snapshot scene."""
        return f"scene.{self.scene_id}"

    @property
    def lights(self) -> list[str]:
        """Return the chosen lights, in the order they were chosen."""
        value = self.entry.options.get(CONF_AMBIENT_LIGHTS) or []
        return [str(v) for v in value] if isinstance(value, list) else []

    @property
    def transition(self) -> float:
        """Return the colour transition in seconds."""
        value = self.entry.options.get(
            CONF_AMBIENT_TRANSITION, DEFAULT_AMBIENT_TRANSITION
        )
        try:
            return max(0.0, float(value))
        except (TypeError, ValueError):
            return DEFAULT_AMBIENT_TRANSITION

    @property
    def turn_on_off_lights(self) -> bool:
        """Return whether lights that are off are switched on."""
        return bool(self.entry.options.get(CONF_AMBIENT_TURN_ON, False))

    # -- life cycle --------------------------------------------------------

    @callback
    def async_start(self) -> None:
        """Follow the coordinator; act on what it already knows."""
        self._unsub = self.coordinator.async_add_listener(self._handle_update)
        self._handle_update()

    async def async_stop(self) -> None:
        """Stop following; put the lights back if they were being driven."""
        self._stopped = True
        if self._unsub:
            self._unsub()
            self._unsub = None
        self._cancel_timer()
        self._cancel_lost_timer()
        async with self._lock:
            if self.active:
                await self._async_restore()

    async def async_options_changed(self) -> None:
        """Apply new options.

        Other lights: the old ones are put back and the new ones saved. Any
        other change (transition, lights that are off) applies with the
        colours, which are sent again at once.
        """
        async with self._lock:
            if self.active and tuple(self.lights) != self._active_lights:
                await self._async_restore()
            self._applied = None
        await self.async_sync()

    @callback
    def _handle_update(self) -> None:
        self.entry.async_create_background_task(
            self.hass, self.async_sync(), name="opendeezer ambient lights"
        )

    # -- state machine -----------------------------------------------------

    def _track_engine(self) -> None:
        """Note whether the engine answers; arm the "engine lost" timer."""
        if self.coordinator.last_update_success:
            self._engine_down = False
            self._engine_lost = False
            self._cancel_lost_timer()
            return
        if not self._engine_down:
            self._engine_down = True
            self._lost_timer = async_call_later(
                self.hass, AMBIENT_ENGINE_LOST_AFTER, self._lost_fired
            )

    @callback
    def _lost_fired(self, _now: Any) -> None:
        self._lost_timer = None
        if not self.coordinator.last_update_success:
            self._engine_lost = True
            self._handle_update()

    def _cancel_lost_timer(self) -> None:
        if self._lost_timer is not None:
            self._lost_timer()
            self._lost_timer = None

    async def async_sync(self) -> None:
        """Bring the lights in line with the engine's switch and inks."""
        async with self._lock:
            if self._stopped:
                return
            self._track_engine()
            data = self.coordinator.data
            want = bool(
                data and data.ambient_enabled and self.lights and not self._engine_lost
            )
            if want and not self.active:
                self.active = True
                self._active_lights = tuple(self.lights)
                self._applied = None
                await self._async_snapshot_new_lights()
            elif not want and self.active:
                await self._async_restore()
                return
            if not self.active or data is None:
                return
            inks = data.ambient_inks
            if not inks or inks == self._applied:
                self._due = False
                return
            wait = self._last_push + AMBIENT_MIN_INTERVAL - self._clock()
            if wait > 0 and not self._due:
                # A newer colour replaces any older one still waiting.
                if self._timer is None:
                    self._timer = async_call_later(self.hass, wait, self._timer_fired)
                return
            await self._async_snapshot_new_lights()
            await self._async_push(inks)

    @callback
    def _timer_fired(self, _now: Any) -> None:
        self._timer = None
        self._due = True
        self._handle_update()

    def _cancel_timer(self) -> None:
        self._due = False
        if self._timer is not None:
            self._timer()
            self._timer = None

    # -- Home Assistant calls ----------------------------------------------

    def _available(self, entity_id: str) -> bool:
        state = self.hass.states.get(entity_id)
        return state is not None and state.state not in (
            STATE_UNAVAILABLE,
            STATE_UNKNOWN,
        )

    async def _async_snapshot_new_lights(self) -> None:
        """Save the chosen lights that are available and not saved yet."""
        lights = [
            entity_id
            for entity_id in self.lights
            if entity_id not in self._snapshot and self._available(entity_id)
        ]
        if not lights:
            return
        scene_id = self.scene_id
        if self._scenes:
            scene_id = f"{self.scene_id}_{len(self._scenes) + 1}"
        try:
            await self.hass.services.async_call(
                "scene",
                "create",
                {"scene_id": scene_id, "snapshot_entities": lights},
                blocking=True,
            )
        except HomeAssistantError as err:
            # A light that cannot be put back is not coloured.
            LOGGER.warning("Could not take a snapshot of the lights: %s", err)
            return
        self._scenes.append(scene_id)
        self._snapshot.update(lights)

    async def _async_restore(self) -> None:
        self._cancel_timer()
        self.active = False
        self._applied = None
        self._active_lights = ()
        scenes, self._scenes, self._snapshot = self._scenes, [], set()
        for scene_id in scenes:
            entity_id = f"scene.{scene_id}"
            data: dict[str, Any] = {"entity_id": entity_id}
            if self.transition:
                data["transition"] = self.transition
            try:
                await self.hass.services.async_call(
                    "scene", "turn_on", data, blocking=True
                )
            except HomeAssistantError as err:
                LOGGER.warning("Could not put the lights back: %s", err)
            try:
                await self.hass.services.async_call(
                    "scene", "delete", {"entity_id": entity_id}, blocking=True
                )
            except HomeAssistantError as err:
                LOGGER.debug("Could not remove the snapshot scene: %s", err)

    async def _async_push(self, inks: tuple[str, ...]) -> None:
        self._due = False
        self._applied = inks
        self._last_push = self._clock()
        colors = [c for c in (ink_to_rgb(ink) for ink in inks) if c is not None]

        def include(entity_id: str) -> bool:
            # Only lights that can be put back are coloured.
            if entity_id not in self._snapshot or not self._available(entity_id):
                return False
            state = self.hass.states.get(entity_id)
            is_on = state is not None and state.state == STATE_ON
            return is_on or self.turn_on_off_lights

        by_color = spread(self.lights, colors, include)
        for rgb, entity_ids in by_color.items():
            data: dict[str, Any] = {"entity_id": entity_ids, "rgb_color": list(rgb)}
            if self.transition:
                data["transition"] = self.transition
            try:
                await self.hass.services.async_call(
                    "light", "turn_on", data, blocking=True
                )
            except HomeAssistantError as err:
                LOGGER.warning("Could not colour %s: %s", ", ".join(entity_ids), err)
