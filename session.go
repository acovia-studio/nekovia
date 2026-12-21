package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"time"
)

type session struct {
	proxy  *Proxy
	conn   net.Conn
	reader *bufio.Reader
	server target

	handshake      Handshake
	handshakeFrame []byte // raw handshake frame, replayed to the backend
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

	statuses := s.proxy.queryStatuses(ctx)
	response := s.proxy.buildStatus(statuses, s.server.name, s.handshake.Protocol)

	data, err := marshalStatusResponse(response)
	if err != nil {
		return
	}

	if err := writeStringPacket(s.conn, 0, data, maxStringSize); err != nil {
		s.proxy.logger.Printf("write status response: %v", err)
		return
	}

	if err := s.conn.SetReadDeadline(time.Now().Add(pingTimeout)); err != nil {
		return
	}

	s.answerPings()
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
	dialer := net.Dialer{Timeout: loginTimeout}

	backend, err := dialer.Dial("tcp", s.server.address)
	if err != nil {
		s.proxy.logger.Printf("connect to server %s: %v", s.server.name, err)
		s.rejectLogin(s.proxy.config.Messages.LoginUnreachable)
		return
	}
	defer backend.Close()

	if err := writeAll(backend, s.handshakeFrame); err != nil {
		s.proxy.logger.Printf("send handshake to server %s: %v", s.server.name, err)
		s.rejectLogin(s.proxy.config.Messages.LoginUnreachable)
		return
	}

	s.forward(backend)
}

func (s *session) forward(backend net.Conn) {
	done := make(chan struct{})

	go func() {
		defer close(done)

		_, _ = io.Copy(backend, s.reader)
		backend.Close()
	}()

	_, _ = io.Copy(s.conn, backend)
	s.conn.Close()

	<-done
}

func (s *session) rejectLogin(message string) {
	if err := s.conn.SetReadDeadline(time.Now().Add(rejectReadTimeout)); err == nil {
		_, _ = readPacket(s.reader)
	}

	s.sendLoginDisconnect(message)

	if err := s.conn.SetReadDeadline(time.Now().Add(rejectDrainTimeout)); err == nil {
		_, _ = io.Copy(io.Discard, s.reader)
	}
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

func connectionState(nextState int32) string {
	if nextState == stateStatus {
		return "status"
	}

	return "login"
}
