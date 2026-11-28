package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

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
	proxy := &Proxy{
		login:  target{name: "lobby"},
		config: Config{Messages: Messages{StatusUnavailable: "status down"}},
	}

	servers := map[string]backendStatus{"lobby": {
		Name:   "lobby",
		Online: true,
		statusResponse: statusResponse{
			Version:     statusVersion{Name: "1.21.4"},
			Description: json.RawMessage(`{"text":"Backend description"}`),
			Favicon:     "data:image/png;base64,BBBB",
		},
	}}

	status := proxy.buildStatus(servers, "lobby", 769)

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
	proxy := &Proxy{login: target{name: "lobby"}}

	servers := map[string]backendStatus{
		"lobby": {
			Name:   "lobby",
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

	status := proxy.buildStatus(servers, "lobby", 769)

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

func TestBuildAPIStatusSortsPlayers(t *testing.T) {
	proxy := &Proxy{config: Config{Messages: Messages{StatusUnavailable: "status down"}}}

	servers := map[string]backendStatus{
		"a": {
			Name:   "a",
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
			Name:   "b",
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

func TestBuildAPIStatusUsesLoginMax(t *testing.T) {
	proxy := &Proxy{login: target{name: "login"}}

	servers := map[string]backendStatus{
		"login": {Name: "login"},
		"game": {
			Name:   "game",
			Online: true,
			statusResponse: statusResponse{
				Players: statusPlayers{Max: 30, Online: 5},
			},
		},
	}

	status := proxy.buildAPIStatus(servers)

	if status.Max != 0 {
		t.Fatalf("max %d, want 0", status.Max)
	}

	if status.Online != 5 {
		t.Fatalf("online %d, want 5", status.Online)
	}
}
