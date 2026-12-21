# Develop docs

## Layout

```text
nekovia
├── main.go            entry point and command dispatch
├── log.go             console and daily log file setup
├── config.go          config.json: defaults, load, validation, init template
├── target.go          backend address parsing and normalization
├── protocol.go        Minecraft VarInt, string, packet, and handshake codec
├── proxy.go           proxy lifecycle: listeners, port routing, dispatch
├── session.go         one client connection: status and login handling
├── status.go          backend status query, aggregation, and status JSON
├── http.go            GET /api/status
├── protocol_test.go   codec tests
├── log_test.go        log file naming tests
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
listener on port N
        │
        ├── read packet frame
        ├── parse handshake
        │
        ├── next state 1 (status)
        │     read status request
        │     query every configured backend in parallel
        │     write status response
        │     answer ping packets with pong
        │
        └── next state 2 or 3 (login or transfer handshake)
              read Login Start and keep the raw frame
              log the connection with the player name
              dial the backend mapped to port N
              on failure: send a login disconnect with messages.login_unreachable
              replay the original handshake and Login Start frames
              copy both directions until either side closes
```

Every public port has one fixed backend. `newProxy` parses each backend once with `parseTarget`; `run` maps every `config.Listen` entry to its target and binds one listener per entry with `listenServers`, then starts `serveListener(listener, target)`. A connection never switches backend after accept.

`serveConnection` wraps the accepted socket in a `session`, which owns the connection, buffered reader, mapped target, parsed handshake, raw handshake frame, player name, and raw Login Start frame. `session` methods keep the status and login flows linear; `Proxy.run` owns listeners, the HTTP server, and shutdown.

The original handshake frame and Login Start frame are kept and replayed to the selected backend without rebuilding them. `parseLoginStart` reads the packet ID and the player name string (up to 16 characters) so the connection log includes the attempted player name. Everything after Login Start is copied raw; Nekovia does not parse play, compression, or encryption packets.

After a successful handshake parse, a status connection is logged as `remote -> server (local): status::protocol host`. Status logging is deferred until the status and ping exchange finishes, so log I/O does not delay the response. Login connections are logged after Login Start is parsed as `remote -> server (local): login::protocol player => host`; after the backend handshake is written, the log write runs in the forwarding goroutine so it does not delay backend responses. Packet traffic is not logged.

## Status behavior

`queryStatus` performs one status handshake against one target with a two-second deadline. `parseTarget` prebuilds the complete status request frames once with the fixed `backendStatusProtocol` number, so a query only writes those bytes and reads the response. It reduces the backend version name to its version identifier with `versionNumber`, so `Paper 1.21.4` becomes `1.21.4` and `git-Paper-196 (MC: 1.21.4)` becomes `1.21.4`.

`statusCache` stores complete response payloads rather than backend status results: Minecraft status response packets keyed by the listener's mapped server and client protocol, and the `/api/status` JSON body. Entries expire after `statusCacheTTL` (one second), and the map is limited to `maxCachedStatusPackets` entries; expired entries are removed when their key is reclaimed or before storing a new entry when the map is full.

`fetchStatuses` queries every configured backend in parallel. `statusCache.fetch` merges concurrent misses across all keys into one in-flight backend query and does not retain the fetched statuses after the waiters return; a waiting request whose context is canceled gets all-offline statuses immediately. `statusCache.claim` and `statusCache.finish` merge concurrent builds for the same response key, so matching waiters receive the built bytes directly. `statusResponse` builds and caches final response bytes only when the request context is still active.

For a Minecraft status request, `handleStatus` calls `statusResponse`: a cache hit writes the stored packet directly; a miss uses the coalesced backend fetch and per-key build, `aggregateStatus` sums online counts and max players, merges samples over reachable backends, optionally prefixes player names with `<server>::` when `ping_player_suffix` is true, and sorts players by displayed name and ID. `buildStatus` uses the selected backend for version, description, favicon, and max players, but takes the online count and sample from the summary. The final packet is framed and cached for one second.

The HTTP endpoint has no listener port context and remains global. `statusResponse` reuses the cached JSON body on a hit; on a miss it uses the same coalesced backend fetch and per-key build. `buildAPIStatus` uses the shared summary with raw player names for totals and the aggregate player list, plus the per-server state. Offline servers include an `error` field with `messages.status_unavailable`.

`marshalStatusResponse` keeps the final JSON inside the protocol's string limit: it drops the favicon first, then binary-searches the number of sample players that still fit. The online count is never changed.

## Configuration

`Config` is loaded with `encoding/json` and normalized before validation. `normalize` fills the listen address, the HTTP port (when enabled), and the two default messages. `validate` checks the server and listen maps, every public port range, and the HTTP port range. Port availability and conflicts between listeners are detected when the listeners are bound. `newProxy` parses every backend address once with `parseTarget`.

`listen` is a `map[string]int` from server name to public port. It must contain at least one entry, every key must be in `servers`, and every port must be valid. Every server does not need a `listen` entry; a server without one is only visible through `/api/status`.

`ping_player_suffix` controls whether Minecraft status samples prefix player names with `<server>::`. It defaults to false, and the HTTP API never applies it.

`defaultConfig` builds the template used by `init`. It defines one server named `login` at `127.0.0.1:25565`, exposes it on port `30500`, and includes the default messages so they are visible and editable.

`messages.login_unreachable` is sent as a login disconnect (packet `0x00` with a JSON text component) when the selected backend cannot be reached or the handshake or Login Start cannot be written. The proxy reads the client's Login Start before dialing, so the disconnect packet is not discarded on close. This is only possible before raw forwarding starts; once the backend has responded, the proxy cannot safely inject a packet.

## Address parsing

`parseTarget` accepts `host`, `host:port`, `[IPv6]:port`, and bare IPv6. A missing port means `25565`, matching Velocity's `AddressUtil`. Backend addresses are not resolved through SRV records.

A forwarded login handshake still keeps the host the client originally requested.

The handshake parser accepts a host string of up to 1024 characters, covering Minecraft 26.4, and preserves its raw value. Login forwarding replays the original handshake byte for byte.

## Design notes

- There is one backend per public port. Virtual-host routing is intentionally not implemented.
- All status and game traffic on a mapped port goes through Nekovia. Backends can be private.
- Transfer packets are not intercepted. The backend sends the transfer target to the client, and the client connects to the Nekovia host and target port.
- Source IP is not preserved; backends see Nekovia's address.
- No external dependencies; the Minecraft codec is small and local.
- Tests start real TCP listeners for fake status and login backends, so the handshake, aggregated status with per-listener metadata, HTTP aggregation, status ping/pong, login failure, and raw forwarding paths are exercised end to end.
