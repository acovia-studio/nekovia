package main

import (
	"context"
	"encoding/json"
	"net/http"
)

const apiStatusProtocol = 0

type apiStatusResponse struct {
	Online  int                  `json:"online"`
	Max     int                  `json:"max"`
	Players []Player             `json:"players"`
	Servers map[string]apiServer `json:"servers"`
}

type apiServer struct {
	Online      bool     `json:"online"`
	Error       string   `json:"error,omitempty"`
	Version     string   `json:"version,omitempty"`
	Protocol    int      `json:"protocol,omitempty"`
	OnlineCount int      `json:"online_count"`
	MaxCount    int      `json:"max_count"`
	Players     []Player `json:"players"`
}

func (proxy *Proxy) httpHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", proxy.handleStatusAPI)

	return mux
}

func (proxy *Proxy) handleStatusAPI(writer http.ResponseWriter, request *http.Request) {
	ctx, cancel := context.WithTimeout(request.Context(), statusTimeout)
	defer cancel()

	servers := proxy.queryStatuses(ctx, apiStatusProtocol, false) // no ping delay for the HTTP API

	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")

	if err := json.NewEncoder(writer).Encode(proxy.buildAPIStatus(servers)); err != nil {
		proxy.logger.Printf("write http status: %v", err)
	}
}

func (proxy *Proxy) buildAPIStatus(servers map[string]backendStatus) apiStatusResponse {
	status := apiStatusResponse{
		Max:     servers[proxy.login.name].Players.Max,
		Players: []Player{},
		Servers: make(map[string]apiServer, len(servers)),
	}

	for _, server := range servers {
		players := server.Players.Sample
		if players == nil {
			players = []Player{}
		}

		entry := apiServer{
			Online:      server.Online,
			Version:     server.Version.Name,
			Protocol:    server.Version.Protocol,
			OnlineCount: server.Players.Online,
			MaxCount:    server.Players.Max,
			Players:     players,
		}

		if !server.Online {
			entry.Error = proxy.config.Messages.StatusUnavailable
		}

		status.Servers[server.Name] = entry

		if server.Online {
			status.Online += server.Players.Online
			status.Players = append(status.Players, players...)
		}
	}

	sortPlayers(status.Players)

	return status
}
