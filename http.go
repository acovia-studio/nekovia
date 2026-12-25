package main

import (
	"encoding/json"
	"net/http"
)

type apiStatusResponse struct {
	Online  int                  `json:"online"`
	Max     int                  `json:"max"`
	Players []Player             `json:"players"`
	Servers map[string]apiServer `json:"servers"`
}

type apiServer struct {
	Online      bool     `json:"online"`
	OnlineCount int      `json:"online_count"`
	Players     []Player `json:"players"`
}

func (proxy *Proxy) httpHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", proxy.handleStatusAPI)

	return mux
}

func (proxy *Proxy) handleStatusAPI(writer http.ResponseWriter, request *http.Request) {
	body, err := proxy.apiStatusResponse()

	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Access-Control-Allow-Origin", "*")

	if err != nil {
		proxy.logger.Printf("write http status: %v", err)
		writer.WriteHeader(http.StatusInternalServerError)
		return
	}

	if err := writeAll(writer, body); err != nil {
		proxy.logger.Printf("write http status: %v", err)
	}
}

func (proxy *Proxy) apiStatusResponse() ([]byte, error) {
	key := statusCacheKey{api: true}

	return proxy.statuses.getOrBuild(key, proxy.buildAPIStatusPacket)
}

func (proxy *Proxy) buildAPIStatusPacket() ([]byte, error) {
	data, err := json.Marshal(proxy.buildAPIStatus())
	if err != nil {
		return nil, err
	}

	return append(data, '\n'), nil
}

func (proxy *Proxy) buildAPIStatus() apiStatusResponse {
	tunnels := proxy.tunnelSnapshot()

	status := apiStatusResponse{
		Max:     proxy.config.MaxPlayers,
		Players: []Player{},
		Servers: make(map[string]apiServer, len(tunnels)),
	}

	for _, tunnel := range tunnels {
		status.Servers[tunnel.backend.Name] = apiServer{
			Online:  true,
			Players: []Player{},
		}
	}

	serverPlayers := make(map[string][]Player, len(status.Servers))
	sessions := proxy.Router.snapshot()

	for _, session := range sessions {
		player := Player{Name: session.PlayerName}
		status.Players = append(status.Players, player)
		serverPlayers[session.Backend.Name] = append(serverPlayers[session.Backend.Name], player)
	}

	sortPlayers(status.Players)
	status.Online = len(sessions)

	for name, players := range serverPlayers {
		entry, ok := status.Servers[name]
		if !ok {
			entry = apiServer{Online: true}
			status.Servers[name] = entry
		}

		sortPlayers(players)
		entry.OnlineCount = len(players)
		entry.Players = players
		status.Servers[name] = entry
	}

	return status
}
