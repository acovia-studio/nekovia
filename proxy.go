package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"
)

const (
	handshakeTimeout       = 10 * time.Second
	statusRequestTimeout   = 10 * time.Second
	pingTimeout            = 30 * time.Second
	loginTimeout           = 5 * time.Second
	statusTimeout          = 5 * time.Second
	rejectReadTimeout      = 2 * time.Second
	rejectDrainTimeout     = time.Second
	disconnectWriteTimeout = 5 * time.Second
	shutdownTimeout        = 5 * time.Second
	httpReadHeaderTimeout  = 5 * time.Second
	httpIdleTimeout        = 60 * time.Second
)

type Proxy struct {
	config  Config
	servers map[string]target
	logger  *log.Logger
}

// newProxy assumes a normalized, structurally valid config.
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
	s := &session{
		proxy:  proxy,
		conn:   connection,
		reader: bufio.NewReader(connection),
		server: server,
	}
	defer connection.Close()

	if err := s.readHandshake(); err != nil {
		return
	}

	proxy.logger.Printf(
		"connection from %s on %s to %s: %s protocol=%d host=%q",
		connection.RemoteAddr(),
		connection.LocalAddr(),
		server.name,
		connectionState(s.handshake.NextState),
		s.handshake.Protocol,
		s.handshake.Address,
	)

	switch s.handshake.NextState {
	case stateStatus:
		s.handleStatus()
	case stateLogin, stateTransfer:
		s.handleLogin()
	}
}

type serverListener struct {
	server   target
	listener net.Listener
}

func (proxy *Proxy) listenServers() ([]serverListener, error) {
	serverList := slices.Sorted(maps.Keys(proxy.config.Listen))

	listeners := make([]serverListener, 0, len(serverList))

	for _, serverName := range serverList {
		address := net.JoinHostPort(proxy.config.Address, strconv.Itoa(proxy.config.Listen[serverName]))

		listener, err := net.Listen("tcp", address)
		if err != nil {
			closeListeners(listeners)
			return nil, fmt.Errorf("listen on %s: %w", address, err)
		}

		listeners = append(listeners, serverListener{server: proxy.servers[serverName], listener: listener})
	}

	return listeners, nil
}

func closeListeners(listeners []serverListener) {
	for _, listener := range listeners {
		listener.listener.Close()
	}
}

func (proxy *Proxy) listenHTTP() (net.Listener, *http.Server, error) {
	if !proxy.config.HTTP.Enable {
		return nil, nil, nil
	}

	address := net.JoinHostPort(proxy.config.HTTP.Address, strconv.Itoa(proxy.config.HTTP.Port))

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, nil, fmt.Errorf("listen on http %s: %w", address, err)
	}

	proxy.logger.Printf("http listening on %s", listener.Addr())

	server := &http.Server{
		Handler:           proxy.httpHandler(),
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
	}

	return listener, server, nil
}

func (proxy *Proxy) run(ctx context.Context) error {
	listeners, err := proxy.listenServers()
	if err != nil {
		return err
	}
	defer closeListeners(listeners)

	httpListener, httpServer, err := proxy.listenHTTP()
	if err != nil {
		return err
	}

	if httpListener != nil {
		defer httpListener.Close()
	}

	failures := make(chan error, len(listeners)+1)

	for _, listener := range listeners {
		proxy.logger.Printf("listening on %s -> %s", listener.listener.Addr(), listener.server.name)

		go func(listener serverListener) {
			failures <- proxy.serveListener(listener.listener, listener.server)
		}(listener)
	}

	if httpServer != nil {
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

	closeListeners(listeners)

	if httpServer != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return err
		}
	}

	return nil
}
