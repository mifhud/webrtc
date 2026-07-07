package feeder

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/jatis/webrtc-broadcaster/internal/rtp"
)

// Sender manages UDP connections to the Service Broadcaster for video and audio.
type Sender struct {
	sbAddr        string
	videoPort     int
	audioPort     int
	videoConn     *net.UDPConn
	audioConn     *net.UDPConn
	videoAddr     *net.UDPAddr
	audioAddr     *net.UDPAddr
}

// NewSender creates a Sender but does not connect yet.
func NewSender(sbAddr string, videoPort, audioPort int) *Sender {
	return &Sender{
		sbAddr:    sbAddr,
		videoPort: videoPort,
		audioPort: audioPort,
	}
}

// Connect establishes UDP connections to the Service Broadcaster.
func (s *Sender) Connect() error {
	var err error
	s.videoAddr, err = rtp.ResolveUDPAddr(net.JoinHostPort(s.sbAddr, strconv.Itoa(s.videoPort)), s.videoPort)
	if err != nil {
		return fmt.Errorf("resolve video addr: %w", err)
	}
	s.audioAddr, err = rtp.ResolveUDPAddr(net.JoinHostPort(s.sbAddr, strconv.Itoa(s.audioPort)), s.audioPort)
	if err != nil {
		return fmt.Errorf("resolve audio addr: %w", err)
	}

	s.videoConn, err = net.DialUDP("udp", nil, s.videoAddr)
	if err != nil {
		return fmt.Errorf("dial video: %w", err)
	}
	s.audioConn, err = net.DialUDP("udp", nil, s.audioAddr)
	if err != nil {
		s.videoConn.Close()
		return fmt.Errorf("dial audio: %w", err)
	}
	return nil
}

// Close closes all UDP connections.
func (s *Sender) Close() {
	if s.videoConn != nil {
		s.videoConn.Close()
	}
	if s.audioConn != nil {
		s.audioConn.Close()
	}
}

// SendRTPPackets sends a batch of RTP packets for one frame.
// It rate-paces based on the timestamp difference between consecutive frames
// using the given clock rate (e.g. 90000 for video, sample rate for audio).
func (s *Sender) SendRTPPackets(ctx context.Context, conn *net.UDPConn, packets [][]byte, clockRate uint32) error {
	for _, pkt := range packets {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		_, err := conn.Write(pkt)
		if err != nil {
			return fmt.Errorf("write: %w", err)
		}
	}
	return nil
}

// SendVideo sends video RTP packets with rate pacing.
func (s *Sender) SendVideo(ctx context.Context, videoPacketsCh <-chan VideoFrame) error {
	if s.videoConn == nil {
		return fmt.Errorf("video connection not established")
	}
	var lastTimestamp uint32
	clockRate := uint32(90000)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame, ok := <-videoPacketsCh:
			if !ok {
				return nil
			}
			// Rate pacing: sleep for the duration between frames.
			if lastTimestamp != 0 && frame.Timestamp > lastTimestamp {
				diff := frame.Timestamp - lastTimestamp
				sleepDur := time.Duration(diff) * time.Second / time.Duration(clockRate)
				timer := time.NewTimer(sleepDur)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			}
			lastTimestamp = frame.Timestamp

			for _, pkt := range frame.Packets {
				select {
				case <-ctx.Done():
					return ctx.Err()
				default:
				}
				if _, err := s.videoConn.Write(pkt); err != nil {
					return fmt.Errorf("video write: %w", err)
				}
			}
		}
	}
}

// SendAudio sends audio RTP packets with rate pacing.
func (s *Sender) SendAudio(ctx context.Context, audioPacketsCh <-chan AudioFrame, sampleRate int) error {
	if s.audioConn == nil {
		return fmt.Errorf("audio connection not established")
	}
	var lastTimestamp uint32
	clockRate := uint32(sampleRate)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame, ok := <-audioPacketsCh:
			if !ok {
				return nil
			}
			// Rate pacing for audio.
			if lastTimestamp != 0 && frame.Timestamp > lastTimestamp {
				diff := frame.Timestamp - lastTimestamp
				sleepDur := time.Duration(diff) * time.Second / time.Duration(clockRate)
				timer := time.NewTimer(sleepDur)
				select {
				case <-ctx.Done():
					timer.Stop()
					return ctx.Err()
				case <-timer.C:
				}
			}
			lastTimestamp = frame.Timestamp

			for _, pkt := range frame.Packets {
				select {
				case <-ctx.Done():
					return ctx.Err()
				default:
				}
				if _, err := s.audioConn.Write(pkt); err != nil {
					return fmt.Errorf("audio write: %w", err)
				}
			}
		}
	}
}

// VideoFrame holds a batch of RTP packets for one video frame.
type VideoFrame struct {
	Timestamp uint32
	Packets   [][]byte
}

// AudioFrame holds RTP packets for one audio frame.
type AudioFrame struct {
	Timestamp uint32
	Packets   [][]byte
}
