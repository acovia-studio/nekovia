package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"sort"
	"sync"
	"time"
)

// versionPattern matches dotted release versions and snapshot identifiers.
var versionPattern = regexp.MustCompile(`(?:\d+(?:\.\d+)+(?:[-+][A-Za-z0-9._+-]+)?|\d{2}w\d{2}[a-z])`)

func versionNumber(name string) string {
	return versionPattern.FindString(name)
}

// Player is one entry of the player sample in a status response.
type Player struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
}

type backendStatus struct {
	Name   string
	Online bool
	statusResponse
}

type statusResponse struct {
	Version     statusVersion   `json:"version"`
	Players     statusPlayers   `json:"players"`
	Description json.RawMessage `json:"description"`
	Favicon     string          `json:"favicon,omitempty"`
}

type statusVersion struct {
	Name     string `json:"name"`
	Protocol int    `json:"protocol"`
}

type statusPlayers struct {
	Max    int      `json:"max"`
	Online int      `json:"online"`
	Sample []Player `json:"sample"`
}

func queryStatus(ctx context.Context, server target, protocol int32) (backendStatus, error) {
	var dialer net.Dialer

	connection, err := dialer.DialContext(ctx, "tcp", server.address)
	if err != nil {
		return backendStatus{}, err
	}
	defer connection.Close()

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(statusTimeout)
	}

	if err := connection.SetDeadline(deadline); err != nil {
		return backendStatus{}, err
	}

	var handshake bytes.Buffer
	_ = writeVarInt(&handshake, 0)
	_ = writeVarInt(&handshake, protocol)
	_ = writeString(&handshake, server.host, 255)

	var port [2]byte
	binary.BigEndian.PutUint16(port[:], server.port)
	handshake.Write(port[:])

	_ = writeVarInt(&handshake, 1)

	if err := writePacket(connection, handshake.Bytes()); err != nil {
		return backendStatus{}, err
	}

	if err := writePacket(connection, []byte{0}); err != nil {
		return backendStatus{}, err
	}

	packet, err := readPacket(connection)
	if err != nil {
		return backendStatus{}, err
	}

	reader := bytes.NewReader(packet)

	packetID, err := readVarInt(reader)
	if err != nil {
		return backendStatus{}, err
	}

	if packetID != 0 {
		return backendStatus{}, fmt.Errorf("minecraft: unexpected status packet %d", packetID)
	}

	value, err := readString(reader, maxStringSize)
	if err != nil {
		return backendStatus{}, err
	}

	var status statusResponse
	if err := json.Unmarshal([]byte(value), &status); err != nil {
		return backendStatus{}, fmt.Errorf("minecraft: parse status json: %w", err)
	}

	status.Version.Name = versionNumber(status.Version.Name)

	if status.Players.Sample == nil {
		status.Players.Sample = []Player{}
	}

	return backendStatus{
		Online:         true,
		statusResponse: status,
	}, nil
}

func (proxy *Proxy) queryStatuses(ctx context.Context, protocol int32) map[string]backendStatus {
	results := make(map[string]backendStatus, len(proxy.servers))

	var (
		waitGroup sync.WaitGroup
		mutex     sync.Mutex
	)

	for name, server := range proxy.servers {
		waitGroup.Add(1)

		go func(name string, server target) {
			defer waitGroup.Done()

			status, _ := queryStatus(ctx, server, protocol)
			status.Name = server.name

			mutex.Lock()
			results[name] = status
			mutex.Unlock()
		}(name, server)
	}

	waitGroup.Wait()

	return results
}

type serverTotals struct {
	online  int
	maximum int
	players []Player
}

func (proxy *Proxy) aggregateStatus(servers map[string]backendStatus, primary string) serverTotals {
	totals := serverTotals{
		maximum: servers[primary].Players.Max,
		players: []Player{},
	}

	for _, status := range servers {
		if !status.Online {
			continue
		}

		totals.online += status.Players.Online
		totals.players = append(totals.players, status.Players.Sample...)
	}

	sortPlayers(totals.players)

	return totals
}

func (proxy *Proxy) buildStatus(servers map[string]backendStatus, primary string, protocol int32) statusResponse {
	totals := proxy.aggregateStatus(servers, primary)

	versionName := "Nekovia"
	description := textComponent(proxy.config.Messages.StatusUnavailable)
	favicon := ""

	selected := servers[primary]

	if selected.Version.Name != "" {
		versionName += " " + selected.Version.Name
	}

	if selected.Online {
		if len(selected.Description) > 0 && string(selected.Description) != "null" {
			description = selected.Description
		} else {
			description = textComponent("Nekovia Reverse Proxy Server")
		}

		favicon = selected.Favicon
	}

	return statusResponse{
		Version: statusVersion{
			Name:     versionName,
			Protocol: int(protocol),
		},
		Players: statusPlayers{
			Max:    totals.maximum,
			Online: totals.online,
			Sample: totals.players,
		},
		Description: description,
		Favicon:     favicon,
	}
}

func marshalStatusResponse(response statusResponse) ([]byte, error) {
	data, err := json.Marshal(response)
	if err != nil {
		return nil, err
	}

	if len(data) <= maxStringSize {
		return data, nil
	}

	response.Favicon = ""

	data, err = json.Marshal(response)
	if err != nil {
		return nil, err
	}

	if len(data) <= maxStringSize {
		return data, nil
	}

	sample := response.Players.Sample
	low, high := 0, len(sample)

	for low < high {
		middle := (low + high + 1) / 2
		response.Players.Sample = sample[:middle]

		data, err = json.Marshal(response)
		if err != nil {
			return nil, err
		}

		if len(data) <= maxStringSize {
			low = middle
		} else {
			high = middle - 1
		}
	}

	response.Players.Sample = sample[:low]

	return json.Marshal(response)
}

func textComponent(text string) json.RawMessage {
	data, _ := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: text})

	return data
}

func sortPlayers(players []Player) {
	sort.Slice(players, func(i, j int) bool {
		if players[i].Name != players[j].Name {
			return players[i].Name < players[j].Name
		}

		return players[i].ID < players[j].ID
	})
}
