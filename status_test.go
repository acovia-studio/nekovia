package main

import (
	"encoding/json"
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

	servers := []backendStatus{{
		Name:   "lobby",
		Online: true,
		statusResponse: statusResponse{
			Version:     statusVersion{Name: "1.21.4"},
			Description: json.RawMessage(`{"text":"Backend description"}`),
			Favicon:     "data:image/png;base64,BBBB",
		},
	}}

	status := proxy.buildStatus(servers, 769)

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
