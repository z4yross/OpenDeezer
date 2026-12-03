"""The OpenDeezer integration."""

from __future__ import annotations

from homeassistant.const import CONF_HOST, CONF_PORT, CONF_TOKEN, Platform
from homeassistant.core import HomeAssistant
from homeassistant.helpers import config_validation as cv
from homeassistant.helpers.aiohttp_client import async_get_clientsession
from homeassistant.helpers.typing import ConfigType

from .ambient import AmbientController
from .api import OpenDeezerClient
from .const import DOMAIN
from .coordinator import OpenDeezerConfigEntry, OpenDeezerCoordinator
from .services import async_setup_services

PLATFORMS: list[Platform] = [Platform.MEDIA_PLAYER, Platform.SWITCH]

CONFIG_SCHEMA = cv.config_entry_only_config_schema(DOMAIN)


async def async_setup(hass: HomeAssistant, config: ConfigType) -> bool:
    """Register the integration's actions."""
    async_setup_services(hass)
    return True


async def async_setup_entry(hass: HomeAssistant, entry: OpenDeezerConfigEntry) -> bool:
    """Set up one OpenDeezer engine."""
    client = OpenDeezerClient(
        async_get_clientsession(hass),
        entry.data[CONF_HOST],
        entry.data[CONF_PORT],
        entry.data[CONF_TOKEN],
    )
    coordinator = OpenDeezerCoordinator(hass, entry, client)
    await coordinator.async_config_entry_first_refresh()
    entry.runtime_data = coordinator

    await hass.config_entries.async_forward_entry_setups(entry, PLATFORMS)
    coordinator.async_start_push()

    ambient = AmbientController(hass, entry, coordinator)
    coordinator.ambient = ambient
    ambient.async_start()
    entry.async_on_unload(entry.add_update_listener(_async_options_updated))
    return True


async def _async_options_updated(
    hass: HomeAssistant, entry: OpenDeezerConfigEntry
) -> None:
    """Apply new options; only the ambient lights need telling."""
    if (ambient := entry.runtime_data.ambient) is not None:
        await ambient.async_options_changed()


async def async_unload_entry(hass: HomeAssistant, entry: OpenDeezerConfigEntry) -> bool:
    """Unload a config entry; the event stream task ends with it.

    Lights that were following the music are put back first.
    """
    if (ambient := entry.runtime_data.ambient) is not None:
        await ambient.async_stop()
    return await hass.config_entries.async_unload_platforms(entry, PLATFORMS)
