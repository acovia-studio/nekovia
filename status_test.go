package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func newStatusTestProxy() *Proxy {
	return &Proxy{config: Config{Messages: Messages{StatusUnavailable: "status down"}}}
}

func TestVersionNumber(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{name: "Paper 1.21.4", want: "1.21.4"},
		{name: "Paper 1.21.4 (build 123)", want: "1.21.4"},
		{name: "git-Paper-196 (MC: 1.21.4)", want: "1.21.4"},
		{name: "Spigot 1.20.1", want: "1.20.1"},
		{name: "1.21.4-pre1", want: "1.21.4-pre1"},
		{name: "1.21.4+build.123", want: "1.21.4+build.123"},
		{name: "Paper 1.21.4-SNAPSHOT (MC: 1.21.4)", want: "1.21.4-SNAPSHOT"},
		{name: "Paper 1.21.4.1", want: "1.21.4.1"},
		{name: "Paper 24w14a", want: "24w14a"},
		{name: "Paper", want: ""},
		{name: "", want: ""},
	}

	for _, test := range tests {
		if got := versionNumber(test.name); got != test.want {
			t.Fatalf("%q: got %q, want %q", test.name, got, test.want)
		}
	}
}

func TestBuildStatusRequest(t *testing.T) {
	server, err := (&Proxy{}).buildTunnel(serverConfig{Name: "lobby", Address: "example.com:25566"})
	if err != nil {
		t.Fatal(err)
	}

	reader := bytes.NewReader(server.statusRequest)

	payload, err := readPacket(reader)
	if err != nil {
		t.Fatalf("read handshake: %v", err)
	}

	handshake, err := parseHandshake(payload)
	if err != nil {
		t.Fatalf("parse handshake: %v", err)
	}

	if handshake.Protocol != backendStatusProtocol || handshake.Address != "example.com" || handshake.Port != 25566 || handshake.NextState != stateStatus {
		t.Fatalf("handshake %+v", handshake)
	}

	request, err := readPacket(reader)
	if err != nil {
		t.Fatalf("read status request: %v", err)
	}

	if len(request) != 1 || request[0] != 0 || reader.Len() != 0 {
		t.Fatalf("request %v, extra %d bytes", request, reader.Len())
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
		Version:     statusVersion{Name: "Nekovia 1.21.4", Protocol: 769},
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

func TestBuildStatusUsesBackendDescriptionAndFavicon(t *testing.T) {
	servers := map[string]backendStatus{
		"lobby": {
			Online: true,
			statusResponse: statusResponse{
				Version:     statusVersion{Name: "1.21.4"},
				Description: json.RawMessage(`{"text":"Backend description"}`),
				Favicon:     "data:image/png;base64,BBBB",
			},
		},
	}

	status := (&tunnel{proxy: newStatusTestProxy(), name: "lobby"}).buildStatus(servers)

	if status.Version.Name != "Nekovia 1.21.4" {
		t.Fatalf("version %q", status.Version.Name)
	}

	if string(status.Description) != `{"text":"Backend description"}` {
		t.Fatalf("description %s", status.Description)
	}

	if status.Favicon != "data:image/png;base64,BBBB" {
		t.Fatalf("favicon %q", status.Favicon)
	}
}

func TestBuildStatusSortsPlayerSample(t *testing.T) {
	servers := map[string]backendStatus{
		"lobby": {
			Online: true,
			statusResponse: statusResponse{
				Version: statusVersion{Name: "1.21.4"},
				Players: statusPlayers{
					Max:    20,
					Online: 4,
					Sample: []Player{
						{Name: "Zed", ID: "z"},
						{Name: ""},
						{Name: "Alice", ID: "b"},
						{Name: "Alice", ID: "a"},
					},
				},
			},
		},
	}

	status := (&tunnel{proxy: newStatusTestProxy(), name: "lobby"}).buildStatus(servers)

	want := []Player{
		{Name: ""},
		{Name: "Alice", ID: "a"},
		{Name: "Alice", ID: "b"},
		{Name: "Zed", ID: "z"},
	}

	if !slices.Equal(status.Players.Sample, want) {
		t.Fatalf("sample %+v, want %+v", status.Players.Sample, want)
	}
}

func TestBuildStatusOffline(t *testing.T) {
	status := (&tunnel{proxy: newStatusTestProxy(), name: "lobby"}).buildStatus(map[string]backendStatus{"lobby": {}})

	if status.Version.Name != "Nekovia" {
		t.Fatalf("version name %q", status.Version.Name)
	}

	if status.Version.Protocol != 0 {
		t.Fatalf("version protocol %d", status.Version.Protocol)
	}

	if status.Players.Online != 0 || status.Players.Max != 0 || len(status.Players.Sample) != 0 {
		t.Fatalf("players %+v", status.Players)
	}

	if string(status.Description) != `{"text":"status down"}` {
		t.Fatalf("description %s", status.Description)
	}

	if status.Favicon != "" {
		t.Fatalf("favicon %q", status.Favicon)
	}
}

func TestBuildStatusAggregatesOnlineAndSampleAcrossBackends(t *testing.T) {
	servers := map[string]backendStatus{
		"lobby": {
			Online: true,
			statusResponse: statusResponse{
				Version: statusVersion{Name: "1.21.4"},
				Players: statusPlayers{
					Max:    20,
					Online: 3,
					Sample: []Player{{Name: "Alice"}},
				},
			},
		},
		"game": {
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{
					Max:    30,
					Online: 2,
					Sample: []Player{{Name: "Bob"}},
				},
			},
		},
	}

	status := (&tunnel{proxy: newStatusTestProxy(), name: "lobby"}).buildStatus(servers)

	if status.Players.Online != 5 {
		t.Fatalf("online %d, want 5", status.Players.Online)
	}

	if status.Players.Max != 20 {
		t.Fatalf("max %d, want 20", status.Players.Max)
	}

	if len(status.Players.Sample) != 2 || status.Players.Sample[0].Name != "Alice" || status.Players.Sample[1].Name != "Bob" {
		t.Fatalf("sample %+v", status.Players.Sample)
	}
}

func TestBuildAPIStatusSortsPlayers(t *testing.T) {
	proxy := &Proxy{config: Config{Messages: Messages{StatusUnavailable: "status down"}}}

	servers := map[string]backendStatus{
		"a": {
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{
					Max:    10,
					Online: 1,
					Sample: []Player{{Name: "Zed"}},
				},
			},
		},
		"b": {
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{
					Max:    10,
					Online: 1,
					Sample: []Player{{Name: "Alice"}},
				},
			},
		},
	}

	status := proxy.buildAPIStatus(servers)

	if len(status.Players) != 2 || status.Players[0].Name != "Alice" || status.Players[1].Name != "Zed" {
		t.Fatalf("players %+v", status.Players)
	}
}

