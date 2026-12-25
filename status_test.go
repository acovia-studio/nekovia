package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func addTestPlayer(t *testing.T, proxy *Proxy, server, player string) *Session {
	t.Helper()

	session := &Session{
		proxy:      proxy,
		Backend:    Backend{Name: server},
		PlayerName: player,
	}

	if err := proxy.Router.register(session); err != nil {
		t.Fatal(err)
	}

	return session
}

func testStatusSession(proxy *Proxy, server string, protocol int32) *Session {
	return &Session{
		proxy:     proxy,
		Backend:   Backend{Name: server},
		handshake: Handshake{Protocol: protocol},
	}
}

func TestMarshalStatusResponseFitsProtocolLimit(t *testing.T) {
	players := make([]Player, 2000)
	for index := range players {
		players[index] = Player{
			Name: strings.Repeat("p", 40),
			ID:   strings.Repeat("i", 36),
		}
	}

	response := statusResponse{
		Version:     statusVersion{Name: "Nekovia", Protocol: 769},
		Players:     statusPlayers{Max: 2000, Online: 2000, Sample: players},
		Description: json.RawMessage(`{"text":"Nekovia"}`),
		Favicon:     "data:image/png;base64," + strings.Repeat("A", 20000),
	}

	data, err := marshalStatusResponse(response)
	if err != nil {
		t.Fatal(err)
	}

	if len(data) > maxStringSize {
		t.Fatalf("response is %d bytes", len(data))
	}

	var got statusResponse
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}

	if got.Favicon != "" {
		t.Fatal("favicon should have been dropped")
	}

	if got.Players.Online != 2000 {
		t.Fatalf("online %d", got.Players.Online)
	}

	if len(got.Players.Sample) == 0 || len(got.Players.Sample) >= len(players) {
		t.Fatalf("sample length %d", len(got.Players.Sample))
	}
}

func TestBuildStatusUsesConfiguredMetadataAndRouterPlayers(t *testing.T) {
	proxy := newProxy(Config{
		MaxPlayers: 42,
		Messages:   Messages{StatusUnavailable: "status down"},
	})
	addTestPlayer(t, proxy, "lobby", "Alice")

	session := testStatusSession(proxy, "lobby", 769)
	session.Backend.Motd = json.RawMessage(`{"text":"Acovia","color":"#ff8800"}`)
	session.Backend.Favicon = "data:image/png;base64,CONFIG"

	status := session.buildStatus()

	if status.Version.Name != "Nekovia" || status.Version.Protocol != 769 {
		t.Fatalf("version %+v", status.Version)
	}
	if string(status.Description) != `{"text":"Acovia","color":"#ff8800"}` {
		t.Fatalf("description %s", status.Description)
	}
	if status.Favicon != "data:image/png;base64,CONFIG" {
		t.Fatalf("favicon %q", status.Favicon)
	}
	if status.Players.Max != 42 || status.Players.Online != 1 {
		t.Fatalf("players %+v", status.Players)
	}
	if !slices.Equal(status.Players.Sample, []Player{{Name: "Alice", ID: zeroUUID}}) {
		t.Fatalf("sample %+v", status.Players.Sample)
	}
}

func TestBuildStatusFallsBackToStatusUnavailable(t *testing.T) {
	proxy := newProxy(Config{
		Messages: Messages{StatusUnavailable: "status down"},
	})

	status := testStatusSession(proxy, "lobby", 47).buildStatus()

	if status.Version.Name != "Nekovia" || status.Version.Protocol != 47 {
		t.Fatalf("version %+v", status.Version)
	}
	if string(status.Description) != `{"text":"status down"}` {
		t.Fatalf("description %s", status.Description)
	}
	if status.Players.Online != 0 || status.Players.Max != 0 || status.Players.Sample == nil {
		t.Fatalf("players %+v", status.Players)
	}
	if status.Favicon != "" {
		t.Fatalf("favicon %q", status.Favicon)
	}
}

func TestBuildStatusSortsPlayerSample(t *testing.T) {
	proxy := newProxy(Config{})
	addTestPlayer(t, proxy, "lobby", "Zed")
	addTestPlayer(t, proxy, "lobby", "Alice")
	addTestPlayer(t, proxy, "game", "Bob")

	status := testStatusSession(proxy, "lobby", 769).buildStatus()

	want := []Player{
		{Name: "Alice", ID: zeroUUID},
		{Name: "Bob", ID: zeroUUID},
		{Name: "Zed", ID: zeroUUID},
	}

	if !slices.Equal(status.Players.Sample, want) {
		t.Fatalf("sample %+v, want %+v", status.Players.Sample, want)
	}
	if status.Players.Online != 3 {
		t.Fatalf("online %d", status.Players.Online)
	}
}

func TestBuildStatusPrefixesPlayerNames(t *testing.T) {
	proxy := newProxy(Config{PingPlayerPrefix: true})
	addTestPlayer(t, proxy, "lobby", "Alice")
	addTestPlayer(t, proxy, "game", "Carol")
	addTestPlayer(t, proxy, "lobby", "Bob")

	status := testStatusSession(proxy, "lobby", 769).buildStatus()

	want := []Player{
		{Name: "game::Carol", ID: zeroUUID},
		{Name: "lobby::Alice", ID: zeroUUID},
		{Name: "lobby::Bob", ID: zeroUUID},
	}

	if !slices.Equal(status.Players.Sample, want) {
		t.Fatalf("sample %+v, want %+v", status.Players.Sample, want)
	}
}
