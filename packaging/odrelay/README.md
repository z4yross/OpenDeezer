# odrelay: the Connect relay

Lets paired OpenDeezer devices reach each other when they are on different
networks (the phone on mobile data, the PC at home). The relay forwards opaque
frames sealed end to end with the group's keys. It cannot read them, forge
them or let anybody into a group. It keeps no state and holds no secret.
Protocol: `internal/relay/proto.go`. Client: `internal/connect/relay_transport.go`.

## Deploy

odrelay speaks plain HTTP and WebSockets on loopback (`127.0.0.1:8790` by
default). Put it behind anything that terminates TLS and serves it as
`wss://<host>/v1`: a reverse proxy (Caddy, nginx, Traefik) or a tunnel such as
Cloudflare Tunnel. WebSockets must be proxied as-is, and idle sockets must stay
open longer than the relay's 25 s pings.

1. Build the image from the repository root:
   `docker buildx build -f packaging/odrelay/Dockerfile -t odrelay:latest .`
   (add `--platform linux/arm64` for an ARM host such as a Raspberry Pi; the
   build stage cross-compiles, so no emulation is needed).
   Or build the binary alone: `CGO_ENABLED=0 go build -trimpath -o odrelay ./cmd/odrelay`.
2. Run it with host networking and `-listen 127.0.0.1:8790`, or on a private
   container network with `-listen 0.0.0.0:8790` and no published port, and
   point the proxy at it.
3. Set `ODRELAY_HOST` to the public host name the devices dial, for example
   `relay.example.com`. Answers to the challenge are bound to it.
4. Check: `curl -fsS https://relay.example.com/healthz` prints `ok`. Inside the
   container, `/odrelay -healthcheck http://127.0.0.1:8790/healthz` does the
   same for a health check.
5. In each app: Settings > Your devices > "Relay for other networks" =
   `relay.example.com`. The status line under it says "Connected".
6. Lock the relay to your group: read `relayRoomKey` from `GET /api/connect` on
   the desktop app, put it in `ODRELAY_ROOMS`, and restart the relay.
   With `ODRELAY_ROOMS` empty, any group can use the relay; it logs a warning
   at start-up. The key is public, not a secret. It changes when the group
   changes (Reset pairing, or a device joining another group), and until it
   is updated the app shows "The relay does not admit this group of devices
   yet".

`ODRELAY_TRUST_PROXY` (default on) takes the client address from
`CF-Connecting-IP`, and only on loopback connections. Turn it off when the
proxy in front does not set that header.

## Footprint and limits

Idle RSS measured at about 18 MB: about 11 MB anonymous memory plus about 7 MB of
the binary's file pages. Frames are at most 128 KiB; a device cuts a larger
Connect frame (up to 4 MiB) into pieces. Frames being read are capped at 8 MiB
and frames queued at 16 MiB, so the worst case is about 36 MiB.
Running it with `GOMEMLIMIT=40MiB`, a 64 MiB container memory limit and half a
CPU keeps it within that.
The defaults (flags, or the `ODRELAY_*` variables):

| Limit | Default |
|---|---|
| connections at once | 256 |
| devices per group | 8 |
| connections per client IP (CF-Connecting-IP from loopback only; IPv6 counted per /64) | 16, of which 4 may be authenticating |
| message size | 128 KiB + 256 B |
| per connection | 60 messages/s (burst 240; pings and empty messages count), 1 MiB/s (burst 8 MiB) |
| bytes being read, all connections | 8 MiB |
| bytes queued, all connections (a broadcast counted once) | 16 MiB |
| bytes queued for one connection | 4 MiB, 64 messages |
| time to read one message once started | 20 s |
| time to authenticate | 10 s |
| keepalive | ping every 25 s; dropped after 75 s of silence |

Answers to the challenge are bound to the relay's name (`ODRELAY_HOST`), so an
answer made for one relay is refused by another. Over-limit frames are dropped. Connect tolerates that: state is resent, and
requests time out and are retried.

Logs: start-up, one line an hour with counts, and with `-v` room joins and
leaves. A room appears only as a 4-byte hash.
