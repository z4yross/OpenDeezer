"""The HTTP client against a fake engine served on loopback."""

from __future__ import annotations

import asyncio
from collections.abc import AsyncIterator
import json
import logging
from typing import Any
from unittest.mock import AsyncMock, patch

import aiohttp
from aiohttp import web
from aiohttp.test_utils import TestServer
import pytest

from custom_components.opendeezer.api import (
    OpenDeezerApiError,
    OpenDeezerAuthError,
    OpenDeezerClient,
    OpenDeezerConnectionError,
    OpenDeezerForbiddenError,
    OpenDeezerNotLoggedInError,
    SseParser,
    StreamUrl,
    _parse_expiry,
)

from .conftest import PLAYER_STATE, state_document

GOOD = "odt_good"
STREAM_ONLY = "odt_stream"


class FakeEngine:
    """A small part of the engine API, with the same error answers."""

    def __init__(self) -> None:
        self.logged_in = True
        self.tickets: set[str] = set()
        self.ticket_count = 0
        self.requests: list[tuple[str, str, Any]] = []
        self.stream_content_type = "audio/flac"
        self.legacy_stream_url = True
        self.busy = False
        self.sse_chunks: list[bytes] = []
        self.sse_status = 200
        self.app = web.Application(middlewares=[self._auth])
        add = self.app.router.add_route
        add("GET", "/api/session", self.session)
        add("GET", "/api/version", self.version)
        add("GET", "/api/state", self.state)
        add("POST", "/api/player/{command}", self.player)
        add("POST", "/api/sse-ticket", self.ticket)
        add("GET", "/api/events", self.events)
        add("POST", "/api/stream-url", self.stream_url)
        add("*", "/api/stream/{track}", self.stream)
        add("GET", "/api/search", self.search)
        add("GET", "/api/album/{id}", self.album)
        add("GET", "/api/track/{id}", self.track)
        add("GET", "/api/{kind}/{id}/header", self.header)

    @web.middleware
    async def _auth(self, request: web.Request, handler: Any) -> web.StreamResponse:
        body = await request.text()
        self.requests.append(
            (request.method, request.path_qs, json.loads(body) if body else None)
        )
        if "ticket" in request.query or "sig" in request.query:
            return await handler(request)
        token = request.headers.get("X-OpenDeezer-Session")
        if token is None:
            return web.json_response({"error": "session_required"}, status=401)
        if token not in (GOOD, STREAM_ONLY):
            return web.json_response({"error": "invalid_token"}, status=401)
        if token == STREAM_ONLY and request.path not in (
            "/api/session",
            "/api/stream-url",
        ):
            return web.json_response({"error": "forbidden_scope"}, status=403)
        return await handler(request)

    async def session(self, request: web.Request) -> web.Response:
        return web.json_response(
            {"role": "integration", "scopes": ["control"], "instanceId": "abc"}
        )

    async def version(self, request: web.Request) -> web.Response:
        return web.json_response({"version": "3.9.9"})

    async def state(self, request: web.Request) -> web.Response:
        if request.headers.get("If-None-Match") == '"v1"':
            return web.Response(status=304)
        return web.json_response(state_document(), headers={"ETag": '"v1"'})

    async def player(self, request: web.Request) -> web.Response:
        if not self.logged_in:
            return web.json_response({"error": "not logged in"}, status=401)
        if request.match_info["command"] == "boom":
            return web.json_response({"error": "internal error"}, status=500)
        return web.json_response(PLAYER_STATE)

    async def ticket(self, request: web.Request) -> web.Response:
        self.ticket_count += 1
        ticket = f"ticket{self.ticket_count}"
        self.tickets.add(ticket)
        return web.json_response({"ticket": ticket, "expiresAt": "x"})

    async def events(self, request: web.Request) -> web.StreamResponse:
        ticket = request.query.get("ticket", "")
        if ticket not in self.tickets:
            return web.json_response({"error": "invalid_ticket"}, status=401)
        self.tickets.discard(ticket)
        if self.sse_status != 200:
            return web.json_response({"error": "nope"}, status=self.sse_status)
        resp = web.StreamResponse(headers={"Content-Type": "text/event-stream"})
        await resp.prepare(request)
        for chunk in self.sse_chunks:
            await resp.write(chunk)
        return resp

    async def stream_url(self, request: web.Request) -> web.Response:
        body = await request.json()
        track = body["trackId"]
        if not self.logged_in:
            return web.json_response({"error": "not logged in"}, status=401)
        path = f"/api/stream/{track}?q=2&exp=1&s=opaque&sig=SIG"
        doc = {
            "url": f"http://127.0.0.1:{request.url.port}{path}",
            "path": path,
            "expiresAt": "2030-01-01T00:00:00Z",
            "trackId": track,
        }
        if not self.legacy_stream_url:
            doc |= {"format": "FLAC", "mime": "audio/flac", "formatSource": "resolved"}
        return web.json_response(doc)

    async def track(self, request: web.Request) -> web.Response:
        if self.busy:
            return web.json_response(
                {"error": "rate_limited"}, status=429, headers={"Retry-After": "7"}
            )
        return web.json_response(
            {
                "id": request.match_info["id"],
                "title": "Song",
                "artist": "Band",
                "album": "LP",
                "coverUrl": "https://cdn.example/c.jpg",
                "durationMs": 1000,
            }
        )

    async def header(self, request: web.Request) -> web.Response:
        return web.json_response(
            {
                "id": request.match_info["id"],
                "kind": request.match_info["kind"],
                "title": "Discovery",
                "artist": "Daft Punk",
                "trackCount": 14,
            }
        )

    async def stream(self, request: web.Request) -> web.Response:
        if request.query.get("sig") != "SIG":
            return web.json_response({"error": "invalid_signature"}, status=401)
        return web.Response(
            headers={
                "Content-Type": self.stream_content_type,
                "X-OpenDeezer-Preview": "1",
            }
        )

    async def search(self, request: web.Request) -> web.Response:
        return web.json_response({"tracks": [{"id": "1"}, "junk"], "albums": None})

    async def album(self, request: web.Request) -> web.Response:
        return web.json_response({"tracks": [{"id": "1"}, {"id": "2"}]})


