"""HTTP client for the OpenDeezer engine API (docs/web-api.md).

This module is the only place that knows the wire format. It has no Home
Assistant imports, so it can be exercised on its own.

Never log the token, a ticket or a signed stream URL from here.
"""

from __future__ import annotations

import asyncio
from collections.abc import AsyncIterator, Mapping
from dataclasses import dataclass
from datetime import UTC, datetime
import ipaddress
import json
from typing import Any

import aiohttp
from yarl import URL

HEADER_SESSION = "X-OpenDeezer-Session"

DEFAULT_TIMEOUT = 10.0
BROWSE_TIMEOUT = 20.0
SSE_CONNECT_TIMEOUT = 10.0
SSE_READ_TIMEOUT = 65.0
# Upper bound for one buffered SSE event (a queue event carries every track).
SSE_MAX_EVENT_BYTES = 16 * 1024 * 1024

# Error strings of websession.Middleware that mean "this token is not valid".
_SESSION_ERRORS = frozenset(
    {"invalid_token", "invalid_session", "session_required", "invalid_ticket"}
)
_NOT_LOGGED_IN = "not logged in"

MIME_MP3 = "audio/mpeg"
MIME_FLAC = "audio/flac"


class OpenDeezerError(Exception):
    """Base error of the client."""


class OpenDeezerConnectionError(OpenDeezerError):
    """The engine could not be reached, or it did not answer in time."""


class OpenDeezerAuthError(OpenDeezerError):
    """The token is missing, unknown or revoked."""


class OpenDeezerNotLoggedInError(OpenDeezerError):
    """The engine has no Deezer session (the user must sign in on the PC)."""


class OpenDeezerApiError(OpenDeezerError):
    """Any other error answer."""

    def __init__(
        self, status: int, code: str, retry_after: float | None = None
    ) -> None:
        """Keep the HTTP status, the API error string and any Retry-After."""
        super().__init__(f"HTTP {status}: {code}" if code else f"HTTP {status}")
        self.status = status
        self.code = code
        self.retry_after = retry_after


class OpenDeezerForbiddenError(OpenDeezerApiError):
    """403: host guard, missing token scope or role."""


@dataclass(frozen=True, slots=True)
class SseEvent:
    """One server-sent event."""

    event: str
    data: Any


@dataclass(frozen=True, slots=True)
class StreamUrl:
    """A signed, expiring audio URL a speaker can fetch without headers."""

    url: str
    mime_type: str
    expires_at: datetime | None
    # True when the account only gets the 30 s preview of this track (only
    # known when the URL had to be probed).
    preview: bool = False
    # False when the type is what was asked for, which the account's
    # entitlement may still lower (FLAC asked, MP3 served).
    exact: bool = False

    def __repr__(self) -> str:
        """Keep the signed URL out of logs and tracebacks."""
        return f"StreamUrl(url=<redacted>, mime_type={self.mime_type!r})"


class SseParser:
    """Incremental text/event-stream parser."""

    def __init__(self, max_bytes: int = SSE_MAX_EVENT_BYTES) -> None:
        """Initialize an empty parser."""
        self._buffer = b""
        self._event = ""
        self._data: list[str] = []
        self._max_bytes = max_bytes

    def feed(self, chunk: bytes) -> list[SseEvent]:
        """Add bytes; return the events they complete."""
        self._buffer += chunk
        if len(self._buffer) > self._max_bytes:
            raise OpenDeezerApiError(0, "event stream line too long")
        events: list[SseEvent] = []
        while True:
            newline = self._buffer.find(b"\n")
            if newline < 0:
                break
            raw = self._buffer[:newline]
            self._buffer = self._buffer[newline + 1 :]
            line = raw.rstrip(b"\r").decode("utf-8", errors="replace")
            if line == "":
                if event := self._dispatch():
                    events.append(event)
                continue
            if line.startswith(":"):
                continue
            name, _, value = line.partition(":")
            value = value.removeprefix(" ")
            if name == "event":
                self._event = value
            elif name == "data":
                self._data.append(value)
        return events

    def _dispatch(self) -> SseEvent | None:
        event, data = self._event or "message", self._data
        self._event, self._data = "", []
        if not data:
            return None
        try:
            payload = json.loads("\n".join(data))
        except ValueError:
            return None
        return SseEvent(event, payload)


