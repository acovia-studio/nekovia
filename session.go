package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"time"
)

type Session struct {
	PlayerName string
	Backend    Backend
	proxy      *Proxy
	conn       net.Conn
	reader     *bufio.Reader

	handshake      Handshake
	handshakeFrame []byte // raw handshake frame, replayed to the backend
}

func (s *Session) serve() {
	if err := s.readHandshake(); err != nil {
		return
	}

	switch s.handshake.NextState {
	case stateStatus:
		s.handleStatus()
	case stateLogin, stateTransfer:
		s.handleLogin()
	}
}

func (s *Session) close() {
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

func (s *Session) readHandshake() error {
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

func (s *Session) readLoginStart() ([]byte, error) {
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

	s.PlayerName = name

	return frame, nil
}

func (s *Session) logConnection() {
	s.proxy.logger.Printf("%s -> %s (%s): login::%d %s => %s",
		s.conn.RemoteAddr(),
		s.Backend.Name,
		s.conn.LocalAddr(),
		s.handshake.Protocol,
		s.PlayerName,
		s.handshake.Address,
	)
}

func (s *Session) logDisconnect() {
	s.proxy.logger.Printf("%s disconnected from %s (%s): login::%d %s",
		s.PlayerName,
		s.Backend.Name,
		s.conn.LocalAddr(),
		s.handshake.Protocol,
		s.conn.RemoteAddr(),
	)
}

func (s *Session) handleStatus() {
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

	packet, err := s.statusResponse()
	if err != nil {
		return
	}

	if err := writeAll(s.conn, packet); err != nil {
		s.proxy.logger.Printf("write status response: %v", err)
		return
	}

	if err := s.conn.SetReadDeadline(time.Now().Add(pingTimeout)); err != nil {
		return
	}

	s.answerPings()
}

func (s *Session) statusResponse() ([]byte, error) {
	key := statusCacheKey{server: s.Backend.Name, protocol: s.handshake.Protocol}

	return s.proxy.statuses.getOrBuild(key, s.buildStatusPacket)
}

func (s *Session) answerPings() {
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

func (s *Session) handleLogin() {
	loginFrame, err := s.readLoginStart()
	if err != nil {
		return
	}

	if err := s.proxy.Router.register(s); err != nil {
		switch err {
		case errPlayerAlreadyConnected:
			s.sendLoginDisconnect(s.proxy.config.Messages.AlreadyConnected)
		case errProxyFull:
			s.sendLoginDisconnect(s.proxy.config.Messages.ProxyFull)
		}

		return
	}
	defer s.proxy.Router.unregister(s)

	dialer := net.Dialer{Timeout: loginTimeout}

	backend, err := dialer.Dial("tcp", s.Backend.Addr)
	if err != nil {
		s.rejectLogin()
		s.proxy.logger.Printf("connect to server %s: %v", s.Backend.Name, err)
		s.logConnection()
		return
	}
	defer backend.Close()

	if err := writeAll(backend, s.handshakeFrame, loginFrame); err != nil {
		s.rejectLogin()
		s.proxy.logger.Printf("send login start to server %s: %v", s.Backend.Name, err)
		s.logConnection()
		return
	}

	s.forward(backend)
	s.logDisconnect()
}

func (s *Session) forward(backend net.Conn) {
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

func (s *Session) rejectLogin() {
	s.sendLoginDisconnect(s.proxy.config.Messages.LoginUnreachable)
}

func (s *Session) sendLoginDisconnect(message string) {
	if message == "" {
		return
	}

	if err := s.conn.SetWriteDeadline(time.Now().Add(disconnectWriteTimeout)); err != nil {
		return
	}

	_ = writeStringPacket(s.conn, 0, textComponent(message), maxStringSize)
}