func TestBuildAPIStatusSumsMax(t *testing.T) {
	proxy := &Proxy{}

	servers := map[string]backendStatus{
		"a": {
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{Max: 10, Online: 1},
			},
		},
		"b": {
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{Max: 20, Online: 2},
			},
		},
		"offline": {
			statusResponse: statusResponse{
				Players: statusPlayers{Max: 30},
			},
		},
	}

	status := proxy.buildAPIStatus(servers)

	if status.Max != 30 {
		t.Fatalf("max %d, want 30", status.Max)
	}

	if status.Online != 3 {
		t.Fatalf("online %d, want 3", status.Online)
	}
}

func TestBuildStatusPrefixesPlayerNames(t *testing.T) {
	servers := map[string]backendStatus{
		"lobby": {
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{
					Max:    10,
					Online: 2,
					Sample: []Player{{Name: "Alice", ID: "a"}, {Name: "Bob", ID: "b"}},
				},
			},
		},
		"game": {
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{
					Max:    10,
					Online: 1,
					Sample: []Player{{Name: "Carol", ID: "c"}},
				},
			},
		},
	}

	proxy := newStatusTestProxy()
	proxy.config.PingPlayerPrefix = true

	status := (&tunnel{proxy: proxy, name: "lobby"}).buildStatus(servers)

	want := []Player{
		{Name: "game::Carol", ID: "c"},
		{Name: "lobby::Alice", ID: "a"},
		{Name: "lobby::Bob", ID: "b"},
	}

	if !slices.Equal(status.Players.Sample, want) {
		t.Fatalf("sample %+v, want %+v", status.Players.Sample, want)
	}

	if servers["lobby"].Players.Sample[0].Name != "Alice" {
		t.Fatalf("backend sample was mutated: %+v", servers["lobby"].Players.Sample)
	}
}

