# Develop docs

## Layout

```text
nekovia
├── main.go            entry point: load config.json, start the proxy
├── config.go          config.json: defaults, load, validation
├── protocol.go        Minecraft VarInt, string, packet and handshake codec
├── proxy.go           listeners, per-connection dispatch, login forwarding
├── status.go          backend status query, aggregation, status JSON
├── http.go            GET /api/status
├── protocol_test.go   codec tests
├── config_test.go     config and address tests
├── status_test.go     status size-limit test
├── proxy_test.go      fake backend integration tests
├── build.sh           cross-compile the release targets
├── config.example.json
├── README.md          user documentation
└── DEVELOP.md         this document
```

Build and test from the repository root:

```bash
go build .
go test ./...
```

If the global Go build cache is not writable, point `GOCACHE` at a directory in
the workspace:

```bash
GOCACHE=$PWD/.gocache go test ./...
```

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
              replay the original handshake
              copy both directions until either side closes
```

The handshake packet is re-framed byte for byte and sent to the login server.
Everything after it is copied raw; Nekovia does not parse login, play, compression
or encryption packets.

When a status request arrives the client's protocol version is used in every
backend handshake and also echoed in the aggregated `version.protocol`, which is
why clients of any version see a compatible server.

## Status aggregation

`queryStatuses` starts one goroutine per configured server (sorted by name for a
stable player sample) with a five-second deadline. Each query performs a fresh
status handshake and reads one status response. A failed query is simply marked
offline; it contributes zero to the totals.

`buildStatus` sums `players.online` and `players.max` over reachable servers,
concatenates `players.sample`, and takes the version name, description and
favicon from the login server. The version string becomes:

```text
Nekovia <login server version name>
```

`marshalStatusResponse` keeps the final JSON inside the protocol's string limit:
it drops the favicon first, then binary-searches the number of sample players
that still fit. The online count is never changed.

The HTTP endpoint uses the same `queryStatuses` function with protocol `0` and
returns per-server data plus the same aggregate totals.

## Address parsing

`parseTarget` accepts `host`, `host:port`, `[IPv6]:port` and bare IPv6. A missing
port means `25565`. The handshake sent to a backend uses the configured host and
port, while a forwarded login handshake keeps the host the client originally
requested.

## Design notes

- There is one entry point: every login goes to `login`. Virtual-host routing is
  intentionally not implemented.
- Transfer packets are not intercepted. The backend sends the transfer target to
  the client, and the client connects to it directly.
- No external dependencies; the Minecraft codec is small and local.
- Tests start real TCP listeners for fake status and login backends, so the
  handshake, aggregation, pong and raw forwarding paths are exercised end to end.
