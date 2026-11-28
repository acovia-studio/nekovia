package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	loginTimeout  = 5 * time.Second
	statusTimeout = 5 * time.Second
)

type target struct {
	name    string
	address string
	host    string
	port    uint16
}

func parseTarget(name, address string) (target, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return target{}, fmt.Errorf("server %q has no address", name)
	}

	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		host, portText = address, strconv.Itoa(defaultServerPort)
	}

	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")

	if host == "" {
		return target{}, fmt.Errorf("server %q has no host", name)
	}

	if len(host) > 255 {
		return target{}, fmt.Errorf("server %q has a host name that is too long", name)
	}

	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return target{}, fmt.Errorf("server %q has an invalid port %q", name, portText)
	}

	return target{
		name:    name,
		address: net.JoinHostPort(host, strconv.Itoa(port)),
		host:    host,
		port:    uint16(port),
	}, nil
}

type Proxy struct {
	config  Config
	servers map[string]target
	ports   map[int]target
	logger  *log.Logger
}

// newProxy assumes a normalized, validated config.
func newProxy(config Config) (*Proxy, error) {
	servers := make(map[string]target, len(config.Servers))
	ports := make(map[int]target, len(config.Listen))

	for name, address := range config.Servers {
		server, err := parseTarget(name, address)
		if err != nil {
			return nil, err
		}

		servers[name] = server
	}

	for name, port := range config.Listen {
		ports[port] = servers[name]
	}

	return &Proxy{
		config:  config,
		servers: servers,
		ports:   ports,
		logger:  log.Default(),
	}, nil
}

func (proxy *Proxy) serveListener(listener net.Listener, server target) error {
	for {
		connection, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}

			return err
		}

		go proxy.serveConnection(connection, server)
	}
}

func (proxy *Proxy) serveConnection(connection net.Conn, server target) {
	defer connection.Close()

	reader := bufio.NewReader(connection)

	if err := connection.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return
	}

	payload, err := readPacket(reader)
	if err != nil {
		return
	}

	handshake, err := parseHandshake(payload)
	if err != nil {
		return
	}

	if err := connection.SetReadDeadline(time.Time{}); err != nil {
		return
	}

	state := "status"
	if handshake.NextState != 1 {
		state = "login"
	}

	proxy.logger.Printf("connection from %s on %s to %s: %s protocol=%d host=%q", connection.RemoteAddr(), connection.LocalAddr(), server.name, state, handshake.Protocol, handshake.Address)

	switch handshake.NextState {
	case 1:
		proxy.handleStatus(connection, reader, handshake, server)
	case 2, 3:
		proxy.handleLogin(connection, reader, payload, server)
	}
}

func (proxy *Proxy) handleStatus(connection net.Conn, reader *bufio.Reader, handshake Handshake, server target) {
	if err := connection.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return
	}

	request, err := readPacket(reader)
	if err != nil {
		return
	}

	requestReader := bytes.NewReader(request)

	packetID, err := readVarInt(requestReader)
	if err != nil || packetID != 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), statusTimeout)
	defer cancel()

	status, _ := queryStatus(ctx, server, handshake.Protocol)
	response := proxy.buildStatus(status, handshake.Protocol)

	data, err := marshalStatusResponse(response)
	if err != nil {
		return
	}

	var payload bytes.Buffer
	_ = writeVarInt(&payload, 0)

	if err := writeString(&payload, string(data), maxStringSize); err != nil {
		proxy.logger.Printf("status response is too large: %v", err)
		return
	}

	if err := writePacket(connection, payload.Bytes()); err != nil {
		return
	}

	if err := connection.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return
	}

	for {
		packet, err := readPacket(reader)
		if err != nil {
			return
		}

		packetReader := bytes.NewReader(packet)

		packetID, err := readVarInt(packetReader)
		if err != nil || packetID != 1 {
			return
		}

		var value int64
		if err := binary.Read(packetReader, binary.BigEndian, &value); err != nil {
			return
		}

		var pong bytes.Buffer
		_ = writeVarInt(&pong, 1)
		if err := binary.Write(&pong, binary.BigEndian, value); err != nil {
			return
		}

		if err := writePacket(connection, pong.Bytes()); err != nil {
			return
		}
	}
}

