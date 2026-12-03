"""Constants for the OpenDeezer integration."""

from __future__ import annotations

from datetime import timedelta
import logging
from typing import Final

DOMAIN: Final = "opendeezer"
LOGGER: Final = logging.getLogger(__package__)

DEFAULT_PORT: Final = 7655

# Options.
CONF_STREAM_QUALITY: Final = "stream_quality"
CONF_STREAM_BASE_URL: Final = "stream_base_url"

# Ambient lights: the lights that follow the cover's colours, whether lights
# that are off are switched on, and the colour transition in seconds.
CONF_AMBIENT_LIGHTS: Final = "ambient_lights"
CONF_AMBIENT_TURN_ON: Final = "ambient_turn_on"
CONF_AMBIENT_TRANSITION: Final = "ambient_transition"
DEFAULT_AMBIENT_TRANSITION: Final = 2.0
MAX_AMBIENT_TRANSITION: Final = 30.0
# At most one colour change of the lights in this many seconds; a newer
# colour waits and replaces any older one still waiting.
AMBIENT_MIN_INTERVAL: Final = 2.0
# The lights are put back when the engine has not answered for this long.
AMBIENT_ENGINE_LOST_AFTER: Final = 120.0

QUALITY_DEFAULT: Final = "default"
STREAM_QUALITIES: Final = (QUALITY_DEFAULT, "mp3_128", "mp3_320", "flac")

# Timeouts, in seconds.
REQUEST_TIMEOUT: Final = 10
BROWSE_TIMEOUT: Final = 20
SSE_CONNECT_TIMEOUT: Final = 10
# The engine sends a keepalive comment every 20 s; three missed ones mean the
# connection is dead.
SSE_READ_TIMEOUT: Final = 65

# Polling: fast while the event stream is down, slow as a safety net while it
# is up.
POLL_INTERVAL_FALLBACK: Final = timedelta(seconds=5)
POLL_INTERVAL_PUSH: Final = timedelta(seconds=60)

SSE_BACKOFF_MIN: Final = 1.0
SSE_BACKOFF_MAX: Final = 60.0
# Retry delay when the host answers 501 (it cannot stream at all).
SSE_UNSUPPORTED_RETRY: Final = 300.0

# A reported position within this distance of the extrapolated one does not
# move the position anchor, so a playing track does not write a new state
# every second.
POSITION_TOLERANCE_MS: Final = 1500

SERVICE_PLAY_ON: Final = "play_on"
PLAY_ON_DEFAULT_LIMIT: Final = 50
PLAY_ON_MAX_LIMIT: Final = 500
# The engine rations track lookups per token: 10, refilled at one every 2 s.
# Tracks sent at once, and the delay between the ones after that.
PLAY_ON_BURST: Final = 8
PLAY_ON_INTERVAL: Final = 2.0
