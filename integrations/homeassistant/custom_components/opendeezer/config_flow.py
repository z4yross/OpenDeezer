"""Config flow for OpenDeezer."""

from __future__ import annotations

from collections.abc import Mapping
from typing import Any

from homeassistant.config_entries import ConfigFlow, ConfigFlowResult, OptionsFlow
from homeassistant.const import (
    CONF_HOST,
    CONF_PORT,
    CONF_TOKEN,
    STATE_UNAVAILABLE,
    STATE_UNKNOWN,
)
from homeassistant.core import HomeAssistant, callback
from homeassistant.helpers import config_validation as cv
from homeassistant.helpers.aiohttp_client import async_get_clientsession
from homeassistant.helpers.selector import (
    BooleanSelector,
    EntitySelector,
    EntitySelectorConfig,
    NumberSelector,
    NumberSelectorConfig,
    NumberSelectorMode,
    SelectSelector,
    SelectSelectorConfig,
    SelectSelectorMode,
    TextSelector,
    TextSelectorConfig,
    TextSelectorType,
)
import voluptuous as vol
from yarl import URL

from .ambient import supports_color
from .api import (
    OpenDeezerApiError,
    OpenDeezerAuthError,
    OpenDeezerClient,
    OpenDeezerConnectionError,
    OpenDeezerError,
    OpenDeezerForbiddenError,
)
from .const import (
    CONF_AMBIENT_LIGHTS,
    CONF_AMBIENT_TRANSITION,
    CONF_AMBIENT_TURN_ON,
    CONF_STREAM_BASE_URL,
    CONF_STREAM_QUALITY,
    DEFAULT_AMBIENT_TRANSITION,
    DEFAULT_PORT,
    DOMAIN,
    LOGGER,
    MAX_AMBIENT_TRANSITION,
    QUALITY_DEFAULT,
    STREAM_QUALITIES,
)
from .coordinator import OpenDeezerConfigEntry

SCOPE_CONTROL = "control"

_TOKEN_SELECTOR = TextSelector(TextSelectorConfig(type=TextSelectorType.PASSWORD))


def _user_schema(defaults: Mapping[str, Any]) -> vol.Schema:
    return vol.Schema(
        {
            vol.Required(
                CONF_HOST, default=defaults.get(CONF_HOST, vol.UNDEFINED)
            ): str,
            vol.Required(
                CONF_PORT, default=defaults.get(CONF_PORT, DEFAULT_PORT)
            ): cv.port,
            vol.Required(CONF_TOKEN): _TOKEN_SELECTOR,
        }
    )


def _clean_host(value: str) -> str:
    """Accept ``192.168.1.20`` as well as a pasted ``http://192.168.1.20:7655/``."""
    value = value.strip()
    if "://" in value:
        value = URL(value).host or ""
    return value.strip("[]/ ")


async def _async_validate(
    hass: HomeAssistant, host: str, port: int, token: str
) -> tuple[dict[str, Any], str | None]:
    """Check the engine and the token.

    Returns ``(session info, None)`` or ``({}, error key)``.
    """
    client = OpenDeezerClient(async_get_clientsession(hass), host, port, token)
    try:
        info = await client.async_get_session()
        scopes = info.get("scopes")
        if isinstance(scopes, list) and SCOPE_CONTROL not in scopes:
            return {}, "insufficient_scope"
        # Needs the control scope; also proves the state document parses.
        await client.async_get_state()
    except OpenDeezerAuthError:
        return {}, "invalid_auth"
    except OpenDeezerForbiddenError as err:
        if err.code == "forbidden_host":
            return {}, "forbidden_host"
        return {}, "insufficient_scope"
    except OpenDeezerConnectionError:
        return {}, "cannot_connect"
    except OpenDeezerApiError as err:
        if err.status == 429:
            return {}, "rate_limited"
        LOGGER.debug("Unexpected answer while validating: %s", err)
        return {}, "unknown"
    except OpenDeezerError:
        return {}, "unknown"
    return info, None


