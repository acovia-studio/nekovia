package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"log"
	"net"
	"time"
)

type statusProvider interface {
	cachedStatus(key statusCacheKey) ([]byte, bool)
	loadStatus(ctx context.Context, key statusCacheKey, build func(map[string]serverStatus) ([]byte, error)) ([]byte, error)
}

type playerLimiter interface {
	acquirePlayer() bool
	releasePlayer()
}

type sessionServices struct {
	logger  *log.Logger
	status  statusProvider
	limiter playerLimiter
}

type session struct {
	services sessionServices
	runtime  serverRuntime
	conn     net.Conn
	reader   *bufio.Reader

	handshake      Handshake
	handshakeFrame []byte // raw handshake frame, replayed to the backend
	playerName     string
}

func (s *session) readHandshake() error {
	if err := s.conn.SetReadDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return err
	}

	frame, payload, err := readPacketFrame(s.reader)
	if err != nil {
		return err
	}

	handshake, err := parseHandshake(payload)
	if err != nil {
		return err
	}

	if err := s.conn.SetReadDeadline(time.Time{}); err != nil {
		return err
	}

	s.handshake = handshake
	s.handshakeFrame = frame

	return nil
}

func (s *session) readLoginStart() ([]byte, error) {
	if err := s.conn.SetReadDeadline(time.Now().Add(loginTimeout)); err != nil {
		return nil, err
	}

	frame, payload, err := readPacketFrame(s.reader)
	if err != nil {
		return nil, err
	}

	name, err := parseLoginStart(payload)
	if err != nil {
		return nil, err
	}

	if err := s.conn.SetReadDeadline(time.Time{}); err != nil {
		return nil, err
	}

	s.playerName = name

	return frame, nil
}

func (s *session) logConnection() {
	s.services.logger.Printf("%s -> %s (%s): login::%d %s => %s",
		s.conn.RemoteAddr(),
		s.runtime.name,
		s.conn.LocalAddr(),
		s.handshake.Protocol,
		s.playerName,
		s.handshake.Address,
	)
}

func (s *session) logDisconnect() {
	s.services.logger.Printf("%s disconnected from %s (%s): login::%d %s",
		s.playerName,
		s.runtime.name,
		s.conn.LocalAddr(),
		s.handshake.Protocol,
		s.conn.RemoteAddr(),
	)
}

func (s *session) handleStatus() {
	if err := s.conn.SetReadDeadline(time.Now().Add(statusRequestTimeout)); err != nil {
		return
	}

	request, err := readPacket(s.reader)
	if err != nil {
		return
	}

	if packetID, err := readVarInt(bytes.NewReader(request)); err != nil || packetID != 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), statusTimeout)
	defer cancel()

	packet, err := s.statusResponse(ctx)
	if err != nil {
		return
	}

	if err := writeAll(s.conn, packet); err != nil {
		s.services.logger.Printf("write status response: %v", err)
		return
	}

	if err := s.conn.SetReadDeadline(time.Now().Add(pingTimeout)); err != nil {
		return
	}

	s.answerPings()
}

func (s *session) statusResponse(ctx context.Context) ([]byte, error) {
	key := statusCacheKey{server: s.runtime.name, protocol: s.handshake.Protocol}

	if data, ok := s.services.status.cachedStatus(key); ok {
		return data, nil
	}

	return s.services.status.loadStatus(ctx, key, s.buildStatusPacket)
}

func (s *session) buildStatusPacket(servers map[string]serverStatus) ([]byte, error) {
	data, err := marshalStatusResponse(s.buildStatus(servers))
	if err != nil {
		return nil, err
	}

	return buildStringPacket(0, data, maxStringSize)
}

// aggregateStatus aggregates the online player count and sample across reachable backends.
func (s *session) aggregateStatus(servers map[string]serverStatus) (int, []Player) {
	online := 0
	players := []Player{}

	for serverName, serverStatus := range servers {
		if !serverStatus.Online {
			continue
		}

		online += serverStatus.Players.Online

		for _, player := range serverStatus.Players.Sample {
			if s.runtime.pingPlayerPrefix {
				player.Name = serverName + "::" + player.Name
			}

			players = append(players, player)
		}
	}

	sortPlayers(players)

	return online, players
}

