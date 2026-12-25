package main

import (
	"errors"
	"sync"
)

var (
	errPlayerAlreadyConnected = errors.New("player already connected")
	errProxyFull              = errors.New("proxy full")
)

// Router tracks every player currently routed through the proxy.
type Router struct {
	mutex      sync.RWMutex
	maxPlayers int
	sessions   map[string]*Session
}

func newRouter(maxPlayers int) *Router {
	return &Router{
		maxPlayers: maxPlayers,
		sessions:   make(map[string]*Session),
	}
}

// register adds a session to the router. A player name is only allowed once,
// and the proxy-wide capacity is enforced across all tunnels.
func (router *Router) register(session *Session) error {
	router.mutex.Lock()
	defer router.mutex.Unlock()

	if _, exists := router.sessions[session.PlayerName]; exists {
		return errPlayerAlreadyConnected
	}

	if router.maxPlayers > 0 && len(router.sessions) >= router.maxPlayers {
		return errProxyFull
	}

	router.sessions[session.PlayerName] = session

	return nil
}

func (router *Router) unregister(session *Session) {
	if session.PlayerName == "" {
		return
	}

	router.mutex.Lock()
	defer router.mutex.Unlock()

	if current, exists := router.sessions[session.PlayerName]; exists && current == session {
		delete(router.sessions, session.PlayerName)
	}
}

func (router *Router) snapshot() []*Session {
	router.mutex.RLock()
	defer router.mutex.RUnlock()

	sessions := make([]*Session, 0, len(router.sessions))
	for _, session := range router.sessions {
		sessions = append(sessions, session)
	}

	return sessions
}
