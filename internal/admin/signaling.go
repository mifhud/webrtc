package admin

import (
	"encoding/json"
	"log"
	"net/http"

	"github.com/pion/webrtc/v4"
)

// signalingRequest is the JSON body from the browser offer.
type signalingRequest struct {
	SDP string `json:"sdp"`
}

// signalingResponse is the JSON body returned with the answer.
type signalingResponse struct {
	SDP string `json:"sdp"`
}

// HandleOffer handles POST /offer — receives an SDP offer from the browser,
// creates an answer with persistent tracks, and returns the answer SDP.
func HandleOffer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req signalingRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	if req.SDP == "" {
		http.Error(w, "missing sdp field", http.StatusBadRequest)
		return
	}

	// Parse browser offer
	offer := webrtc.SessionDescription{
		Type: webrtc.SDPTypeOffer,
		SDP:  req.SDP,
	}

	// Create answer with persistent tracks
	// Use a simple session ID for now (single user)
	sessionID := "default"
	answer, err := CreatePeerConnection(sessionID, offer)
	if err != nil {
		log.Printf("Error creating peer connection: %v", err)
		http.Error(w, "failed to create answer: "+err.Error(), http.StatusInternalServerError)
		return
	}

	resp := signalingResponse{SDP: answer.SDP}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}
