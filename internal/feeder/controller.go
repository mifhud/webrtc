package feeder

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"sync"
	"time"
)

// Controller orchestrates the media feeder: demuxing, packetizing, sending.
type Controller struct {
	mu          sync.Mutex
	sbAddr      string
	videoPort   int
	audioPort   int
	apiPort     int
	loop        bool

	sender      *Sender
	cancel      context.CancelFunc
	activeFile  string
	activeSSRC  uint32
	startTime   time.Time
	running     bool
	videoStream *StreamInfo
	audioStream *StreamInfo

	// For GET /status
	position time.Duration
}

// NewController creates a new feeder controller.
func NewController(sbAddr string, videoPort, audioPort, apiPort int, loop bool) *Controller {
	return &Controller{
		sbAddr:    sbAddr,
		videoPort: videoPort,
		audioPort: audioPort,
		apiPort:   apiPort,
		loop:      loop,
	}
}

// Start begins feeding the given MP4 file with the given SSRC.
// It registers with SB, demuxes the file, packetizes, and sends via UDP.
func (c *Controller) Start(filePath string, ssrc uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	// Stop any existing feed.
	if c.running {
		c.stopLocked()
	}

	// Open demuxer.
	demuxer, err := NewDemuxer(filePath)
	if err != nil {
		return fmt.Errorf("demuxer: %w", err)
	}

	// Create sender and connect.
	sender := NewSender(c.sbAddr, c.videoPort, c.audioPort)
	if err := sender.Connect(); err != nil {
		return fmt.Errorf("sender connect: %w", err)
	}

	// Register with SB.
	fileName := filepath.Base(filePath)
	if err := SBRegister(c.sbAddr, ssrc, fileName, "H.264"); err != nil {
		log.Printf("WARN: SB registration failed: %v", err)
		// Non-fatal: continue even if registration fails.
	}

	ctx, cancel := context.WithCancel(context.Background())

	c.sender = sender
	c.cancel = cancel
	c.activeFile = filePath
	c.activeSSRC = ssrc
	c.startTime = time.Now()
	c.running = true
	c.videoStream = demuxer.VideoStream
	c.audioStream = demuxer.AudioStream
	c.position = 0

	// Start video and audio sending goroutines.
	go c.feedVideo(ctx, demuxer, ssrc)
	if demuxer.AudioStream != nil {
		go c.feedAudio(ctx, demuxer, ssrc)
	}

	log.Printf("Started feeding %s (SSRC=0x%x)", filePath, ssrc)
	return nil
}

// feedVideo reads video samples, packetizes them, and sends via UDP.
func (c *Controller) feedVideo(ctx context.Context, demuxer *Demuxer, ssrc uint32) {
	videoPkt := NewPacketizer(ptH264, ssrc)
	const clockRate = 90000

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		doneCh := make(chan struct{})
		samplesCh, err := demuxer.ReadVideoSamples(doneCh)
		if err != nil {
			log.Printf("Video read error: %v", err)
			return
		}

		var lastPTS uint32
		for sample := range samplesCh {
			select {
			case <-ctx.Done():
				close(doneCh)
				return
			default:
			}

			packets := videoPkt.PacketizeH264(sample.Data, sample.PTS, true)

			// Rate pacing: sleep for the duration between frames.
			if lastPTS != 0 && sample.PTS > lastPTS {
				diff := sample.PTS - lastPTS
				sleepDur := time.Duration(diff) * time.Second / clockRate
				timer := time.NewTimer(sleepDur)
				select {
				case <-ctx.Done():
					timer.Stop()
					close(doneCh)
					return
				case <-timer.C:
				}
			}
			lastPTS = sample.PTS

			for _, pkt := range packets {
				select {
				case <-ctx.Done():
					close(doneCh)
					return
				default:
				}
				if err := c.sender.SendRTPPackets(ctx, c.sender.videoConn, [][]byte{pkt}, clockRate); err != nil {
					log.Printf("Video send error: %v", err)
					close(doneCh)
					return
				}
			}

			c.mu.Lock()
			c.position = time.Duration(sample.PTS) * time.Second / clockRate
			c.mu.Unlock()
		}
		close(doneCh)

		// EOF reached.
		select {
		case <-ctx.Done():
			return
		default:
		}

		if !c.loop {
			log.Printf("Video EOF (loop=false), stopping")
			return
		}

		log.Printf("Video EOF, looping...")
		videoPkt.ResetSeq()
		// Loop: continue to next iteration which re-reads from the file.
	}
}

