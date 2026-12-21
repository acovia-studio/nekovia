package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"slices"
	"sync"
	"time"
)

const defaultDescription = "Nekovia Reverse Proxy Server"

var versionPattern = regexp.MustCompile(`(?:\d+(?:\.\d+)+(?:[-+][A-Za-z0-9._+-]+)?|\d{2}w\d{2}[a-z])`)

func versionNumber(name string) string {
	return versionPattern.FindString(name)
}

type Player struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
}

type backendStatus struct {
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

// queryStatus asks one backend for its status.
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
	_ = writeString(&handshake, server.host, maxHostnameLength)
	handshake.Write([]byte{byte(server.port >> 8), byte(server.port)})
	_ = writeVarInt(&handshake, stateStatus)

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

	status, err := parseStatusResponse(packet)
	if err != nil {
		return backendStatus{}, err
	}

	return backendStatus{Online: true, statusResponse: status}, nil
}

func parseStatusResponse(packet []byte) (statusResponse, error) {
	reader := bytes.NewReader(packet)

	packetID, err := readVarInt(reader)
	if err != nil {
		return statusResponse{}, err
	}

	if packetID != 0 {
		return statusResponse{}, fmt.Errorf("minecraft: unexpected status packet %d", packetID)
	}

	value, err := readString(reader, maxStringSize)
	if err != nil {
		return statusResponse{}, err
	}

	var status statusResponse
	if err := json.Unmarshal([]byte(value), &status); err != nil {
		return statusResponse{}, fmt.Errorf("minecraft: parse status json: %w", err)
	}

	status.Version.Name = versionNumber(status.Version.Name)

	return status, nil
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

			mutex.Lock()
			results[name] = status
			mutex.Unlock()
		}(name, server)
	}

	waitGroup.Wait()

	return results
}

// networkSummary aggregates all reachable backends.
type networkSummary struct {
	online  int
	max     int
	players []Player
}

func (proxy *Proxy) aggregateStatus(servers map[string]backendStatus, labelPlayers bool) networkSummary {
	summary := networkSummary{players: []Player{}}

	for serverName, serverStatus := range servers {
		if !serverStatus.Online {
			continue
		}

		summary.online += serverStatus.Players.Online
		summary.max += serverStatus.Players.Max

		for _, player := range serverStatus.Players.Sample {
			if labelPlayers {
				player.Name = player.Name + "@" + serverName
			}

			summary.players = append(summary.players, player)
		}
	}

	sortPlayers(summary.players)

	return summary
}

func (proxy *Proxy) buildStatus(servers map[string]backendStatus, primary string, protocol int32) statusResponse {
	selected := servers[primary]
	summary := proxy.aggregateStatus(servers, proxy.config.PingPlayerPrefix)

	versionName := "Nekovia"
	if selected.Version.Name != "" {
		versionName += " " + selected.Version.Name
	}

	description := textComponent(proxy.config.Messages.StatusUnavailable)
	favicon := ""

	if selected.Online {
		if hasJSONValue(selected.Description) {
			description = selected.Description
		} else {
			description = textComponent(defaultDescription)
		}

		favicon = selected.Favicon
	}

	return statusResponse{
		Version: statusVersion{
			Name:     versionName,
			Protocol: int(protocol),
		},
		Players: statusPlayers{
			Max:    selected.Players.Max,
			Online: summary.online,
			Sample: summary.players,
		},
		Description: description,
		Favicon:     favicon,
	}
}

func hasJSONValue(value json.RawMessage) bool {
	return len(value) > 0 && string(value) != "null"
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

func nonNilPlayers(players []Player) []Player {
	if players == nil {
		return []Player{}
	}

	return players
}

func sortPlayers(players []Player) {
	slices.SortFunc(players, func(a, b Player) int {
		return cmp.Or(
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.ID, b.ID),
		)
	})
}
