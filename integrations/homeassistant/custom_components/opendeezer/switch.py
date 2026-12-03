"""The ambient lights switch: mirrors the engine's setting both ways."""

from __future__ import annotations

from typing import Any

from homeassistant.components.switch import SwitchEntity
from homeassistant.const import EntityCategory
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import HomeAssistantError
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback
from homeassistant.helpers.update_coordinator import CoordinatorEntity

from .api import OpenDeezerAuthError, OpenDeezerError
from .const import DOMAIN
from .coordinator import OpenDeezerConfigEntry, OpenDeezerCoordinator
from .media_player import device_info

PARALLEL_UPDATES = 0


async def async_setup_entry(
    hass: HomeAssistant,
    entry: OpenDeezerConfigEntry,
    async_add_entities: AddConfigEntryEntitiesCallback,
) -> None:
    """Add the ambient lights switch of one engine."""
    async_add_entities([OpenDeezerAmbientSwitch(entry.runtime_data)])


class OpenDeezerAmbientSwitch(CoordinatorEntity[OpenDeezerCoordinator], SwitchEntity):
    """On while the chosen lights follow the colours of the playing cover.

    The switch lives in the engine (the desktop app has the same toggle), so
    this entity only reports and changes it there.
    """

    _attr_has_entity_name = True
    _attr_translation_key = "ambient_lights"
    _attr_entity_category = EntityCategory.CONFIG

    def __init__(self, coordinator: OpenDeezerCoordinator) -> None:
        """Initialize for one engine."""
        super().__init__(coordinator)
        entry = coordinator.config_entry
        self._attr_unique_id = f"{entry.unique_id or entry.entry_id}_ambient_lights"
        self._attr_device_info = device_info(coordinator)

    @property
    def available(self) -> bool:
        """Return False for an engine without the switch, or out of reach."""
        data = self.coordinator.data
        return super().available and data is not None and data.ambient_supported

    @property
    def is_on(self) -> bool:
        """Return the engine's switch."""
        data = self.coordinator.data
        return bool(data and data.ambient_enabled)

    @property
    def extra_state_attributes(self) -> dict[str, Any]:
        """Return the colours the lights are given."""
        data = self.coordinator.data
        return {"colors": list(data.ambient_inks) if data else []}

    async def async_turn_on(self, **kwargs: Any) -> None:
        """Switch on in the engine."""
        await self._async_set(True)

    async def async_turn_off(self, **kwargs: Any) -> None:
        """Switch off in the engine."""
        await self._async_set(False)

    async def _async_set(self, enabled: bool) -> None:
        try:
            status = await self.coordinator.client.async_set_ambient(enabled)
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
        self.coordinator.async_apply_ambient(status)