@pytest.fixture
async def engine(socket_enabled: None) -> AsyncIterator[tuple[FakeEngine, TestServer]]:
    fake = FakeEngine()
    server = TestServer(fake.app, host="127.0.0.1")
    await server.start_server()
    try:
        yield fake, server
    finally:
        await server.close()


@pytest.fixture
async def session(socket_enabled: None) -> AsyncIterator[aiohttp.ClientSession]:
    async with aiohttp.ClientSession() as client_session:
        yield client_session


def _client(
    session: aiohttp.ClientSession, server: TestServer, token: str = GOOD
) -> OpenDeezerClient:
    return OpenDeezerClient(session, "127.0.0.1", server.port, token)


async def test_basic_calls(engine, session) -> None:
    fake, server = engine
    client = _client(session, server)
    assert await client.async_get_version() == "3.9.9"
    assert (await client.async_get_session())["instanceId"] == "abc"

    doc, etag = await client.async_get_state()
    assert doc is not None and doc["state"]["state"] == "playing"
    assert etag == '"v1"'
    # Unchanged: 304, no document, same etag.
    assert await client.async_get_state(etag) == (None, '"v1"')

    state = await client.async_player_command("seek", {"positionMs": 5})
    assert state["volume"] == 0.5
    assert fake.requests[-1] == ("POST", "/api/player/seek", {"positionMs": 5})

    # Non-object items and missing lists are dropped, not passed on.
    assert (await client.async_search("a b"))["tracks"] == [{"id": "1"}, "junk"]
    assert await client.async_album_tracks("7") == [{"id": "1"}, {"id": "2"}]
    assert fake.requests[-2][1] == "/api/search?q=a+b"


