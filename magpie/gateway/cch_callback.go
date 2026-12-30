package gateway

import "net/http"

// Share the web listener only with the subscription's authenticated MCP callbacks.
// The model API remains on the launcher's Unix socket.
func (s *Server) WithCCHCallbacks(page http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+claudeMCPPath+"{token}", s.subscription.mcpCall)
	mux.Handle("/", page)
	return mux
}
