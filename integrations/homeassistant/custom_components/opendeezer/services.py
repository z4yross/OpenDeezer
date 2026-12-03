"""Actions of the OpenDeezer integration."""

from __future__ import annotations

import asyncio
import contextlib
import random
from typing import Any

from homeassistant.components.media_player import (
    ATTR_MEDIA_CONTENT_ID,
    ATTR_MEDIA_CONTENT_TYPE,
    ATTR_MEDIA_ENQUEUE,
    ATTR_MEDIA_EXTRA,
    DOMAIN as MEDIA_PLAYER_DOMAIN,
    SERVICE_PLAY_MEDIA,
    MediaPlayerEnqueue,
    MediaPlayerEntityFeature,
    MediaType,
)
from homeassistant.const import ATTR_ENTITY_ID, ATTR_SUPPORTED_FEATURES
from homeassistant.core import (
    HomeAssistant,
    ServiceCall,
    ServiceResponse,
    SupportsResponse,
    callback,
)
from homeassistant.exceptions import HomeAssistantError, ServiceValidationError
from homeassistant.helpers import config_validation as cv, entity_registry as er
import voluptuous as vol

from .api import OpenDeezerError, OpenDeezerNotLoggedInError
from .browse import (
    KIND_TRACK,
    URI_PREFIX,
    InvalidMediaRef,
    async_resolve_tracks,
    parse_media_ref,
)
from .const import (
    DOMAIN,
    LOGGER,
    PLAY_ON_BURST,
    PLAY_ON_DEFAULT_LIMIT,
    PLAY_ON_INTERVAL,
    PLAY_ON_MAX_LIMIT,
    SERVICE_PLAY_ON,
)
from .coordinator import OpenDeezerConfigEntry
from .media_source import async_loaded_entries, async_mint_stream_url

ATTR_CONFIG_ENTRY_ID = "config_entry_id"
ATTR_LIMIT = "limit"
ATTR_SHUFFLE = "shuffle"
ATTR_SEND_URL = "send_url"

PLAY_ON_SCHEMA = vol.Schema(
    {
        vol.Required(ATTR_ENTITY_ID): cv.entity_ids,
        vol.Required(ATTR_MEDIA_CONTENT_ID): cv.string,
        vol.Optional(ATTR_MEDIA_CONTENT_TYPE): cv.string,
        vol.Optional(ATTR_CONFIG_ENTRY_ID): cv.string,
        vol.Optional(
            ATTR_MEDIA_ENQUEUE, default=MediaPlayerEnqueue.REPLACE
        ): vol.Coerce(MediaPlayerEnqueue),
        vol.Optional(ATTR_LIMIT, default=PLAY_ON_DEFAULT_LIMIT): vol.All(
            vol.Coerce(int), vol.Range(min=1, max=PLAY_ON_MAX_LIMIT)
        ),
        vol.Optional(ATTR_SHUFFLE, default=False): cv.boolean,
        vol.Optional(ATTR_SEND_URL, default=False): cv.boolean,
    }
)


@callback
def async_setup_services(hass: HomeAssistant) -> None:
    """Register the actions."""
    hass.services.async_register(
        DOMAIN,
        SERVICE_PLAY_ON,
        _async_play_on,
        schema=PLAY_ON_SCHEMA,
        supports_response=SupportsResponse.OPTIONAL,
    )


def _pick_entry(hass: HomeAssistant, wanted: str | None) -> OpenDeezerConfigEntry:
    entries = async_loaded_entries(hass)
    if wanted:
        for entry in entries:
            if entry.entry_id == wanted:
                return entry
        raise ServiceValidationError(
            translation_domain=DOMAIN, translation_key="entry_not_found"
        )
    if len(entries) == 1:
        return entries[0]
    raise ServiceValidationError(
        translation_domain=DOMAIN,
        translation_key="entry_not_found" if not entries else "entry_required",
    )


def _extra(track: dict[str, Any]) -> dict[str, Any]:
    """Display metadata for players that take it (Cast reads these keys)."""
    title = track.get("name")
    if not title:
        return {}
    metadata: dict[str, Any] = {"metadataType": 3, "title": title}
    if artist := track.get("artistLine"):
        metadata["artist"] = artist
    if album := track.get("albumName"):
        metadata["albumName"] = album
    extra: dict[str, Any] = {"title": title, "metadata": metadata}
    if artwork := track.get("artworkUrl"):
        metadata["images"] = [{"url": artwork}]
        extra["thumb"] = artwork
    return extra