func (proxy *Proxy) handleLogin(connection net.Conn, reader *bufio.Reader, handshake []byte, server target) {
	dialer := net.Dialer{Timeout: loginTimeout}

	backend, err := dialer.Dial("tcp", server.address)
	if err != nil {
		proxy.logger.Printf("connect to server %s: %v", server.name, err)
		proxy.rejectLogin(connection, reader, proxy.config.Messages.LoginUnreachable)
		return
	}
	defer backend.Close()

	if err := writePacket(backend, handshake); err != nil {
		proxy.logger.Printf("send handshake to server %s: %v", server.name, err)
		proxy.rejectLogin(connection, reader, proxy.config.Messages.LoginUnreachable)
		return
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		io.Copy(backend, reader)
		backend.Close()
	}()

	io.Copy(connection, backend)
	connection.Close()

	<-done
}

func (proxy *Proxy) rejectLogin(connection net.Conn, reader *bufio.Reader, message string) {
	// Consume Login Start first: closing with unread data can turn the
	// disconnect write into a TCP reset, which the client may never display.
	if err := connection.SetReadDeadline(time.Now().Add(2 * time.Second)); err == nil {
		_, _ = readPacket(reader)
	}

	proxy.sendLoginDisconnect(connection, message)

	// Give the client a moment to read the disconnect and close.
	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err == nil {
		_, _ = io.Copy(io.Discard, reader)
	}
}

// sendLoginDisconnect sends the clientbound Login Disconnect packet (0x00).
func (proxy *Proxy) sendLoginDisconnect(connection net.Conn, message string) {
	if message == "" {
		return
	}

	if err := connection.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return
	}

	var payload bytes.Buffer
	_ = writeVarInt(&payload, 0)

	if err := writeString(&payload, string(textComponent(message)), maxStringSize); err != nil {
		return
	}

	_ = writePacket(connection, payload.Bytes())
}

type listenerBinding struct {
	server   target
	listener net.Listener
}

func (proxy *Proxy) run(ctx context.Context) error {
	ports := slices.Sorted(maps.Keys(proxy.ports))

	bindings := make([]listenerBinding, 0, len(ports))

	closeBindings := func() {
		for _, binding := range bindings {
			binding.listener.Close()
		}
	}
	defer closeBindings()

	for _, port := range ports {
		address := net.JoinHostPort(proxy.config.Address, strconv.Itoa(port))

		listener, err := net.Listen("tcp", address)
		if err != nil {
			return fmt.Errorf("listen on %s: %w", address, err)
		}

		bindings = append(bindings, listenerBinding{server: proxy.ports[port], listener: listener})
	}

	var httpListener net.Listener

	if proxy.config.HTTP.Enable {
		httpAddress := net.JoinHostPort(proxy.config.HTTP.Address, strconv.Itoa(proxy.config.HTTP.Port))

		var err error
		httpListener, err = net.Listen("tcp", httpAddress)
		if err != nil {
			return fmt.Errorf("listen on http %s: %w", httpAddress, err)
		}
		defer httpListener.Close()
	}

	for _, binding := range bindings {
		proxy.logger.Printf("listening on %s -> %s", binding.listener.Addr(), binding.server.name)
	}

	if httpListener != nil {
		proxy.logger.Printf("http listening on %s", httpListener.Addr())
	}

	failures := make(chan error, len(bindings)+1)

	for _, binding := range bindings {
		go func() {
			failures <- proxy.serveListener(binding.listener, binding.server)
		}()
	}

	var httpServer *http.Server

	if httpListener != nil {
		httpServer = &http.Server{
			Handler:           proxy.httpHandler(),
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       60 * time.Second,
		}

		go func() {
			failures <- httpServer.Serve(httpListener)
		}()
	}

	select {
	case err := <-failures:
		if httpServer != nil {
			httpServer.Close()
		}

		return err
	case <-ctx.Done():
	}

	closeBindings()

	if httpServer != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return err
		}
	}

	return nil
}
