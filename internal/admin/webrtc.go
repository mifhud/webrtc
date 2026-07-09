package admin

import (
	"fmt"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// Constants for track payload types.
const (
	VideoPayloadType = 96 // H.264
	AudioPayloadType = 111 // Opus
)

// Global tracks are created once at startup and persist across all source
// switches and user reconnections.
var (
	globalVideoTrack *webrtc.TrackLocalStaticSample
	globalAudioTrack *webrtc.TrackLocalStaticSample
	trackOnce        sync.Once
	trackInitErr     error
)

// GetOrCreateTracks returns the global persistent video and audio tracks.
// They are created exactly once at startup.
func GetOrCreateTracks() (*webrtc.TrackLocalStaticSample, *webrtc.TrackLocalStaticSample, error) {
	trackOnce.Do(func() {
		var err error
		globalVideoTrack, err = webrtc.NewTrackLocalStaticSample(
			webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypeH264,
				ClockRate: 90000,
				SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=4d001f",
			},
			"video",
			"video",
		)
		if err != nil {
			trackInitErr = fmt.Errorf("create video track: %w", err)
			return
		}

		globalAudioTrack, err = webrtc.NewTrackLocalStaticSample(
			webrtc.RTPCodecCapability{
				MimeType:  webrtc.MimeTypeOpus,
				ClockRate: 48000,
				Channels:  2,
			},
			"audio",
			"audio",
		)
		if err != nil {
			trackInitErr = fmt.Errorf("create audio track: %w", err)
			return
		}
	})
	return globalVideoTrack, globalAudioTrack, trackInitErr
}

// peerConnectionSession holds a user's WebRTC session.
type peerConnectionSession struct {
	pc *webrtc.PeerConnection
}

var (
	sessions   = make(map[string]*peerConnectionSession)
	sessionsMu sync.Mutex
)

// CreatePeerConnection creates a new PeerConnection with the global tracks
// added, sets the remote description (offer), creates an answer, and
// sets the local description. Waits for ICE gathering to complete.
func CreatePeerConnection(sessionID string, offer webrtc.SessionDescription) (*webrtc.SessionDescription, error) {
	videoTrack, audioTrack, err := GetOrCreateTracks()
	if err != nil {
		return nil, fmt.Errorf("get tracks: %w", err)
	}

	config := webrtc.Configuration{
		ICEServers: []webrtc.ICEServer{
			{URLs: []string{"stun:stun.l.google.com:19302"}},
		},
	}

	pc, err := webrtc.NewPeerConnection(config)
	if err != nil {
		return nil, fmt.Errorf("create peer connection: %w", err)
	}

	// Add the persistent tracks
	if _, err = pc.AddTrack(videoTrack); err != nil {
		pc.Close()
		return nil, fmt.Errorf("add video track: %w", err)
	}
	if _, err = pc.AddTrack(audioTrack); err != nil {
		pc.Close()
		return nil, fmt.Errorf("add audio track: %w", err)
	}

	// Set remote description (offer from browser)
	if err = pc.SetRemoteDescription(offer); err != nil {
		pc.Close()
		return nil, fmt.Errorf("set remote description: %w", err)
	}

	// Create answer
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		pc.Close()
		return nil, fmt.Errorf("create answer: %w", err)
	}

	// Set local description (answer)
	if err = pc.SetLocalDescription(answer); err != nil {
		pc.Close()
		return nil, fmt.Errorf("set local description: %w", err)
	}

	// Wait for ICE gathering to complete so the answer includes candidates.
	gatherComplete := webrtc.GatheringCompletePromise(pc)
	select {
	case <-gatherComplete:
	case <-time.After(5 * time.Second):
		// Continue with whatever candidates we have.
	}

	// Get the updated local description with gathered candidates.
	answerWithCandidates := *pc.LocalDescription()

	// Store session
	sessionsMu.Lock()
	if old, ok := sessions[sessionID]; ok {
		old.pc.Close()
	}
	sessions[sessionID] = &peerConnectionSession{pc: pc}
	sessionsMu.Unlock()

	return &answerWithCandidates, nil
}

// WriteSample writes a media sample to the appropriate global track.
func WriteSample(kind string, sample media.Sample) error {
	videoTrack, audioTrack, err := GetOrCreateTracks()
	if err != nil {
		return err
	}
	switch kind {
	case "video":
		return videoTrack.WriteSample(sample)
	case "audio":
		return audioTrack.WriteSample(sample)
	default:
		return fmt.Errorf("unknown track kind: %s", kind)
	}
}
