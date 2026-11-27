package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func discardLogger() *log.Logger {
	return log.New(io.Discard, "", 0)
}

func startTestProxy(t *testing.T, config Config) (*Proxy, string) {
	t.Helper()

	proxy, err := newProxy(config)
	if err != nil {
		t.Fatal(err)
	}

	proxy.logger = discardLogger()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		defer close(done)
		_ = proxy.Serve(listener)
	}()

	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})

	return proxy, listener.Addr().String()
}

func closedAddress(t *testing.T) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	address := listener.Addr().String()
	_ = listener.Close()

	return address
}

type fakeStatusBackend struct {
	listener    net.Listener
	version     string
	protocol    int
	online      int
	maximum     int
	sample      []Player
	description any
	favicon     string
	pingDelay   time.Duration
	handshakes  chan Handshake
}

func newFakeStatusBackend(t *testing.T, version string, protocol, online, maximum int, sample []Player, description any, favicon string) *fakeStatusBackend {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	backend := &fakeStatusBackend{
		listener:    listener,
		version:     version,
		protocol:    protocol,
		online:      online,
		maximum:     maximum,
		sample:      sample,
		description: description,
		favicon:     favicon,
		handshakes:  make(chan Handshake, 8),
	}

	go backend.serve()

	t.Cleanup(func() {
		_ = listener.Close()
	})

	return backend
}

func (backend *fakeStatusBackend) serve() {
	for {
		connection, err := backend.listener.Accept()
		if err != nil {
			return
		}

		go backend.handle(connection)
	}
}

func (backend *fakeStatusBackend) handle(connection net.Conn) {
	defer connection.Close()

	reader := bufio.NewReader(connection)

	payload, err := readPacket(reader)
	if err != nil {
		return
	}

	handshake, err := parseHandshake(payload)
	if err != nil {
		return
	}

	select {
	case backend.handshakes <- handshake:
	default:
	}

	if _, err := readPacket(reader); err != nil {
		return
	}

	description := backend.description
	if description == nil {
		description = map[string]any{"text": "test"}
	}

	status := map[string]any{
		"version": map[string]any{
			"name":     backend.version,
			"protocol": backend.protocol,
		},
		"players": map[string]any{
			"max":    backend.maximum,
			"online": backend.online,
			"sample": backend.sample,
		},
		"description": description,
	}

	if backend.favicon != "" {
		status["favicon"] = backend.favicon
	}

	data, err := json.Marshal(status)
	if err != nil {
		return
	}

	var response bytes.Buffer
	_ = writeVarInt(&response, 0)

	if err := writeString(&response, string(data), maxStringSize); err != nil {
		return
	}

	_ = writePacket(connection, response.Bytes())

	packet, err := readPacket(reader)
	if err != nil {
		return
	}

	packetReader := bytes.NewReader(packet)

	packetID, err := readVarInt(packetReader)
	if err != nil || packetID != 1 {
		return
	}

	var value int64
	if err := binary.Read(packetReader, binary.BigEndian, &value); err != nil {
		return
	}

	if backend.pingDelay > 0 {
		time.Sleep(backend.pingDelay)
	}

	var pong bytes.Buffer
	_ = writeVarInt(&pong, 1)
	_ = binary.Write(&pong, binary.BigEndian, value)
	_ = writePacket(connection, pong.Bytes())
}

func (backend *fakeStatusBackend) address() string {
	return backend.listener.Addr().String()
}

func readStatusResponse(t *testing.T, connection net.Conn) statusResponse {
	t.Helper()

	packet, err := readPacket(connection)
	if err != nil {
		t.Fatal(err)
	}

	reader := bytes.NewReader(packet)

	packetID, err := readVarInt(reader)
	if err != nil {
		t.Fatal(err)
	}

	if packetID != 0 {
		t.Fatalf("packet id %d", packetID)
	}

	value, err := readString(reader, maxStringSize)
	if err != nil {
		t.Fatal(err)
	}

	var response statusResponse
	if err := json.Unmarshal([]byte(value), &response); err != nil {
		t.Fatal(err)
	}

	return response
}

