"""Config, reauth, reconfigure and options flows."""

from __future__ import annotations

from homeassistant.config_entries import SOURCE_USER
from homeassistant.const import CONF_HOST, CONF_PORT, CONF_TOKEN
from homeassistant.core import HomeAssistant
from homeassistant.data_entry_flow import FlowResultType
import pytest
from pytest_homeassistant_custom_component.common import MockConfigEntry

from custom_components.opendeezer.api import (
    OpenDeezerApiError,
    OpenDeezerAuthError,
    OpenDeezerConnectionError,
    OpenDeezerForbiddenError,
)
from custom_components.opendeezer.const import (
    CONF_AMBIENT_LIGHTS,
    CONF_AMBIENT_TRANSITION,
    CONF_AMBIENT_TURN_ON,
    CONF_STREAM_BASE_URL,
    CONF_STREAM_QUALITY,
    DOMAIN,
)

from .conftest import HOST, INSTANCE_ID, PORT, TOKEN, FakeClient

USER_INPUT = {CONF_HOST: HOST, CONF_PORT: PORT, CONF_TOKEN: TOKEN}


async def test_user_flow_success(hass: HomeAssistant, fake_client: FakeClient) -> None:
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}
    )
    assert result["type"] is FlowResultType.FORM
    assert result["step_id"] == "user"

    result = await hass.config_entries.flow.async_configure(
        result["flow_id"],
        {
            CONF_HOST: f" http://{HOST}:{PORT}/ ",
            CONF_PORT: PORT,
            CONF_TOKEN: f" {TOKEN}\n",
        },
    )
    await hass.async_block_till_done()
    assert result["type"] is FlowResultType.CREATE_ENTRY
    assert result["title"] == f"OpenDeezer ({HOST})"
    # A pasted URL and stray whitespace are cleaned up.
    assert result["data"] == USER_INPUT
    assert result["result"].unique_id == INSTANCE_ID
    assert fake_client.tokens[0] == TOKEN


@pytest.mark.parametrize(
    ("failing", "error", "expected"),
    [
        ("session", OpenDeezerAuthError("invalid_token"), "invalid_auth"),
        ("session", OpenDeezerConnectionError("timeout"), "cannot_connect"),
        ("session", OpenDeezerForbiddenError(403, "forbidden_host"), "forbidden_host"),
        (
            "state",
            OpenDeezerForbiddenError(403, "forbidden_scope"),
            "insufficient_scope",
        ),
        ("session", OpenDeezerApiError(429, "rate_limited"), "rate_limited"),
        ("state", OpenDeezerApiError(500, "internal error"), "unknown"),
    ],
)
async def test_user_flow_errors_then_recovers(
    hass: HomeAssistant,
    fake_client: FakeClient,
    failing: str,
    error: Exception,
    expected: str,
) -> None:
    fake_client.errors[failing] = error
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}, data=USER_INPUT
    )
    assert result["type"] is FlowResultType.FORM
    assert result["errors"] == {"base": expected}

    fake_client.errors.clear()
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], USER_INPUT
    )
    await hass.async_block_till_done()
    assert result["type"] is FlowResultType.CREATE_ENTRY


async def test_user_flow_stream_only_token(
    hass: HomeAssistant, fake_client: FakeClient
) -> None:
    fake_client.session_info["scopes"] = ["stream"]
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}, data=USER_INPUT
    )
    assert result["errors"] == {"base": "insufficient_scope"}


async def test_user_flow_already_configured_updates_address(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    result = await hass.config_entries.flow.async_init(
        DOMAIN,
        context={"source": SOURCE_USER},
        data={**USER_INPUT, CONF_HOST: "192.168.1.99"},
    )
    assert result["type"] is FlowResultType.ABORT
    assert result["reason"] == "already_configured"
    # Same installation on a new address: the entry follows it.
    assert setup_entry.data[CONF_HOST] == "192.168.1.99"


async def test_user_flow_without_instance_id(
    hass: HomeAssistant, fake_client: FakeClient
) -> None:
    """An engine that reports no instance id is matched by address."""
    del fake_client.session_info["instanceId"]
    first = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}, data=USER_INPUT
    )
    await hass.async_block_till_done()
    assert first["type"] is FlowResultType.CREATE_ENTRY
    assert first["result"].unique_id is None
    second = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}, data=USER_INPUT
    )
    assert second["type"] is FlowResultType.ABORT


async def test_reauth(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    result = await setup_entry.start_reauth_flow(hass)
    assert result["step_id"] == "reauth_confirm"

    fake_client.errors["session"] = OpenDeezerAuthError("invalid_token")
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {CONF_TOKEN: "odt_wrong"}
    )
    assert result["errors"] == {"base": "invalid_auth"}

    fake_client.errors.clear()
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {CONF_TOKEN: "odt_new"}
    )
    await hass.async_block_till_done()
    assert result["type"] is FlowResultType.ABORT
    assert result["reason"] == "reauth_successful"
    assert setup_entry.data == {**USER_INPUT, CONF_TOKEN: "odt_new"}
    # Reloaded with the new token.
    assert fake_client.tokens[-1] == "odt_new"


async def test_reauth_rejects_other_installation(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    result = await setup_entry.start_reauth_flow(hass)
    fake_client.session_info["instanceId"] = "f" * 32
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {CONF_TOKEN: "odt_other"}
    )
    assert result["type"] is FlowResultType.ABORT
    assert result["reason"] == "wrong_instance"
    assert setup_entry.data[CONF_TOKEN] == TOKEN


async def test_reconfigure(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    result = await setup_entry.start_reconfigure_flow(hass)
    assert result["step_id"] == "reconfigure"
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {**USER_INPUT, CONF_HOST: "10.0.0.7", CONF_PORT: 8000}
    )
    await hass.async_block_till_done()
    assert result["reason"] == "reconfigure_successful"
    assert setup_entry.data[CONF_HOST] == "10.0.0.7"
    assert setup_entry.data[CONF_PORT] == 8000
    assert setup_entry.title == "OpenDeezer (10.0.0.7)"


async def test_options_flow(
    hass: HomeAssistant, setup_entry: MockConfigEntry, fake_client: FakeClient
) -> None:
    result = await hass.config_entries.options.async_init(setup_entry.entry_id)
    assert result["step_id"] == "init"

    result = await hass.config_entries.options.async_configure(
        result["flow_id"],
        {CONF_STREAM_QUALITY: "flac", CONF_STREAM_BASE_URL: "ftp://nope/x"},
    )
    assert result["errors"] == {CONF_STREAM_BASE_URL: "invalid_url"}

    result = await hass.config_entries.options.async_configure(
        result["flow_id"],
        {CONF_STREAM_QUALITY: "flac", CONF_STREAM_BASE_URL: "http://10.0.0.5:7655/"},
    )
    assert result["type"] is FlowResultType.CREATE_ENTRY
    assert setup_entry.options == {
        CONF_STREAM_QUALITY: "flac",
        CONF_STREAM_BASE_URL: "http://10.0.0.5:7655",
        CONF_AMBIENT_LIGHTS: [],
        CONF_AMBIENT_TURN_ON: False,
        CONF_AMBIENT_TRANSITION: 2.0,
    }