func (s *session) buildStatus(servers map[string]serverStatus) statusResponse {
	selected := servers[s.runtime.name]
	online, sample := s.aggregateStatus(servers)

	versionName := "Nekovia"
	if selected.Version.Name != "" {
		versionName += " " + selected.Version.Name
	}

	description := textComponent(s.runtime.statusUnavailable)
	switch {
	case len(s.runtime.motd) > 0:
		description = s.runtime.motd
	case selected.Online && hasJSONValue(selected.Description):
		description = selected.Description
	case selected.Online:
		description = textComponent(defaultDescription)
	}

	favicon := s.runtime.favicon
	if favicon == "" && selected.Online {
		favicon = selected.Favicon
	}

	maxPlayers := s.runtime.maxPlayers
	if maxPlayers <= 0 && selected.Online {
		maxPlayers = selected.Players.Max
	}

	return statusResponse{
		Version: statusVersion{
			Name:     versionName,
			Protocol: int(s.handshake.Protocol),
		},
		Players: statusPlayers{
			Max:    maxPlayers,
			Online: online,
			Sample: sample,
		},
		Description: description,
		Favicon:     favicon,
	}
}

func (s *session) answerPings() {
	for {
		packet, err := readPacket(s.reader)
		if err != nil {
			return
		}

		reader := bytes.NewReader(packet)

		packetID, err := readVarInt(reader)
		if err != nil || packetID != 1 {
			return
		}

		var value int64
		if err := binary.Read(reader, binary.BigEndian, &value); err != nil {
			return
		}

		const (
			pingPacketID   = 1
			pongPayloadLen = 1 + 8 // packet ID and int64 payload
		)

		// The pong payload is always 9 bytes, so its frame length is one VarInt byte.
		var response [1 + pongPayloadLen]byte
		response[0] = pongPayloadLen
		response[1] = pingPacketID
		binary.BigEndian.PutUint64(response[2:], uint64(value))

		if err := writeAll(s.conn, response[:]); err != nil {
			return
		}
	}
}

func (s *session) handleLogin() {
	loginFrame, err := s.readLoginStart()
	if err != nil {
		return
	}

	if s.services.limiter != nil && !s.services.limiter.acquirePlayer() {
		s.sendLoginDisconnect(s.runtime.proxyFull)
		return
	}
	if s.services.limiter != nil {
		defer s.services.limiter.releasePlayer()
	}

	dialer := net.Dialer{Timeout: loginTimeout}

	backend, err := dialer.Dial("tcp", s.runtime.addr)
	if err != nil {
		s.rejectLogin()
		s.services.logger.Printf("connect to server %s: %v", s.runtime.name, err)
		s.logConnection()
		return
	}
	defer backend.Close()

	if err := writeAll(backend, s.handshakeFrame, loginFrame); err != nil {
		s.rejectLogin()
		s.services.logger.Printf("send login start to server %s: %v", s.runtime.name, err)
		s.logConnection()
		return
	}

	s.forward(backend)
	s.logDisconnect()
}

func (s *session) forward(backend net.Conn) {
	done := make(chan struct{})

	go func() {
		defer close(done)

		s.logConnection()

		_, _ = io.Copy(backend, s.reader)
		backend.Close()
	}()

	_, _ = io.Copy(s.conn, backend)
	s.conn.Close()

	<-done
}

func (s *session) rejectLogin() {
	s.sendLoginDisconnect(s.runtime.loginUnreachable)
}

func (s *session) sendLoginDisconnect(message string) {
	if message == "" {
		return
	}

	if err := s.conn.SetWriteDeadline(time.Now().Add(disconnectWriteTimeout)); err != nil {
		return
	}

	_ = writeStringPacket(s.conn, 0, textComponent(message), maxStringSize)
}