func TestStatusAggregation(t *testing.T) {
	lobby := newFakeStatusBackend(t, "Paper 1.21.4", 769, 3, 20,
		[]Player{{Name: "Alice", ID: "a"}}, map[string]any{"text": "Lobby"},
		"data:image/png;base64,AAAA")
	game := newFakeStatusBackend(t, "Spigot 1.20.1", 763, 2, 10,
		[]Player{{Name: "Bob", ID: "b"}}, map[string]any{"text": "Game"}, "")

	lobby.pingDelay = 50 * time.Millisecond

	_, address := startTestProxy(t, Config{
		Address: "127.0.0.1",
		Port:    30500,
		Login:   "lobby",
		Servers: map[string]string{
			"lobby":   lobby.address(),
			"game":    game.address(),
			"offline": closedAddress(t),
		},
	})

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, makeHandshakePayload(999, "localhost", 31337, 1)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, []byte{0}); err != nil {
		t.Fatal(err)
	}

	response := readStatusResponse(t, connection)

	if response.Version.Name != "Nekovia 1.21.4" {
		t.Fatalf("version name %q", response.Version.Name)
	}

	if response.Version.Protocol != 999 {
		t.Fatalf("version protocol %d", response.Version.Protocol)
	}

	if response.Players.Online != 5 {
		t.Fatalf("online %d", response.Players.Online)
	}

	if response.Players.Max != 30 {
		t.Fatalf("max %d", response.Players.Max)
	}

	if len(response.Players.Sample) != 2 {
		t.Fatalf("sample %+v", response.Players.Sample)
	}

	names := map[string]bool{}
	for _, player := range response.Players.Sample {
		names[player.Name] = true
	}

	if !names["Alice"] || !names["Bob"] {
		t.Fatalf("sample %+v", response.Players.Sample)
	}

	if string(response.Description) != `{"text":"Lobby"}` {
		t.Fatalf("description %s", response.Description)
	}

	if response.Favicon != "data:image/png;base64,AAAA" {
		t.Fatalf("favicon %q", response.Favicon)
	}

	select {
	case handshake := <-lobby.handshakes:
		if handshake.Protocol != 999 {
			t.Fatalf("backend handshake protocol %d", handshake.Protocol)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the lobby server did not receive a status request")
	}

	// The pong must be delayed by the login server's measured ping RTT.
	var ping bytes.Buffer
	_ = writeVarInt(&ping, 1)
	_ = binary.Write(&ping, binary.BigEndian, int64(42))

	started := time.Now()

	if err := writePacket(connection, ping.Bytes()); err != nil {
		t.Fatal(err)
	}

	pong, err := readPacket(connection)
	if err != nil {
		t.Fatal(err)
	}

	pongReader := bytes.NewReader(pong)

	packetID, err := readVarInt(pongReader)
	if err != nil {
		t.Fatal(err)
	}

	if packetID != 1 {
		t.Fatalf("pong packet id %d", packetID)
	}

	var value int64
	if err := binary.Read(pongReader, binary.BigEndian, &value); err != nil {
		t.Fatal(err)
	}

	if value != 42 {
		t.Fatalf("pong value %d", value)
	}

	if elapsed := time.Since(started); elapsed < lobby.pingDelay {
		t.Fatalf("ping returned in %v, want at least %v", elapsed, lobby.pingDelay)
	}
}

func TestBuildStatusWithLoginOffline(t *testing.T) {
	proxy := &Proxy{
		login: target{name: "lobby"},
		config: Config{
			Messages: Messages{StatusUnavailable: "status down"},
		},
	}

	servers := []backendStatus{
		{Name: "lobby"},
		{
			Name:   "game",
			Online: true,
			statusResponse: statusResponse{
				Version: statusVersion{Name: "1.20.4"},
				Players: statusPlayers{
					Online: 7,
					Max:    30,
					Sample: []Player{{Name: "Bob"}},
				},
			},
		},
	}

	status := proxy.buildStatus(servers, 47)

	if status.Version.Name != "Nekovia" {
		t.Fatalf("version name %q", status.Version.Name)
	}

	if status.Version.Protocol != 47 {
		t.Fatalf("version protocol %d", status.Version.Protocol)
	}

	if status.Players.Online != 7 || status.Players.Max != 30 {
		t.Fatalf("players %+v", status.Players)
	}

	if len(status.Players.Sample) != 1 || status.Players.Sample[0].Name != "Bob" {
		t.Fatalf("sample %+v", status.Players.Sample)
	}

	if string(status.Description) != `{"text":"status down"}` {
		t.Fatalf("description %s", status.Description)
	}
}

