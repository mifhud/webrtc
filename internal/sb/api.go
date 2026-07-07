package sb

import (
	"encoding/json"
	"net"
	"net/http"
	"strconv"
)

// streamInfo is the JSON representation of a stream exposed via the API.
type streamInfo struct {
	SSRC  uint32 `json:"ssrc"`
	Name  string `json:"name"`
	Codec string `json:"codec"`
	Addr  string `json:"addr"`
	Pkts  uint64 `json:"packets"`
}

// HTTPServer wraps an SBServer with HTTP handler methods.
type HTTPServer struct {
	sb *SBServer
}

// NewHTTPServer creates an HTTP API wrapper around the SBServer.
func NewHTTPServer(sb *SBServer) *HTTPServer {
	return &HTTPServer{sb: sb}
}

// Handler returns the http.Handler for the SB API.
func (h *HTTPServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", h.handleHealth)
	mux.HandleFunc("/streams", h.handleStreams)
	mux.HandleFunc("/subscribe", h.handleSubscribe)
	mux.HandleFunc("/unsubscribe", h.handleUnsubscribe)
	mux.HandleFunc("/register", h.handleRegister)
	return mux
}

// handleHealth returns {"ok":true}.
func (h *HTTPServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleStreams returns a JSON list of all active streams.
func (h *HTTPServer) handleStreams(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	streams := h.sb.Streams()
	infos := make([]streamInfo, 0, len(streams))
	for ssrc, sess := range streams {
		infos = append(infos, streamInfo{
			SSRC:  ssrc,
			Name:  h.sb.StreamName(ssrc),
			Codec: "H.264", // default; could be extended with PT-based detection
			Addr:  "",      // filled from the feeder if tracked in the future
			Pkts:  sess.PacketCount,
		})
	}
	writeJSON(w, http.StatusOK, infos)
}

// handleSubscribe registers a subscriber for the given SSRC.
// Query params: ssrc (required), port (required), addr (optional, default "127.0.0.1").
func (h *HTTPServer) handleSubscribe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ssrc, destAddr, err := parseSubParams(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	h.sb.Subscribe(ssrc, destAddr)
	writeJSON(w, http.StatusOK, map[string]string{"status": "subscribed"})
}

// handleUnsubscribe removes a subscriber.
func (h *HTTPServer) handleUnsubscribe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ssrc, destAddr, err := parseSubParams(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	h.sb.Unsubscribe(ssrc, destAddr)
	writeJSON(w, http.StatusOK, map[string]string{"status": "unsubscribed"})
}

// handleRegister allows a feeder to name a stream.
// Query params: ssrc (required), name (required).
func (h *HTTPServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ssrcStr := r.URL.Query().Get("ssrc")
	name := r.URL.Query().Get("name")
	if ssrcStr == "" || name == "" {
		http.Error(w, "ssrc and name query parameters required", http.StatusBadRequest)
		return
	}
	ssrc, err := strconv.ParseUint(ssrcStr, 10, 32)
	if err != nil {
		http.Error(w, "invalid ssrc", http.StatusBadRequest)
		return
	}
	h.sb.RegisterStream(uint32(ssrc), name)
	writeJSON(w, http.StatusOK, map[string]string{"status": "registered"})
}

// parseSubParams extracts SSRC and destination address from query parameters.
func parseSubParams(r *http.Request) (uint32, *net.UDPAddr, error) {
	ssrcStr := r.URL.Query().Get("ssrc")
	portStr := r.URL.Query().Get("port")
	addrStr := r.URL.Query().Get("addr")
	if ssrcStr == "" || portStr == "" {
		return 0, nil, errMissingParams
	}
	ssrc, err := strconv.ParseUint(ssrcStr, 10, 32)
	if err != nil {
		return 0, nil, errInvalidSSRC
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return 0, nil, errInvalidPort
	}
	if addrStr == "" {
		addrStr = "127.0.0.1"
	}
	destAddr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(addrStr, strconv.Itoa(port)))
	if err != nil {
		return 0, nil, errInvalidAddr
	}
	return uint32(ssrc), destAddr, nil
}

// Pre-defined errors to avoid allocation on each call.
var (
	errMissingParams = &paramError{"ssrc and port query parameters required"}
	errInvalidSSRC   = &paramError{"invalid ssrc"}
	errInvalidPort   = &paramError{"invalid port"}
	errInvalidAddr   = &paramError{"invalid address"}
)

type paramError struct{ msg string }

func (e *paramError) Error() string { return e.msg }

// writeJSON marshals v and writes it as a JSON response.
func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
