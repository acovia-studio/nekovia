# Develop docs

## Layout

```text
nekovia
├── main.go            entry point and command dispatch
├── config.go          config.json: defaults, load, validation, init template
├── protocol.go        Minecraft VarInt, string, packet, and handshake codec
├── proxy.go           listeners, connection dispatch, login forwarding
├── status.go          backend status query, aggregation, status JSON
├── http.go            GET /api/status
├── protocol_test.go   codec tests
├── config_test.go     config, address, and init tests
├── status_test.go     status description and size-limit tests
├── proxy_test.go      fake backend integration tests
├── build.sh           cross-compile the release targets
├── README.md          user documentation
└── DEVELOP.md         this document
```

Build and test from the repository root:

```bash
go build .
go test ./...
```

If the global Go build cache is not writable, point `GOCACHE` at a directory in the workspace:

```bash
GOCACHE=$PWD/.gocache go test ./...
```

## Commands

`main` passes `os.Args[1:]` to `command`:

- no arguments: `run`, which loads `config.json` and starts the proxy
- `init`: `writeDefaultConfig`, which creates `config.json` and exits
- anything else: an error with usage text

`init` uses `os.O_CREATE|os.O_EXCL`, so an existing config is never overwritten. The generated file is JSON with two-space indentation, a trailing newline, and mode `0600`.

## Connection flow

```text
client TCP connection
        │
        ├── read packet frame
        ├── parse handshake
        │
        ├── next state 1 (status)
        │     read status request
        │     query every backend in parallel
        │     aggregate version/players/description/favicon
        │     write status response
        │     answer ping packets with pong
        │
        └── next state 2 or 3 (login or transfer handshake)
              dial servers[login]
              on failure: send a login disconnect with messages.login_unreachable
              replay the original handshake
              copy both directions until either side closes
```

The handshake packet is re-framed byte for byte and sent to the login server. Everything after it is copied raw; Nekovia does not parse login, play, compression, or encryption packets.

When a status request arrives, the client's protocol version is used in every backend handshake and echoed in the aggregated `version.protocol`, which is why clients of any version see a compatible server.

## Status aggregation

`queryStatuses` starts one goroutine per configured server (sorted by name for a stable player sample) with a five-second deadline. Each query performs a fresh status handshake and reads one status response. A failed query is marked offline and contributes zero to the totals.

The login server's query also sends a status ping after the status response and measures the round trip. `handleStatus` reads that value from `backendStatus.Latency` and sleeps for the same duration before sending the client's pong. The displayed latency therefore includes the Nekovia-to-login-server link. The client-to-Nekovia leg is unavoidable because the client measures the full round trip to the proxy. HTTP status queries skip this measurement.

`queryStatus` reduces each backend version name to its version identifier with `versionNumber`, so `Paper 1.21.4` becomes `1.21.4` and `git-Paper-196 (MC: 1.21.4)` becomes `1.21.4`.

`buildStatus` sums `players.online` and `players.max` over reachable servers and concatenates `players.sample`. The version string becomes:

```text
Nekovia <login server version number>
```

The description and favicon come from the login server when it is online. If the login server is offline, the description is `messages.status_unavailable` and no favicon is returned. If the login server is online but has no description, the description is `Nekovia`.

`marshalStatusResponse` keeps the final JSON inside the protocol's string limit: it drops the favicon first, then binary-searches the number of sample players that still fit. The online count is never changed.

The HTTP endpoint uses the same `queryStatuses` function with protocol `0` and returns per-server data plus the same aggregate totals. Offline servers include an `error` field with `messages.status_unavailable`.

## Configuration and messages

`Config` is loaded with `encoding/json` and normalized before validation. `normalize` fills the listen address, the HTTP port (when enabled), and the two default messages. `validate` checks the proxy port, the server map, the login server, every backend address, and the HTTP port.

`defaultConfig` builds the template used by `init`. It points the single `login` backend at `127.0.0.1:25565`, uses port `30500`, and includes the default messages so they are visible and editable.

`messages.login_unreachable` is sent as a login disconnect (packet `0x00` with a JSON text component) when the proxy cannot connect to the login server or cannot write the handshake. The proxy reads the client's Login Start first so closing the connection does not discard the disconnect packet. This is only possible before raw forwarding starts; once the backend has responded, the proxy cannot safely inject a packet.

## Address parsing

`parseTarget` accepts `host`, `host:port`, `[IPv6]:port`, and bare IPv6. A missing port marks the target for SRV resolution.

`resolveTarget` looks up `_minecraft._tcp.<host>` with a three-second timeout. It picks the lowest-priority record and, for equal priorities, the highest weight. The record's target and port are used for the TCP dial; the handshake keeps the original host name and uses the SRV port. Explicit ports and IP literals skip the lookup. A missing record, a zero port, or a lookup error falls back to port `25565`.

`newProxy` parses and resolves every server once in sorted order and selects the login target from that list. A forwarded login handshake still keeps the host the client originally requested.

## Design notes

- There is one entry point: every login goes to `login`. Virtual-host routing is intentionally not implemented.
- Transfer packets are not intercepted. The backend sends the transfer target to the client, and the client connects to it directly.
- No external dependencies; the Minecraft codec is small and local.
- Tests start real TCP listeners for fake status and login backends, so the handshake, aggregation, latency-delayed pong, login failure, and raw forwarding paths are exercised end to end.
- SRV tests stub `lookupSRV` to cover record selection, fallback, and the explicit-port/IP bypass.