def mime_for_format(fmt: str | None) -> str:
    """Map an engine format or quality name ("FLAC", "mp3_320") to a mime type."""
    return MIME_FLAC if fmt and "flac" in fmt.lower() else MIME_MP3


def _parse_expiry(value: Any) -> datetime | None:
    """Parse expiresAt: RFC 3339 text, or unix seconds / milliseconds."""
    if isinstance(value, bool) or value is None:
        return None
    if isinstance(value, int | float):
        seconds = value / 1000 if value > 1e11 else value
        try:
            return datetime.fromtimestamp(seconds, UTC)
        except (OverflowError, OSError, ValueError):
            return None
    if isinstance(value, str):
        try:
            parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
        except ValueError:
            return None
        return parsed if parsed.tzinfo else parsed.replace(tzinfo=UTC)
    return None


def _is_loopback(host: str | None) -> bool:
    if not host:
        return False
    if host == "localhost" or host.endswith(".localhost"):
        return True
    try:
        return ipaddress.ip_address(host).is_loopback
    except ValueError:
        return False


class OpenDeezerClient:
    """Typed access to one OpenDeezer engine."""

    def __init__(
        self,
        session: aiohttp.ClientSession,
        host: str,
        port: int,
        token: str,
        *,
        request_timeout: float = DEFAULT_TIMEOUT,
    ) -> None:
        """Initialize; ``session`` is owned by the caller."""
        self._session = session
        self._token = token
        self._timeout = request_timeout
        self._base = URL.build(scheme="http", host=host, port=port)

    @property
    def base_url(self) -> str:
        """Return the engine origin, e.g. ``http://192.168.1.20:7655``."""
        return str(self._base).rstrip("/")

    def __repr__(self) -> str:
        """Never include the token."""
        return f"OpenDeezerClient({self.base_url})"

    # -- transport ---------------------------------------------------------

    def _headers(self, extra: Mapping[str, str] | None = None) -> dict[str, str]:
        headers = {HEADER_SESSION: self._token, "Accept": "application/json"}
        if extra:
            headers.update(extra)
        return headers

    @staticmethod
    async def _raise_for(resp: aiohttp.ClientResponse) -> None:
        """Turn an error answer into the matching exception."""
        code = ""
        try:
            body = await resp.json(content_type=None)
            if isinstance(body, dict):
                code = str(body.get("error") or "")
        except (ValueError, aiohttp.ClientError, UnicodeDecodeError):
            code = ""
        if resp.status == 401:
            if code == _NOT_LOGGED_IN:
                raise OpenDeezerNotLoggedInError(code)
            if code in _SESSION_ERRORS or not code:
                raise OpenDeezerAuthError(code or "unauthorized")
            raise OpenDeezerApiError(resp.status, code)
        if resp.status == 403:
            raise OpenDeezerForbiddenError(resp.status, code)
        retry_after: float | None = None
        try:
            retry_after = max(0.0, float(resp.headers.get("Retry-After", "")))
        except ValueError:
            retry_after = None
        raise OpenDeezerApiError(resp.status, code, retry_after)

    async def _request(
        self,
        method: str,
        path: str,
        *,
        params: Mapping[str, str] | None = None,
        body: Any = None,
        headers: Mapping[str, str] | None = None,
        timeout: float | None = None,
        allow_not_modified: bool = False,
    ) -> tuple[Any, Mapping[str, str]]:
        url = self._base.with_path(path)
        if params:
            url = url.with_query(params)
        try:
            async with asyncio.timeout(timeout or self._timeout):
                async with self._session.request(
                    method,
                    url,
                    json=body,
                    headers=self._headers(headers),
                    allow_redirects=False,
                ) as resp:
                    if allow_not_modified and resp.status == 304:
                        return None, resp.headers
                    if resp.status >= 300:
                        await self._raise_for(resp)
                    try:
                        return await resp.json(content_type=None), resp.headers
                    except ValueError as err:
                        raise OpenDeezerApiError(
                            resp.status, "invalid JSON in response"
                        ) from err
        except TimeoutError as err:
            raise OpenDeezerConnectionError("timeout") from err
        except aiohttp.ClientError as err:
            # The message of a client error may carry the request URL; keep
            # only the class name.
            raise OpenDeezerConnectionError(type(err).__name__) from None

    async def _get(self, path: str, **kwargs: Any) -> Any:
        return (await self._request("GET", path, **kwargs))[0]

    async def _post(self, path: str, body: Any = None, **kwargs: Any) -> Any:
        return (await self._request("POST", path, body=body, **kwargs))[0]

    # -- identity and state ------------------------------------------------

    async def async_get_version(self) -> str:
        """Return the engine version."""
        doc = await self._get("/api/version")
        return str(doc.get("version") or "") if isinstance(doc, dict) else ""

    async def async_get_session(self) -> dict[str, Any]:
        """Return ``{"role", "local", ...}`` for the token."""
        doc = await self._get("/api/session")
        return doc if isinstance(doc, dict) else {}

    async def async_get_state(
        self, etag: str | None = None
    ) -> tuple[dict[str, Any] | None, str | None]:
        """Return ``(document, etag)``; the document is None when unchanged."""
        headers = {"If-None-Match": etag} if etag else None
        doc, resp_headers = await self._request(
            "GET", "/api/state", headers=headers, allow_not_modified=True
        )
        if doc is None:
            return None, etag
        if not isinstance(doc, dict):
            raise OpenDeezerApiError(200, "unexpected state document")
        return doc, resp_headers.get("ETag")

    # -- ambient lights ----------------------------------------------------

    async def async_get_ambient(self) -> dict[str, Any]:
        """Return the AmbientStatus ``{"enabled", "trackId", "inks"}``."""
        doc = await self._get("/api/ambient")
        return doc if isinstance(doc, dict) else {}

    async def async_set_ambient(self, enabled: bool) -> dict[str, Any]:
        """Switch the ambient lights on or off; returns the new AmbientStatus."""
        doc, _ = await self._request(
            "PATCH", "/api/ambient", body={"enabled": bool(enabled)}
        )
        return doc if isinstance(doc, dict) else {}

    # -- player ------------------------------------------------------------

    async def async_player_command(
        self, command: str, body: Mapping[str, Any] | None = None
    ) -> dict[str, Any]:
        """POST /api/player/<command>; returns the fresh PlayerState."""
        doc = await self._post(f"/api/player/{command}", body)
        return doc if isinstance(doc, dict) else {}

    async def async_play(self, request: Mapping[str, Any]) -> dict[str, Any]:
        """Replace the queue with a source and start it (PlayRequest)."""
        return await self.async_player_command("play", request)

    async def async_queue_add(
        self, tracks: list[dict[str, Any]], *, play_next: bool = False
    ) -> dict[str, Any]:
        """Append tracks to the queue, or insert them after the playing row."""
        doc = await self._post(
            "/api/queue/add",
            {"tracks": tracks, "next": play_next},
            timeout=BROWSE_TIMEOUT,
        )
        return doc if isinstance(doc, dict) else {}

    async def async_queue_clear(self) -> None:
        """Clear the queue."""
        await self._request("DELETE", "/api/queue")

    # -- catalogue ---------------------------------------------------------

    async def _tracks(self, path: str, key: str = "tracks") -> list[dict[str, Any]]:
        doc = await self._get(path, timeout=BROWSE_TIMEOUT)
        return _dict_list(doc, key)

    async def async_flow(self) -> list[dict[str, Any]]:
        """Return a batch of Flow tracks."""
        return await self._tracks("/api/flow")

    async def async_liked_tracks(self) -> list[dict[str, Any]]:
        """Return the liked tracks."""
        return await self._tracks("/api/library/tracks")

    async def async_library_playlists(self) -> list[dict[str, Any]]:
        """Return the user's playlists."""
        return await self._tracks("/api/library/playlists", "playlists")

    async def async_album_tracks(self, album_id: str) -> list[dict[str, Any]]:
        """Return the tracks of an album."""
        return await self._tracks(f"/api/album/{album_id}")

    async def async_playlist_tracks(self, playlist_id: str) -> list[dict[str, Any]]:
        """Return the tracks of a playlist."""
        return await self._tracks(f"/api/playlist/{playlist_id}")

    async def async_artist(self, artist_id: str) -> dict[str, Any]:
        """Return ``{"artist", "top", "albums", "related"}``."""
        doc = await self._get(f"/api/artist/{artist_id}", timeout=BROWSE_TIMEOUT)
        return doc if isinstance(doc, dict) else {}

    async def async_artist_top(self, artist_id: str) -> list[dict[str, Any]]:
        """Return an artist's top tracks."""
        return await self._tracks(f"/api/artist/{artist_id}/top")

    async def async_track_mix(self, track_id: str) -> list[dict[str, Any]]:
        """Return the song radio of a track (the seed is first)."""
        return await self._tracks(f"/api/mix/track/{track_id}")

    async def async_charts(self) -> dict[str, Any]:
        """Return ``{"tracks", "albums", "artists", "playlists"}``."""
        doc = await self._get("/api/charts", timeout=BROWSE_TIMEOUT)
        return doc if isinstance(doc, dict) else {}

    async def async_search(self, query: str) -> dict[str, Any]:
        """Return ``{"tracks", "albums", "artists", "playlists"}``."""
        doc = await self._get(
            "/api/search", params={"q": query}, timeout=BROWSE_TIMEOUT
        )
        return doc if isinstance(doc, dict) else {}

    async def async_track(self, track_id: str) -> dict[str, Any]:
        """Return one track in the engine's Track shape.

        GET /api/track/{id} answers ``{id,title,artist,album,coverUrl,
        durationMs}``; it is mapped onto the keys the track lists use.
        """
        doc = await self._get(f"/api/track/{track_id}")
        if not isinstance(doc, dict):
            return {"id": track_id}
        return {
            "id": str(doc.get("id") or track_id),
            "name": doc.get("title") or "",
            "artistLine": doc.get("artist") or "",
            "albumName": doc.get("album") or "",
            "artworkUrl": doc.get("coverUrl") or "",
            "durationMs": doc.get("durationMs") or 0,
        }

    async def async_header(self, kind: str, item_id: str) -> dict[str, Any]:
        """Return the Header of an album or a playlist.

        ``{id,kind,title,artist,coverUrl,trackCount,durationMs}``; title and
        artist are "" for a playlist outside the library.
        """
        doc = await self._get(f"/api/{kind}/{item_id}/header")
        return doc if isinstance(doc, dict) else {}

    # -- streaming to other players ---------------------------------------

    async def async_stream_url(
        self,
        track_id: str,
        quality: str | None = None,
        *,
        public_base: str | None = None,
    ) -> StreamUrl:
        """Mint a signed URL for one track (POST /api/stream-url).

        ``public_base`` replaces the origin of the answer. Without it a
        relative URL is joined to the configured origin, and a loopback origin
        in the answer is replaced by the configured one when that is not
        loopback, since a speaker cannot fetch ``127.0.0.1``. The signature
        does not cover scheme, host or port; path and query are passed on
        untouched.

        The answer names the mime type. Engines that do not are probed with a
        HEAD on the signed URL.
        """
        body: dict[str, Any] = {"trackId": track_id}
        if quality:
            body["q"] = quality
        doc = await self._post("/api/stream-url", body)
        raw = doc.get("url") if isinstance(doc, dict) else None
        if not isinstance(raw, str) or not raw:
            raise OpenDeezerApiError(200, "stream-url answer has no url")
        try:
            url = self._base.join(URL(raw))
            if public_base:
                base = URL(public_base)
                url = url.with_scheme(base.scheme).with_host(base.host or "")
                url = url.with_port(base.port)
            elif _is_loopback(url.host) and not _is_loopback(self._base.host):
                url = url.with_host(self._base.host or "").with_port(self._base.port)
        except (ValueError, TypeError) as err:
            raise OpenDeezerApiError(200, "stream-url answer is not a URL") from err
        expires = _parse_expiry(doc.get("expiresAt"))
        mime = doc.get("mime")
        if isinstance(mime, str) and mime.startswith("audio/"):
            exact = doc.get("formatSource") == "resolved"
            return StreamUrl(str(url), mime, expires, exact=exact)
        mime, preview = await self._probe_stream(url, quality)
        return StreamUrl(str(url), mime, expires, preview)

    async def _probe_stream(self, url: URL, quality: str | None) -> tuple[str, bool]:
        """HEAD the signed URL for its real Content-Type.

        Only for engines whose mint answer has no ``mime``. A failed probe
        falls back to a guess from the quality.
        """
        try:
            async with (
                asyncio.timeout(self._timeout),
                self._session.head(url, allow_redirects=False) as resp,
            ):
                if resp.status == 200:
                    mime = resp.headers.get("Content-Type", "").split(";")[0].strip()
                    preview = resp.headers.get("X-OpenDeezer-Preview") == "1"
                    if mime.startswith("audio/"):
                        return mime, preview
        except (TimeoutError, aiohttp.ClientError):
            pass
        return mime_for_format(quality), False

    # -- events ------------------------------------------------------------

    async def async_sse_ticket(self) -> str:
        """Mint a single-use ticket for one event stream connection."""
        doc = await self._post("/api/sse-ticket")
        ticket = doc.get("ticket") if isinstance(doc, dict) else None
        if not isinstance(ticket, str) or not ticket:
            raise OpenDeezerApiError(200, "sse-ticket answer has no ticket")
        return ticket

    async def async_events(self) -> AsyncIterator[SseEvent]:
        """Yield events until the stream ends; one ticket per connection.

        Returns normally when the server closes the stream. The caller
        reconnects, which mints a new ticket.
        """
        ticket = await self.async_sse_ticket()
        url = self._base.with_path("/api/events").with_query({"ticket": ticket})
        timeout = aiohttp.ClientTimeout(
            total=None, sock_connect=SSE_CONNECT_TIMEOUT, sock_read=SSE_READ_TIMEOUT
        )
        parser = SseParser()
        try:
            async with self._session.get(
                url,
                headers={"Accept": "text/event-stream", "Cache-Control": "no-cache"},
                timeout=timeout,
                allow_redirects=False,
            ) as resp:
                if resp.status != 200:
                    await self._raise_for(resp)
                async for chunk in resp.content.iter_any():
                    for event in parser.feed(chunk):
                        yield event
        except TimeoutError as err:
            raise OpenDeezerConnectionError("timeout") from err
        except aiohttp.ClientError as err:
            raise OpenDeezerConnectionError(type(err).__name__) from None


def _dict_list(doc: Any, key: str) -> list[dict[str, Any]]:
    """Return ``doc[key]`` as a list of objects, dropping anything else."""
    if not isinstance(doc, dict):
        return []
    items = doc.get(key)
    if not isinstance(items, list):
        return []
    return [item for item in items if isinstance(item, dict)]
