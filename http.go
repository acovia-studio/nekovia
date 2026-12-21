package main

import (
	"context"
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

	body, err := proxy.statusResponse(ctx, statusCacheKey{api: true})

	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")

	if err != nil {
		proxy.logger.Printf("write http status: %v", err)
		return
	}

	if err := writeAll(writer, body); err != nil {
		proxy.logger.Printf("write http status: %v", err)
	}
}

func (proxy *Proxy) buildAPIStatus(servers map[string]backendStatus) apiStatusResponse {
	summary := proxy.aggregateStatus(servers, false)

	status := apiStatusResponse{
		Online:  summary.online,
		Max:     summary.max,
		Players: summary.players,
		Servers: make(map[string]apiServer, len(servers)),
	}

	for name, server := range servers {
		entry := apiServer{
			Online:      server.Online,
			Version:     server.Version.Name,
			Protocol:    server.Version.Protocol,
			OnlineCount: server.Players.Online,
			MaxCount:    server.Players.Max,
			Players:     nonNilPlayers(server.Players.Sample),
		}

		if !server.Online {
			entry.Error = proxy.config.Messages.StatusUnavailable
		}

		status.Servers[name] = entry
	}

	return status
}
