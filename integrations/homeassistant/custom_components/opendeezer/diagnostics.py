"""Diagnostics for OpenDeezer."""

from __future__ import annotations

from dataclasses import asdict
from typing import Any

from homeassistant.components.diagnostics import async_redact_data
from homeassistant.const import CONF_HOST, CONF_TOKEN
from homeassistant.core import HomeAssistant

from .const import CONF_STREAM_BASE_URL
from .coordinator import OpenDeezerConfigEntry

TO_REDACT = {
    CONF_TOKEN,
    CONF_HOST,
    CONF_STREAM_BASE_URL,
    "unique_id",
    "account_name",
    "url",
    "ticket",
    "error",
}


async def async_get_config_entry_diagnostics(
    hass: HomeAssistant, entry: OpenDeezerConfigEntry
) -> dict[str, Any]:
    """Return diagnostics; the token and the addresses are redacted."""
    coordinator = entry.runtime_data
    data = coordinator.data
    return async_redact_data(
        {
            "entry": {
                "data": dict(entry.data),
                "options": dict(entry.options),
                "unique_id": entry.unique_id,
            },
            "engine_version": coordinator.version,
            "push": {
                "connected": coordinator.push_connected,
                "reconnects": coordinator.push_reconnects,
                "poll_interval_s": (
                    coordinator.update_interval.total_seconds()
                    if coordinator.update_interval
                    else None
                ),
                "last_update_success": coordinator.last_update_success,
            },
            "data": asdict(data) if data else None,
        },
        TO_REDACT,
    )