async def test_error_mapping(engine, session) -> None:
    fake, server = engine
    with pytest.raises(OpenDeezerAuthError):
        await _client(session, server, "odt_revoked").async_get_state()

    with pytest.raises(OpenDeezerForbiddenError) as forbidden:
        await _client(session, server, STREAM_ONLY).async_get_state()
    assert forbidden.value.code == "forbidden_scope"

    client = _client(session, server)
    fake.logged_in = False
    # A missing Deezer session is not a token problem.
    with pytest.raises(OpenDeezerNotLoggedInError):
        await client.async_player_command("pause")
    fake.logged_in = True
    with pytest.raises(OpenDeezerApiError) as failed:
        await client.async_player_command("boom")
    assert failed.value.status == 500


async def test_unreachable_and_timeout(engine, session, unused_tcp_port) -> None:
    _fake, _server = engine
    dead = OpenDeezerClient(session, "127.0.0.1", unused_tcp_port, GOOD)
    with pytest.raises(OpenDeezerConnectionError) as err:
        await dead.async_get_version()
    # No URL in the message.
    assert "127.0.0.1" not in str(err.value)

    async def slow(request: web.Request) -> web.Response:
        await asyncio.sleep(5)
        return web.json_response({})

    slow_app = web.Application()
    slow_app.router.add_get("/api/version", slow)
    slow_server = TestServer(slow_app, host="127.0.0.1")
    await slow_server.start_server()
    try:
        client = OpenDeezerClient(
            session, "127.0.0.1", slow_server.port, GOOD, request_timeout=0.2
        )
        with pytest.raises(OpenDeezerConnectionError):
            await client.async_get_version()
    finally:
        await slow_server.close()


async def test_stream_url(engine, session, caplog, unused_tcp_port) -> None:
    fake, server = engine
    client = _client(session, server)
    caplog.set_level(logging.DEBUG)

    stream = await client.async_stream_url("42", "flac")
    assert (
        stream.url
        == f"http://127.0.0.1:{server.port}/api/stream/42?q=2&exp=1&s=opaque&sig=SIG"
    )
    # An engine without "mime" in the answer: HEAD on the signed URL.
    assert stream.mime_type == "audio/flac"
    assert stream.preview is True
    assert stream.expires_at is not None and stream.expires_at.year == 2030
    assert ("POST", "/api/stream-url", {"trackId": "42", "q": "flac"}) in fake.requests
    assert fake.requests[-1][0] == "HEAD"

    fake.stream_content_type = "audio/mpeg"
    assert (await client.async_stream_url("42", "flac")).mime_type == "audio/mpeg"

    # A current engine names the type: no second request.
    fake.legacy_stream_url = False
    fake.stream_content_type = "audio/mpeg"
    before = len(fake.requests)
    named = await client.async_stream_url("42", "flac")
    assert (named.mime_type, named.exact) == ("audio/flac", True)
    assert [r[0] for r in fake.requests[before:]] == ["POST"]
    fake.legacy_stream_url = True

    fake.logged_in = False
    with pytest.raises(OpenDeezerNotLoggedInError):
        await client.async_stream_url("42")
    fake.logged_in = True

    # An override replaces the origin and keeps the signed path and query.
    base = f"http://127.0.0.1:{unused_tcp_port}"
    moved = await client.async_stream_url("42", "flac", public_base=base)
    assert moved.url == f"{base}/api/stream/42?q=2&exp=1&s=opaque&sig=SIG"
    # Nothing answers the probe there; the type is then a guess from "q".
    assert moved.mime_type == "audio/flac"

    assert "sig=" not in repr(stream) and "SIG" not in repr(stream)
    # The fake server's own access log is not ours to judge.
    ours = " | ".join(
        record.getMessage()
        for record in caplog.records
        if not record.name.startswith(("aiohttp.access", "asyncio"))
    )
    assert "SIG" not in ours and GOOD not in ours


