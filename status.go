package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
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
	Name    string
	Online  bool
	Latency time.Duration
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

func queryStatus(ctx context.Context, server target, protocol int32, measureLatency bool) (backendStatus, error) {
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

	result := backendStatus{
		Online:         true,
		statusResponse: status,
	}

	if measureLatency {
		if latency, err := measurePing(connection); err == nil {
			result.Latency = latency
		}
	}

	return result, nil
}

func measurePing(connection net.Conn) (time.Duration, error) {
	var payload bytes.Buffer
	_ = writeVarInt(&payload, 1)
	_ = binary.Write(&payload, binary.BigEndian, int64(0))

	started := time.Now()

	if err := writePacket(connection, payload.Bytes()); err != nil {
		return 0, err
	}

	packet, err := readPacket(connection)
	if err != nil {
		return 0, err
	}

	reader := bytes.NewReader(packet)

	packetID, err := readVarInt(reader)
	if err != nil {
		return 0, err
	}

	if packetID != 1 {
		return 0, fmt.Errorf("minecraft: unexpected pong packet %d", packetID)
	}

	var value int64
	if err := binary.Read(reader, binary.BigEndian, &value); err != nil {
		return 0, err
	}

	return time.Since(started), nil
}

func (proxy *Proxy) queryStatuses(ctx context.Context, protocol int32, measureLoginLatency bool) []backendStatus {
	results := make([]backendStatus, len(proxy.servers))

	var waitGroup sync.WaitGroup

	for index, server := range proxy.servers {
		waitGroup.Add(1)

		go func(index int, server target) {
			defer waitGroup.Done()

			measureLatency := measureLoginLatency && server.name == proxy.login.name

			status, _ := queryStatus(ctx, server, protocol, measureLatency)
			status.Name = server.name
			results[index] = status
		}(index, server)
	}

	waitGroup.Wait()

	return results
}

func (proxy *Proxy) loginLatency(servers []backendStatus) time.Duration {
	for _, server := range servers {
		if server.Name == proxy.login.name {
			return server.Latency
		}
	}

	return 0
}

func (proxy *Proxy) buildStatus(servers []backendStatus, protocol int32) statusResponse {
	var (
		online  int
		maximum int
		players []Player
		login   *backendStatus
	)

	for index := range servers {
		status := &servers[index]

		if status.Name == proxy.login.name {
			login = status
		}

		if !status.Online {
			continue
		}

		online += status.Players.Online
		maximum += status.Players.Max
		players = append(players, status.Players.Sample...)
	}

	if players == nil {
		players = []Player{}
	}

	versionName := "Nekovia"
	description := textComponent(proxy.config.Messages.StatusUnavailable)
	favicon := ""

	if login != nil {
		if login.Version.Name != "" {
			versionName += " " + login.Version.Name
		}

		if login.Online {
			if len(login.Description) > 0 && string(login.Description) != "null" {
				description = login.Description
			} else {
				description = textComponent("Nekovia")
			}

			favicon = login.Favicon
		}
	}

	return statusResponse{
		Version: statusVersion{
			Name:     versionName,
			Protocol: int(protocol),
		},
		Players: statusPlayers{
			Max:    maximum,
			Online: online,
			Sample: players,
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
	data, err := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: text})
	if err != nil {
		return json.RawMessage(`{"text":""}`)
	}

	return data
}
