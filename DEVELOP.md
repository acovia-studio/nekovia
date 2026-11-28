# Develop docs

## Layout

```text
nekovia
├── main.go            entry point and command dispatch
├── config.go          config.json: defaults, load, validation, init template
├── protocol.go        Minecraft VarInt, string, packet, and handshake codec
├── proxy.go           listeners, routing, connection dispatch, login forwarding
├── status.go          backend status query, status JSON, HTTP aggregation
├── http.go            GET /api/status
├── protocol_test.go   codec tests
├── config_test.go     config, address, and init tests
├── status_test.go     status description, routing, and size-limit tests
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
        │     select target by handshake hostname, falling back to login
        │     query the selected backend
        │     write its version/players/description/favicon
        │     answer ping packets with pong
        │
        └── next state 2 or 3 (login or transfer handshake)
              select target by handshake hostname, falling back to login
              dial the selected target
              on failure: send a login disconnect with messages.login_unreachable
              replay the original handshake
              copy both directions until either side closes
```

The handshake packet is re-framed byte for byte and sent to the selected backend. Everything after it is copied raw; Nekovia does not parse login, play, compression, or encryption packets.

When a status request arrives, the client's protocol version is used in the selected backend handshake and echoed in `version.protocol`, which is why clients of any version see a compatible server.

## Status queries

`queryStatus` queries one backend with a fresh status handshake and returns its status. `queryStatus` reduces the backend version name to its version identifier with `versionNumber`, so `Paper 1.21.4` becomes `1.21.4` and `git-Paper-196 (MC: 1.21.4)` becomes `1.21.4`.

For Minecraft status, `handleStatus` routes the handshake hostname with `route` and queries only the selected target. `buildStatus` receives a one-entry map and the selected target name as its primary server, so version, description, favicon, max players, online count, and sample all come from that target. Players are sorted by name and ID.

`marshalStatusResponse` keeps the final JSON inside the protocol's string limit: it drops the favicon first, then binary-searches the number of sample players that still fit. The online count is never changed.

The HTTP endpoint has no handshake hostname and remains global. `queryStatuses` queries every configured server in parallel; `buildAPIStatus` aggregates online counts and player samples, takes max from the login server, and sorts the aggregate player list. Offline servers include an `error` field with `messages.status_unavailable`.

## Configuration and messages

`Config` is loaded with `encoding/json` and normalized before validation. `normalize` fills the listen address, the HTTP port (when enabled), and the two default messages. `validate` checks the proxy port, the server map, the login server, every backend address, the HTTP port, and every domain mapping.

`defaultConfig` builds the template used by `init`. It points the single `login` backend at `127.0.0.1:25565`, uses port `30500`, and includes the default messages so they are visible and editable.

`messages.login_unreachable` is sent as a login disconnect (packet `0x00` with a JSON text component) when the proxy cannot connect to the selected backend or cannot write the handshake. The proxy reads the client's Login Start first so closing the connection does not discard the disconnect packet. This is only possible before raw forwarding starts; once the backend has responded, the proxy cannot safely inject a packet.

## Address parsing

`parseTarget` accepts `host`, `host:port`, `[IPv6]:port`, and bare IPv6. A missing port means `25565`, matching Velocity's `AddressUtil`. Backend addresses are not resolved through SRV records.

`newProxy` parses every server once, selects the login target, and builds the normalized domain routing map. A forwarded login handshake still keeps the host the client originally requested.

## Domain routing

`domains` maps a requested hostname to a server name. `normalizeDomain` lowercases the name, strips a trailing dot, a port, and any data after a NUL byte (used by some modded handshakes). `route` returns the mapped target or `login` when nothing matches.

Validation rejects an empty domain, a duplicate domain after normalization, and a domain pointing to a server that is not in `servers`. Domain routing applies to login, transfer, and Minecraft status handshakes. The HTTP status endpoint remains global.

## Design notes

- Every Minecraft connection goes to the server selected by `domains`, or to `login` when no domain matches.
- Transfer packets are not intercepted. The backend sends the transfer target to the client, and the client connects to it directly.
- No external dependencies; the Minecraft codec is small and local.
- Tests start real TCP listeners for fake status and login backends, so the handshake, aggregation, status ping/pong, login failure, and raw forwarding paths are exercised end to end.