async def test_metadata_routes(engine, session) -> None:
    fake, server = engine
    client = _client(session, server)
    assert await client.async_track("7") == {
        "id": "7",
        "name": "Song",
        "artistLine": "Band",
        "albumName": "LP",
        "artworkUrl": "https://cdn.example/c.jpg",
        "durationMs": 1000,
    }
    assert (await client.async_header("album", "302127"))["title"] == "Discovery"
    assert fake.requests[-1][1] == "/api/album/302127/header"
    fake.busy = True
    with pytest.raises(OpenDeezerApiError) as err:
        await client.async_track("7")
    assert (err.value.status, err.value.code, err.value.retry_after) == (
        429,
        "rate_limited",
        7.0,
    )


async def test_stream_url_origin_handling() -> None:
    """A relative answer is joined; a loopback origin is useless to a speaker."""
    client = OpenDeezerClient(None, "192.168.1.20", 7655, GOOD)  # type: ignore[arg-type]
    probe = AsyncMock(return_value=("audio/mpeg", False))
    for answer in ("/api/stream/1?sig=S", "http://127.0.0.1:7655/api/stream/1?sig=S"):
        post = AsyncMock(return_value={"url": answer, "expiresAt": 1767225600})
        with (
            patch.object(client, "_post", post),
            patch.object(client, "_probe_stream", probe),
        ):
            stream = await client.async_stream_url("1")
        assert stream.url == "http://192.168.1.20:7655/api/stream/1?sig=S"
    with (
        patch.object(client, "_post", AsyncMock(return_value={"path": "/x"})),
        pytest.raises(OpenDeezerApiError),
    ):
        await client.async_stream_url("1")


def test_parse_expiry() -> None:
    assert StreamUrl("http://x/", "audio/mpeg", None).preview is False
    assert _parse_expiry(1767225600).year == 2026
    assert _parse_expiry(1767225600000).year == 2026
    assert _parse_expiry("2026-12-02T18:00:00Z").hour == 18
    assert _parse_expiry("garbage") is None
    assert _parse_expiry(None) is None


async def test_events_use_one_ticket_per_connection(engine, session) -> None:
    fake, server = engine
    client = _client(session, server)
    fake.sse_chunks = [
        b'event: auth\ndata: {"loggedIn":true}\n\nevent: sta',
        b'te\ndata: {"state":"paused"}\n\n: keepalive\n\n',
    ]
    first = [event async for event in client.async_events()]
    second = [event async for event in client.async_events()]
    assert [e.event for e in first] == ["auth", "state"]
    assert second[1].data == {"state": "paused"}
    assert fake.ticket_count == 2
    urls = [path for method, path, _ in fake.requests if path.startswith("/api/events")]
    assert urls == ["/api/events?ticket=ticket1", "/api/events?ticket=ticket2"]

    fake.sse_status = 501
    with pytest.raises(OpenDeezerApiError) as err:
        _ = [event async for event in client.async_events()]
    assert err.value.status == 501

    with pytest.raises(OpenDeezerAuthError):
        _ = [
            event async for event in _client(session, server, "odt_bad").async_events()
        ]


def test_sse_parser() -> None:
    parser = SseParser()
    assert parser.feed(b'event: state\r\ndata: {"a":') == []
    events = parser.feed(b"1}\r\n\r\n: comment\n\ndata: [1,\ndata: 2]\n\n")
    assert [(e.event, e.data) for e in events] == [
        ("state", {"a": 1}),
        ("message", [1, 2]),
    ]
    # Broken JSON and events without data are skipped.
    assert parser.feed(b"event: state\ndata: {oops\n\nevent: x\n\n") == []
    assert parser.feed('event: q\ndata: "é"\n\n'.encode())[0].data == "é"

    small = SseParser(max_bytes=16)
    with pytest.raises(OpenDeezerApiError):
        small.feed(b"data: " + b"x" * 64)
