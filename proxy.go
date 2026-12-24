package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	handshakeTimeout       = 10 * time.Second
	statusRequestTimeout   = 10 * time.Second
	pingTimeout            = 30 * time.Second
	loginTimeout           = 5 * time.Second
	statusTimeout          = 2 * time.Second
	statusCacheTTL         = time.Second
	maxCachedStatusPackets = 64
	disconnectWriteTimeout = 5 * time.Second
	shutdownTimeout        = 5 * time.Second
	httpReadHeaderTimeout  = 5 * time.Second
	httpIdleTimeout        = 60 * time.Second
)

type Proxy struct {
	config    Config
	serversMu sync.RWMutex
	servers   map[string]*tunnel
	closed    bool
	logger    *log.Logger
	statuses  statusCache
}

// newProxy assumes a normalized, structurally valid config.
func newProxy(config Config) *Proxy {
	return &Proxy{
		config:  config,
		servers: make(map[string]*tunnel),
		logger:  log.Default(),
	}
}

func (proxy *Proxy) addTunnel(tunnel *tunnel) bool {
	proxy.serversMu.Lock()
	defer proxy.serversMu.Unlock()

	if proxy.closed {
		return false
	}

	proxy.servers[tunnel.name] = tunnel

	return true
}

func (proxy *Proxy) tunnel(name string) *tunnel {
	proxy.serversMu.RLock()
	defer proxy.serversMu.RUnlock()

	return proxy.servers[name]
}

func (proxy *Proxy) tunnelSnapshot() map[string]*tunnel {
	proxy.serversMu.RLock()
	defer proxy.serversMu.RUnlock()

	tunnels := make(map[string]*tunnel, len(proxy.servers))
	for name, tunnel := range proxy.servers {
		tunnels[name] = tunnel
	}

	return tunnels
}

func (proxy *Proxy) closeTunnels() {
	proxy.serversMu.Lock()
	proxy.closed = true
	tunnels := make([]*tunnel, 0, len(proxy.servers))
	for _, tunnel := range proxy.servers {
		tunnels = append(tunnels, tunnel)
	}
	proxy.serversMu.Unlock()

	for _, tunnel := range tunnels {
		tunnel.close()
	}
}

func (proxy *Proxy) serveTunnel(tunnel *tunnel) error {
	for {
		connection, err := tunnel.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}

			return err
		}

		go proxy.serveConnection(tunnel, connection)
	}
}

func (proxy *Proxy) serveConnection(tunnel *tunnel, connection net.Conn) {
	s := &session{
		proxy:  proxy,
		tunnel: tunnel,
		conn:   connection,
		reader: bufio.NewReader(connection),
	}
	defer connection.Close()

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

func (proxy *Proxy) serveHTTP(failures chan<- error) (func(bool) error, error) {
	address := net.JoinHostPort(proxy.config.HTTP.Address, strconv.Itoa(proxy.config.HTTP.Port))

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen on http %s: %w", address, err)
	}

	proxy.logger.Printf("http listening on %s", listener.Addr())

	server := &http.Server{
		Handler:           proxy.httpHandler(),
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
	}

	go func() {
		failures <- server.Serve(listener)
	}()

	return func(force bool) error {
		defer listener.Close()

		if force {
			return server.Close()
		}

		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		return server.Shutdown(ctx)
	}, nil
}

func (proxy *Proxy) run(ctx context.Context) error {
	failures := make(chan error, len(proxy.config.Servers)+1)
	defer proxy.closeTunnels()

	for _, server := range proxy.config.Servers {
		go func(serverConfig serverConfig) {
			failures <- proxy.newTunnel(serverConfig)
		}(server)
	}

	var stopHTTP func(bool) error
	if proxy.config.HTTP.Enable {
		var err error
		stopHTTP, err = proxy.serveHTTP(failures)
		if err != nil {
			return err
		}
	}

	for {
		select {
		case err := <-failures:
			if err == nil {
				continue
			}
			if stopHTTP != nil {
				_ = stopHTTP(true)
			}
			return err
		case <-ctx.Done():
			proxy.closeTunnels()

			if stopHTTP != nil {
				return stopHTTP(false)
			}

			return nil
		}
	}
}