async def _async_play_on(call: ServiceCall) -> ServiceResponse:
    """Play OpenDeezer content on media players of other integrations.

    Accepts a track, album, playlist, artist, mix, Flow or the liked tracks.

    Each track is sent to the target with ``media_player.play_media``. A
    target that supports enqueueing gets the whole list; any other target
    gets the first track only. Long lists are sent at the pace of the
    engine's lookup budget: the head now, the rest from a background task.
    """
    hass = call.hass
    data = call.data
    try:
        ref = parse_media_ref(
            data.get(ATTR_MEDIA_CONTENT_TYPE), data[ATTR_MEDIA_CONTENT_ID]
        )
    except InvalidMediaRef as err:
        raise ServiceValidationError(
            translation_domain=DOMAIN, translation_key="unsupported_media"
        ) from err
    entry = _pick_entry(hass, data.get(ATTR_CONFIG_ENTRY_ID) or ref.entry_id)

    own = {
        entity.entity_id
        for entity in er.async_entries_for_config_entry(
            er.async_get(hass), entry.entry_id
        )
    }
    targets: list[str] = data[ATTR_ENTITY_ID]
    for entity_id in targets:
        if entity_id in own:
            raise ServiceValidationError(
                translation_domain=DOMAIN, translation_key="target_is_self"
            )
        if not entity_id.startswith(f"{MEDIA_PLAYER_DOMAIN}.") or (
            hass.states.get(entity_id) is None
        ):
            raise ServiceValidationError(
                translation_domain=DOMAIN,
                translation_key="target_not_found",
                translation_placeholders={"entity_id": entity_id},
            )

    try:
        tracks = await async_resolve_tracks(entry.runtime_data.client, ref)
    except OpenDeezerNotLoggedInError as err:
        raise HomeAssistantError(
            translation_domain=DOMAIN, translation_key="not_logged_in"
        ) from err
    except OpenDeezerError as err:
        raise HomeAssistantError(
            translation_domain=DOMAIN,
            translation_key="command_failed",
            translation_placeholders={"error": str(err)},
        ) from err
    tracks = [track for track in tracks if track.get("id")]
    if ref.kind == KIND_TRACK and tracks:
        # A bare id has no title or cover; ask for them, and do without when
        # the lookup is refused (budget, Deezer unreachable, older engine).
        with contextlib.suppress(OpenDeezerError):
            tracks = [await entry.runtime_data.client.async_track(ref.id)]
    if not tracks:
        raise ServiceValidationError(
            translation_domain=DOMAIN, translation_key="nothing_to_play"
        )
    if data[ATTR_SHUFFLE]:
        random.shuffle(tracks)
    tracks = tracks[: data[ATTR_LIMIT]]

    mode: MediaPlayerEnqueue = data[ATTR_MEDIA_ENQUEUE]
    send_url: bool = data[ATTR_SEND_URL]

    async def _send(entity_id: str, position: int, track: dict[str, Any]) -> None:
        track_id = str(track["id"])
        if send_url:
            try:
                stream = await async_mint_stream_url(entry, track_id)
            except OpenDeezerError as err:
                raise HomeAssistantError(
                    translation_domain=DOMAIN,
                    translation_key="command_failed",
                    translation_placeholders={"error": str(err)},
                ) from err
            content_id, content_type = stream.url, stream.mime_type
        else:
            content_id = f"{URI_PREFIX}{entry.entry_id}/track/{track_id}"
            content_type = MediaType.MUSIC
        payload: dict[str, Any] = {
            ATTR_ENTITY_ID: entity_id,
            ATTR_MEDIA_CONTENT_ID: content_id,
            ATTR_MEDIA_CONTENT_TYPE: content_type,
        }
        if extra := _extra(track):
            payload[ATTR_MEDIA_EXTRA] = extra
        if plans[entity_id][1]:
            payload[ATTR_MEDIA_ENQUEUE] = (
                mode
                if position == 0 or mode == MediaPlayerEnqueue.NEXT
                else MediaPlayerEnqueue.ADD
            )
        await hass.services.async_call(
            MEDIA_PLAYER_DOMAIN,
            SERVICE_PLAY_MEDIA,
            payload,
            blocking=True,
            context=call.context,
        )

    # Per target: the tracks in sending order, and whether it can enqueue.
    plans: dict[str, tuple[list[dict[str, Any]], bool]] = {}
    for entity_id in targets:
        state = hass.states.get(entity_id)
        features = state.attributes.get(ATTR_SUPPORTED_FEATURES, 0) if state else 0
        can_enqueue = bool(features & MediaPlayerEntityFeature.MEDIA_ENQUEUE)
        batch = tracks if can_enqueue else tracks[:1]
        # "next" inserts right after the playing item, so the list goes in
        # backwards; every other mode sends the first track with the mode and
        # appends the rest.
        ordered = list(reversed(batch)) if mode == MediaPlayerEnqueue.NEXT else batch
        plans[entity_id] = (ordered, can_enqueue)

    # Round-robin over the targets so each one starts playing at once.
    jobs = [
        (entity_id, position, ordered[position])
        for position in range(len(tracks))
        for entity_id, (ordered, _) in plans.items()
        if position < len(ordered)
    ]
    # A speaker that probes or prefetches what it is handed makes the engine
    # look each track up, and the engine rations lookups per token (10, then
    # one every 2 s). The head of the list goes out now, the rest at that pace.
    for job in jobs[:PLAY_ON_BURST]:
        await _send(*job)
    later = jobs[PLAY_ON_BURST:]
    if later:

        async def _send_rest() -> None:
            for job in later:
                await asyncio.sleep(PLAY_ON_INTERVAL)
                try:
                    await _send(*job)
                except (HomeAssistantError, OpenDeezerError) as err:
                    # The message may carry a signed URL: log the type only.
                    LOGGER.warning(
                        "Stopped queueing on %s after an error (%s)",
                        job[0],
                        type(err).__name__,
                    )
                    return

        entry.async_create_background_task(
            hass, _send_rest(), name=f"{DOMAIN} play_on queue"
        )

    if not call.return_response:
        return None
    sent_now: dict[str, int] = dict.fromkeys(targets, 0)
    for entity_id, _, _ in jobs[:PLAY_ON_BURST]:
        sent_now[entity_id] += 1
    return {
        entity_id: {
            "tracks_sent": sent_now[entity_id],
            "tracks_pending": len(ordered) - sent_now[entity_id],
            "tracks_requested": len(tracks),
            "enqueue_supported": can_enqueue,
        }
        for entity_id, (ordered, can_enqueue) in plans.items()
    }