class OpenDeezerConfigFlow(ConfigFlow, domain=DOMAIN):
    """Handle a config flow for OpenDeezer."""

    VERSION = 1

    @staticmethod
    @callback
    def async_get_options_flow(
        config_entry: OpenDeezerConfigEntry,
    ) -> OpenDeezerOptionsFlow:
        """Return the options flow."""
        return OpenDeezerOptionsFlow()

    async def async_step_user(
        self, user_input: dict[str, Any] | None = None
    ) -> ConfigFlowResult:
        """Ask for the address of the PC and the token minted in the app."""
        errors: dict[str, str] = {}
        if user_input is not None:
            host = _clean_host(user_input[CONF_HOST])
            port: int = user_input[CONF_PORT]
            token: str = user_input[CONF_TOKEN].strip()
            if not host:
                errors[CONF_HOST] = "cannot_connect"
            else:
                info, error = await _async_validate(self.hass, host, port, token)
                if error:
                    errors["base"] = error
                else:
                    if instance_id := info.get("instanceId"):
                        await self.async_set_unique_id(str(instance_id))
                        self._abort_if_unique_id_configured(
                            updates={CONF_HOST: host, CONF_PORT: port}
                        )
                    else:
                        # Engines that do not report an instance id.
                        self._async_abort_entries_match(
                            {CONF_HOST: host, CONF_PORT: port}
                        )
                    return self.async_create_entry(
                        title=f"OpenDeezer ({host})",
                        data={CONF_HOST: host, CONF_PORT: port, CONF_TOKEN: token},
                    )
        return self.async_show_form(
            step_id="user",
            data_schema=_user_schema(user_input or {}),
            errors=errors,
        )

    async def async_step_reauth(
        self, entry_data: Mapping[str, Any]
    ) -> ConfigFlowResult:
        """Start again after the engine refused the token."""
        return await self.async_step_reauth_confirm()

    async def async_step_reauth_confirm(
        self, user_input: dict[str, Any] | None = None
    ) -> ConfigFlowResult:
        """Ask for a new token."""
        entry = self._get_reauth_entry()
        errors: dict[str, str] = {}
        if user_input is not None:
            token = user_input[CONF_TOKEN].strip()
            info, error = await _async_validate(
                self.hass, entry.data[CONF_HOST], entry.data[CONF_PORT], token
            )
            if error:
                errors["base"] = error
            else:
                if entry.unique_id and (instance_id := info.get("instanceId")):
                    await self.async_set_unique_id(str(instance_id))
                    self._abort_if_unique_id_mismatch(reason="wrong_instance")
                return self.async_update_reload_and_abort(
                    entry, data_updates={CONF_TOKEN: token}
                )
        return self.async_show_form(
            step_id="reauth_confirm",
            data_schema=vol.Schema({vol.Required(CONF_TOKEN): _TOKEN_SELECTOR}),
            description_placeholders={"host": entry.data[CONF_HOST]},
            errors=errors,
        )

    async def async_step_reconfigure(
        self, user_input: dict[str, Any] | None = None
    ) -> ConfigFlowResult:
        """Change the address (the PC got another IP) or the token."""
        entry = self._get_reconfigure_entry()
        errors: dict[str, str] = {}
        if user_input is not None:
            host = _clean_host(user_input[CONF_HOST])
            port: int = user_input[CONF_PORT]
            token = user_input[CONF_TOKEN].strip()
            info, error = await _async_validate(self.hass, host, port, token)
            if error:
                errors["base"] = error
            else:
                if entry.unique_id and (instance_id := info.get("instanceId")):
                    await self.async_set_unique_id(str(instance_id))
                    self._abort_if_unique_id_mismatch(reason="wrong_instance")
                return self.async_update_reload_and_abort(
                    entry,
                    title=f"OpenDeezer ({host})",
                    data_updates={CONF_HOST: host, CONF_PORT: port, CONF_TOKEN: token},
                )
        return self.async_show_form(
            step_id="reconfigure",
            data_schema=_user_schema(user_input or entry.data),
            errors=errors,
        )


