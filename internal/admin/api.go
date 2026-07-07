package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
)

// Admin manages source switching and tracks the current bridge state.
type Admin struct {
	SBAddr string
	RTPPort int

	mu            sync.Mutex
	currentBridge context.CancelFunc
	currentSub    *RTPSubscriber
	currentSSRC   uint32
}

// StreamListResponse matches the Service Broadcaster's /streams response.
type StreamListResponse struct {
	Streams []StreamInfo `json:"streams"`
}

// StreamInfo describes a stream from the Service Broadcaster.
type StreamInfo struct {
	SSRC  uint32 `json:"ssrc"`
	Name  string `json:"name"`
	Codec string `json:"codec"`
	Addr  string `json:"addr"`
}

// StatusResponse is returned by GET /status.
type StatusResponse struct {
	CurrentSSRC uint32 `json:"current_ssrc"`
	Active      bool   `json:"active"`
}

// SwitchRequest is the body for POST /switch.
type SwitchRequest struct {
	SSRC uint32 `json:"ssrc"`
}

// SwitchResponse is the body for POST /switch response.
type SwitchResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

// HandleSources returns the list of available streams from Service Broadcaster.
func (a *Admin) HandleSources(w http.ResponseWriter, r *http.Request) {
	url := fmt.Sprintf("http://%s/streams", a.SBAddr)
	resp, err := http.Get(url)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to fetch streams: %v", err), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, fmt.Sprintf("failed to read response: %v", err), http.StatusInternalServerError)
		return
	}

	// Check if response is a single object with "streams" array or a plain array
	var list StreamListResponse
	if err := json.Unmarshal(body, &list); err == nil && len(list.Streams) > 0 {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(list)
		return
	}

	// Try as plain array
	var arr []StreamInfo
	if err := json.Unmarshal(body, &arr); err == nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]interface{}{"streams": arr})
		return
	}

	// Return raw response
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}

// HandleSwitch switches the active RTP stream source.
func (a *Admin) HandleSwitch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req SwitchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(SwitchResponse{Success: false, Error: "invalid JSON body"})
		return
	}

	if err := a.SwitchSource(req.SSRC); err != nil {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(SwitchResponse{Success: false, Error: err.Error()})
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(SwitchResponse{Success: true, Message: fmt.Sprintf("switched to SSRC %d", req.SSRC)})
}

// HandleStatus returns the current source information.
func (a *Admin) HandleStatus(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	ssrc := a.currentSSRC
	active := a.currentSub != nil
	a.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(StatusResponse{
		CurrentSSRC: ssrc,
		Active:      active,
	})
}

// SwitchSource switches to a new SSRC. It cancels current bridge,
// unsubscribes, subscribes to the new SSRC, and starts a new bridge.
func (a *Admin) SwitchSource(ssrc uint32) error {
	videoTrack, audioTrack, err := GetOrCreateTracks()
	if err != nil {
		return fmt.Errorf("get tracks: %w", err)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	// Cancel current bridge
	if a.currentBridge != nil {
		a.currentBridge()
	}

	// Unsubscribe current subscriber
	if a.currentSub != nil {
		if err := a.currentSub.Unsubscribe(); err != nil {
			log.Printf("Warning: error unsubscribing: %v", err)
		}
	}

	// Subscribe to new SSRC
	sub, err := Subscribe(a.SBAddr, ssrc, a.RTPPort)
	if err != nil {
		// Reset state
		a.currentSub = nil
		a.currentSSRC = 0
		return fmt.Errorf("subscribe to SSRC %d: %w", ssrc, err)
	}

	// Start bridge with cancellable context
	ctx, cancel := context.WithCancel(context.Background())
	a.currentBridge = cancel
	a.currentSub = sub
	a.currentSSRC = ssrc

	go func() {
		if err := StartBridge(ctx, videoTrack, audioTrack, sub); err != nil && err != context.Canceled {
			log.Printf("Bridge stopped: %v", err)
		}
	}()

	log.Printf("Switched to SSRC %d", ssrc)
	return nil
}
