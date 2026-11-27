package main

import (
	"encoding/json"
	"strings"
	"testing"
)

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