type fakeLoginBackend struct {
	listener   net.Listener
	handshakes chan Handshake
}

func newFakeLoginBackend(t *testing.T) *fakeLoginBackend {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	backend := &fakeLoginBackend{
		listener:   listener,
		handshakes: make(chan Handshake, 4),
	}

	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}

			go backend.handle(connection)
		}
	}()

	t.Cleanup(func() {
		_ = listener.Close()
	})

	return backend
}

func (backend *fakeLoginBackend) handle(connection net.Conn) {
	defer connection.Close()

	reader := bufio.NewReader(connection)

	payload, err := readPacket(reader)
	if err != nil {
		return
	}

	handshake, err := parseHandshake(payload)
	if err != nil {
		return
	}

	select {
	case backend.handshakes <- handshake:
	default:
	}

	if _, err := connection.Write([]byte("world")); err != nil {
		return
	}

	_, _ = io.Copy(connection, reader)
}

func (backend *fakeLoginBackend) address() string {
	return backend.listener.Addr().String()
}

func TestLoginForwarding(t *testing.T) {
	backend := newFakeLoginBackend(t)

	_, address := startTestProxy(t, Config{
		Address: "127.0.0.1",
		Port:    30500,
		Login:   "lobby",
		Servers: map[string]string{"lobby": backend.address()},
	})

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	payload := makeHandshakePayload(769, "localhost", 25565, 2)

	var frame bytes.Buffer
	_ = writeVarInt(&frame, int32(len(payload)))
	frame.Write(payload)
	frame.WriteString("hello")

	if _, err := connection.Write(frame.Bytes()); err != nil {
		t.Fatal(err)
	}

	select {
	case handshake := <-backend.handshakes:
		if handshake.NextState != 2 {
			t.Fatalf("next state %d", handshake.NextState)
		}

		if handshake.Address != "localhost" {
			t.Fatalf("address %q", handshake.Address)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the login server did not receive the handshake")
	}

	buffer := make([]byte, 10)
	if _, err := io.ReadFull(connection, buffer); err != nil {
		t.Fatal(err)
	}

	if string(buffer) != "worldhello" {
		t.Fatalf("got %q", buffer)
	}

	if _, err := connection.Write([]byte("again")); err != nil {
		t.Fatal(err)
	}

	buffer = make([]byte, 5)
	if _, err := io.ReadFull(connection, buffer); err != nil {
		t.Fatal(err)
	}

	if string(buffer) != "again" {
		t.Fatalf("got %q", buffer)
	}
}

func TestHTTPStatus(t *testing.T) {
	lobby := newFakeStatusBackend(t, "Paper 1.21.4", 769, 3, 20,
		[]Player{{Name: "Alice", ID: "a"}}, map[string]any{"text": "Lobby"}, "")
	game := newFakeStatusBackend(t, "Spigot 1.20.1", 763, 2, 10,
		[]Player{{Name: "Bob", ID: "b"}}, map[string]any{"text": "Game"}, "")

	proxy, err := newProxy(Config{
		Address: "127.0.0.1",
		Port:    30500,
		Login:   "lobby",
		Servers: map[string]string{
			"lobby":   lobby.address(),
			"game":    game.address(),
			"offline": closedAddress(t),
		},
		Messages: Messages{StatusUnavailable: "status down"},
	})
	if err != nil {
		t.Fatal(err)
	}

	proxy.logger = discardLogger()

	server := httptest.NewServer(proxy.httpHandler())
	defer server.Close()

	response, err := http.Get(server.URL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		t.Fatalf("status %d", response.StatusCode)
	}

	if response.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("content type %q", response.Header.Get("Content-Type"))
	}

	var status apiStatusResponse
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}

	if status.Online != 5 || status.Max != 30 {
		t.Fatalf("totals %+v", status)
	}

	if len(status.Players) != 2 {
		t.Fatalf("players %+v", status.Players)
	}

	if !status.Servers["lobby"].Online || status.Servers["lobby"].Version != "1.21.4" {
		t.Fatalf("lobby %+v", status.Servers["lobby"])
	}

	if status.Servers["game"].Version != "1.20.1" {
		t.Fatalf("game %+v", status.Servers["game"])
	}

	if status.Servers["offline"].Online {
		t.Fatal("offline server is reported online")
	}

	if status.Servers["offline"].Players == nil {
		t.Fatal("offline players must be an empty array")
	}

	if status.Servers["offline"].Error != "status down" {
		t.Fatalf("offline error %q", status.Servers["offline"].Error)
	}

	missing, err := http.Get(server.URL + "/api/unknown")
	if err != nil {
		t.Fatal(err)
	}
	defer missing.Body.Close()

	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown status %d", missing.StatusCode)
	}

	invalid, err := http.Post(server.URL+"/api/status", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer invalid.Body.Close()

	if invalid.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("post status %d", invalid.StatusCode)
	}
}