def _color_lights(hass: HomeAssistant) -> list[str]:
    """Return the lights that can take a colour."""
    return sorted(
        state.entity_id
        for state in hass.states.async_all("light")
        if supports_color(state.attributes)
    )


def _not_color(hass: HomeAssistant, entity_ids: list[str]) -> list[str]:
    """Return the chosen lights known to have no colour.

    A light that is unavailable right now does not report its colour modes;
    it is kept.
    """
    out = []
    for entity_id in entity_ids:
        state = hass.states.get(entity_id)
        if state is None or state.state in (STATE_UNAVAILABLE, STATE_UNKNOWN):
            continue
        if not supports_color(state.attributes):
            out.append(entity_id)
    return out


class OpenDeezerOptionsFlow(OptionsFlow):
    """Options for playing on other media players and the ambient lights."""

    async def async_step_init(
        self, user_input: dict[str, Any] | None = None
    ) -> ConfigFlowResult:
        """Manage the options."""
        errors: dict[str, str] = {}
        placeholders = {"lights": ""}
        if user_input is not None:
            base = (user_input.get(CONF_STREAM_BASE_URL) or "").strip().rstrip("/")
            lights = list(user_input.get(CONF_AMBIENT_LIGHTS) or [])
            if base and not _valid_base_url(base):
                errors[CONF_STREAM_BASE_URL] = "invalid_url"
            elif bad := _not_color(self.hass, lights):
                errors[CONF_AMBIENT_LIGHTS] = "not_color_light"
                placeholders["lights"] = ", ".join(bad)
            else:
                options: dict[str, Any] = {
                    CONF_STREAM_QUALITY: user_input[CONF_STREAM_QUALITY],
                    CONF_AMBIENT_LIGHTS: lights,
                    CONF_AMBIENT_TURN_ON: bool(
                        user_input.get(CONF_AMBIENT_TURN_ON, False)
                    ),
                    CONF_AMBIENT_TRANSITION: float(
                        user_input.get(
                            CONF_AMBIENT_TRANSITION, DEFAULT_AMBIENT_TRANSITION
                        )
                    ),
                }
                if base:
                    options[CONF_STREAM_BASE_URL] = base
                return self.async_create_entry(data=options)

        chosen = list(self.config_entry.options.get(CONF_AMBIENT_LIGHTS) or [])
        pickable = sorted(set(_color_lights(self.hass)) | set(chosen))

        schema = vol.Schema(
            {
                vol.Required(
                    CONF_STREAM_QUALITY, default=QUALITY_DEFAULT
                ): SelectSelector(
                    SelectSelectorConfig(
                        options=list(STREAM_QUALITIES),
                        mode=SelectSelectorMode.DROPDOWN,
                        translation_key=CONF_STREAM_QUALITY,
                    )
                ),
                vol.Optional(CONF_STREAM_BASE_URL): TextSelector(
                    TextSelectorConfig(type=TextSelectorType.URL)
                ),
                vol.Optional(CONF_AMBIENT_LIGHTS, default=[]): EntitySelector(
                    EntitySelectorConfig(
                        domain="light", multiple=True, include_entities=pickable
                    )
                ),
                vol.Optional(CONF_AMBIENT_TURN_ON, default=False): BooleanSelector(),
                vol.Optional(
                    CONF_AMBIENT_TRANSITION, default=DEFAULT_AMBIENT_TRANSITION
                ): NumberSelector(
                    NumberSelectorConfig(
                        min=0,
                        max=MAX_AMBIENT_TRANSITION,
                        step=0.5,
                        mode=NumberSelectorMode.BOX,
                        unit_of_measurement="s",
                    )
                ),
            }
        )
        return self.async_show_form(
            step_id="init",
            data_schema=self.add_suggested_values_to_schema(
                schema, user_input or self.config_entry.options
            ),
            errors=errors,
            description_placeholders=placeholders,
        )


def _valid_base_url(value: str) -> bool:
    try:
        url = URL(value)
    except (ValueError, TypeError):
        return False
    return url.scheme in ("http", "https") and bool(url.host) and url.path in ("", "/")
