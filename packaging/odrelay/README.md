# odrelay: the Connect relay

Lets paired OpenDeezer devices reach each other when they are on different
networks (the phone on mobile data, the PC at home). The relay forwards opaque
frames sealed end to end with the group's keys. It cannot read them, forge
them or let anybody into a group. It keeps no state and holds no secret.
Protocol: `internal/relay/proto.go`. Client: `internal/connect/relay_transport.go`.

## Deploy (Raspberry Pi behind a Cloudflare Tunnel)

1. Add the `odrelay` service from `compose.snippet.yml` to the Pi's compose file.
   It uses host networking and listens on `127.0.0.1:8790` only.
2. Add the rule from `cloudflared-ingress.snippet.yml` to the cloudflared
   `config.yml`, above the catch-all `http_status:404`, then
   `docker restart server-cloudflared-1`.
3. Point the hostname at the tunnel, once:
   `cloudflared tunnel route dns home connect.z4yross.com`
   (or add the CNAME `connect` -> `<tunnel-id>.cfargotunnel.com` in the dashboard).
4. From the repository root: `PI=user@pi PI_DIR=server ./packaging/odrelay/deploy.sh`.
   `PI_DIR` is relative to the Pi user's home, or absolute. The Pi's Docker must
   use BuildKit (the default since Docker 23).
5. Check: `curl -fsS https://connect.z4yross.com/healthz` prints `ok`.
6. In each app: Settings > Your devices > "Relay for other networks" =
   `connect.z4yross.com`. The status line under it says "Connected".
7. Lock the relay to your group: read `relayRoomKey` from `GET /api/connect` on
   the desktop app, put it in `ODRELAY_ROOMS`, and run `docker compose up -d odrelay`.
   With `ODRELAY_ROOMS` empty, any group can use the relay; it logs a warning
   at start-up. The key is public, not a secret. It changes when the group
   changes (Reset pairing, or a device joining another group), and until it
   is updated the app shows "The relay does not admit this group of devices
   yet".

With Docker buildx on the build machine, the Pi can skip the Go side entirely:
`docker buildx build --platform linux/arm64 -f packaging/odrelay/Dockerfile -t odrelay:latest --output type=docker,dest=odrelay.tar .`,
then `scp odrelay.tar` and `docker load -i odrelay.tar` on the Pi.

## Footprint and limits

Idle RSS measured at about 18 MB: about 11 MB anonymous memory plus about 7 MB of
the binary's file pages. Frames are at most 128 KiB; a device cuts a larger
Connect frame (up to 4 MiB) into pieces. Frames being read are capped at 8 MiB
and frames queued at 16 MiB, so the worst case is about 36 MiB.
`GOMEMLIMIT=40MiB`, `mem_limit: 64m` and `cpus: "0.5"` cap it.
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