// feedAudio reads audio samples, packetizes them, and sends via UDP.
func (c *Controller) feedAudio(ctx context.Context, demuxer *Demuxer, ssrc uint32) {
	audioPkt := NewPacketizer(ptAAC, ssrc)
	sampleRate := 48000
	if demuxer.AudioStream != nil && demuxer.AudioStream.SampleRate > 0 {
		sampleRate = demuxer.AudioStream.SampleRate
	}
	clockRate := uint32(sampleRate)

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		doneCh := make(chan struct{})
		samplesCh, err := demuxer.ReadAudioSamples(doneCh)
		if err != nil {
			log.Printf("Audio read error: %v", err)
			return
		}

		var lastPTS uint32
		for sample := range samplesCh {
			select {
			case <-ctx.Done():
				close(doneCh)
				return
			default:
			}

			packets := audioPkt.PacketizeAAC(sample.Data, sample.PTS, true)

			// Rate pacing.
			if lastPTS != 0 && sample.PTS > lastPTS {
				diff := sample.PTS - lastPTS
				sleepDur := time.Duration(diff) * time.Second / time.Duration(clockRate)
				timer := time.NewTimer(sleepDur)
				select {
				case <-ctx.Done():
					timer.Stop()
					close(doneCh)
					return
				case <-timer.C:
				}
			}
			lastPTS = sample.PTS

			for _, pkt := range packets {
				select {
				case <-ctx.Done():
					close(doneCh)
					return
				default:
				}
				if err := c.sender.SendRTPPackets(ctx, c.sender.audioConn, [][]byte{pkt}, clockRate); err != nil {
					log.Printf("Audio send error: %v", err)
					close(doneCh)
					return
				}
			}
		}
		close(doneCh)

		// EOF reached.
		select {
		case <-ctx.Done():
			return
		default:
		}

		if !c.loop {
			log.Printf("Audio EOF (loop=false), stopping")
			return
		}

		log.Printf("Audio EOF, looping...")
		audioPkt.ResetSeq()
		// Loop.
	}
}

// Stop stops the current feed gracefully.
func (c *Controller) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopLocked()
}

func (c *Controller) stopLocked() {
	if c.cancel != nil {
		c.cancel()
	}
	if c.sender != nil {
		c.sender.Close()
	}
	c.running = false
	log.Printf("Stopped feeding %s", c.activeFile)
}

// Status returns the current status.
func (c *Controller) Status() map[string]interface{} {
	c.mu.Lock()
	defer c.mu.Unlock()

	pos := ""
	if c.position > 0 {
		pos = fmt.Sprintf("%02d:%02d", int(c.position.Seconds())/60, int(c.position.Seconds())%60)
	}

	status := map[string]interface{}{
		"file":     filepath.Base(c.activeFile),
		"ssrc":     c.activeSSRC,
		"position": pos,
		"looping":  c.loop,
		"running":  c.running,
	}
	if c.videoStream != nil {
		status["video_codec"] = c.videoStream.Codec
		status["video_resolution"] = fmt.Sprintf("%dx%d", c.videoStream.Width, c.videoStream.Height)
	}
	if c.audioStream != nil {
		status["audio_codec"] = c.audioStream.Codec
		status["audio_sample_rate"] = c.audioStream.SampleRate
	}
	return status
}

// ServeHTTP starts the HTTP control API server (blocking).
func (c *Controller) ServeHTTP() error {
	mux := http.NewServeMux()
	mux.HandleFunc("/status", c.handleStatus)
	mux.HandleFunc("/start", c.handleStart)
	mux.HandleFunc("/stop", c.handleStop)

	addr := fmt.Sprintf(":%d", c.apiPort)
	log.Printf("HTTP control API listening on %s", addr)
	return http.ListenAndServe(addr, mux)
}

func (c *Controller) handleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(c.Status())
}

func (c *Controller) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	file := r.URL.Query().Get("file")
	if file == "" {
		http.Error(w, "missing file parameter", http.StatusBadRequest)
		return
	}
	ssrcStr := r.URL.Query().Get("ssrc")
	var ssrc uint64
	if ssrcStr != "" {
		fmt.Sscanf(ssrcStr, "%d", &ssrc)
	}
	if ssrc == 0 {
		ssrc = 0x1001
	}

	if err := c.Start(file, uint32(ssrc)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "started", "file": file})
}

func (c *Controller) handleStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	c.Stop()
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "stopped"})
}