func TestBuildAPIStatusKeepsRawPlayerNames(t *testing.T) {
	proxy := &Proxy{}

	servers := map[string]backendStatus{
		"lobby": {
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{Max: 10, Online: 1, Sample: []Player{{Name: "Alice", ID: "a"}}},
			},
		},
	}

	status := proxy.buildAPIStatus(servers)

	if len(status.Players) != 1 || status.Players[0].Name != "Alice" || status.Players[0].ID != "a" {
		t.Fatalf("players %+v", status.Players)
	}
}

func TestBuildStatusUsesConfiguredMotdMaxAndFavicon(t *testing.T) {
	servers := map[string]backendStatus{
		"lobby": {
			Online: true,
			statusResponse: statusResponse{
				Version:     statusVersion{Name: "1.21.4"},
				Description: json.RawMessage(`{"text":"Backend"}`),
				Favicon:     "data:image/png;base64,BACKEND",
				Players:     statusPlayers{Max: 20, Online: 3, Sample: []Player{{Name: "Alice"}}},
			},
		},
	}

	status := (&tunnel{
		proxy:      newStatusTestProxy(),
		name:       "lobby",
		motd:       json.RawMessage(`{"text":"Acovia","color":"#ff8800"}`),
		maxPlayers: 42,
		favicon:    "data:image/png;base64,CONFIG",
	}).buildStatus(servers)

	if string(status.Description) != `{"text":"Acovia","color":"#ff8800"}` {
		t.Fatalf("description %s", status.Description)
	}
	if status.Players.Max != 42 || status.Players.Online != 3 {
		t.Fatalf("players %+v", status.Players)
	}
	if status.Favicon != "data:image/png;base64,CONFIG" {
		t.Fatalf("favicon %q", status.Favicon)
	}
}

func TestBuildStatusOfflineUsesConfiguredMetadata(t *testing.T) {
	status := (&tunnel{
		proxy:      newStatusTestProxy(),
		name:       "lobby",
		motd:       json.RawMessage(`"Acovia"`),
		maxPlayers: 42,
		favicon:    "data:image/png;base64,CONFIG",
	}).buildStatus(map[string]backendStatus{"lobby": {}})

	if status.Version.Name != "Nekovia" {
		t.Fatalf("version %q", status.Version.Name)
	}
	if string(status.Description) != `"Acovia"` {
		t.Fatalf("description %s", status.Description)
	}
	if status.Players.Max != 42 || status.Players.Online != 0 {
		t.Fatalf("players %+v", status.Players)
	}
	if status.Favicon != "data:image/png;base64,CONFIG" {
		t.Fatalf("favicon %q", status.Favicon)
	}
}

func TestBuildAPIStatusUsesConfiguredMax(t *testing.T) {
	proxy := &Proxy{
		servers: map[string]*tunnel{
			"main":    {name: "main", maxPlayers: 42},
			"offline": {name: "offline", maxPlayers: 8},
		},
	}
	servers := map[string]backendStatus{
		"main": {
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{Max: 20, Online: 3},
			},
		},
		"offline": {},
	}

	status := proxy.buildAPIStatus(servers)

	if status.Online != 3 || status.Max != 50 {
		t.Fatalf("totals online=%d max=%d", status.Online, status.Max)
	}
	if status.Servers["main"].MaxCount != 42 || status.Servers["offline"].MaxCount != 8 {
		t.Fatalf("servers %+v", status.Servers)
	}
}