func TestLoginUnreachableSendsConfiguredMessage(t *testing.T) {
	_, address := startTestProxy(t, Config{
		Address: "127.0.0.1",
		Port:    30500,
		Login:   "lobby",
		Servers: map[string]string{"lobby": closedAddress(t)},
		Messages: Messages{
			LoginUnreachable: "login is down",
		},
	})

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, makeHandshakePayload(769, "localhost", 25565, 2)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, []byte{0}); err != nil {
		t.Fatal(err)
	}

	packet, err := readPacket(connection)
	if err != nil {
		t.Fatal(err)
	}

	reader := bytes.NewReader(packet)

	packetID, err := readVarInt(reader)
	if err != nil {
		t.Fatal(err)
	}

	if packetID != 0 {
		t.Fatalf("packet id %d", packetID)
	}

	value, err := readString(reader, maxStringSize)
	if err != nil {
		t.Fatal(err)
	}

	var message struct {
		Text string `json:"text"`
	}

	if err := json.Unmarshal([]byte(value), &message); err != nil {
		t.Fatal(err)
	}

	if message.Text != "login is down" {
		t.Fatalf("message %q", message.Text)
	}
}

func stubSRV(t *testing.T, lookup func(context.Context, string) ([]*net.SRV, error)) {
	t.Helper()

	original := lookupSRV
	lookupSRV = lookup

	t.Cleanup(func() {
		lookupSRV = original
	})
}

func TestResolveTargetUsesSRV(t *testing.T) {
	stubSRV(t, func(ctx context.Context, host string) ([]*net.SRV, error) {
		if host != "play.example.com" {
			t.Fatalf("lookup host %q", host)
		}

		return []*net.SRV{
			{Target: "backup.example.com.", Port: 25566, Priority: 10, Weight: 0},
			{Target: "main.example.com.", Port: 25567, Priority: 0, Weight: 5},
			{Target: "other.example.com.", Port: 25568, Priority: 0, Weight: 10},
		}, nil
	})

	server, err := parseTarget("lobby", "play.example.com")
	if err != nil {
		t.Fatal(err)
	}

	resolved := resolveTarget(server)

	if resolved.address != "other.example.com:25568" {
		t.Fatalf("address %q", resolved.address)
	}

	if resolved.host != "play.example.com" {
		t.Fatalf("handshake host %q", resolved.host)
	}

	if resolved.port != 25568 {
		t.Fatalf("handshake port %d", resolved.port)
	}
}

func TestResolveTargetFallsBackWithoutSRV(t *testing.T) {
	stubSRV(t, func(context.Context, string) ([]*net.SRV, error) {
		return nil, nil
	})

	server, err := parseTarget("lobby", "play.example.com")
	if err != nil {
		t.Fatal(err)
	}

	resolved := resolveTarget(server)

	if resolved.address != "play.example.com:25565" || resolved.port != 25565 {
		t.Fatalf("resolved %+v", resolved)
	}
}

func TestResolveTargetSkipsExplicitAddresses(t *testing.T) {
	stubSRV(t, func(context.Context, string) ([]*net.SRV, error) {
		t.Fatal("unexpected SRV lookup")

		return nil, nil
	})

	for _, address := range []string{"play.example.com:25570", "127.0.0.1", "[::1]"} {
		server, err := parseTarget("lobby", address)
		if err != nil {
			t.Fatal(err)
		}

		if resolved := resolveTarget(server); resolved != server {
			t.Fatalf("%s: resolved %+v, want %+v", address, resolved, server)
		}
	}
}
