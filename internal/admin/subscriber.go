package admin

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jatis/webrtc-broadcaster/internal/rtp"
)

// RTPPacket wraps a raw RTP packet with parsed header fields.
type RTPPacket struct {
	Data    []byte
	Payload []byte
	PT      uint8
	SSRC    uint32
	Seq     uint16
	TS      uint32
	Marker  bool
}

// RTPSubscriber manages receiving RTP packets from Service Broadcaster.
type RTPSubscriber struct {
	sbAddr    string
	ssrc      uint32
	localPort int
	conn      *net.UDPConn
	packets   chan *RTPPacket
	closed    atomic.Bool
	closeCh   chan struct{}
	wg        sync.WaitGroup
	mu        sync.Mutex
}

// Subscribe opens a UDP listener and registers with Service Broadcaster to
// receive RTP packets for the given SSRC.
func Subscribe(sbAddr string, ssrc uint32, localPort int) (*RTPSubscriber, error) {
	addr := &net.UDPAddr{
		IP:   net.ParseIP("127.0.0.1"),
		Port: localPort,
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen UDP on %d: %w", localPort, err)
	}

	sub := &RTPSubscriber{
		sbAddr:    sbAddr,
		ssrc:      ssrc,
		localPort: localPort,
		conn:      conn,
		packets:   make(chan *RTPPacket, 512),
		closeCh:   make(chan struct{}),
	}

	// Register with SB
	if err := sub.registerSB(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("register with SB: %w", err)
	}

	// Start receiving goroutine
	sub.wg.Add(1)
	go sub.receiveLoop()

	return sub, nil
}

// registerSB calls the Service Broadcaster HTTP API to subscribe to the stream.
func (s *RTPSubscriber) registerSB() error {
	url := fmt.Sprintf("http://%s/subscribe?ssrc=%d&port=%d&addr=127.0.0.1", s.sbAddr, s.ssrc, s.localPort)
	resp, err := http.Post(url, "application/json", bytes.NewReader(nil))
	if err != nil {
		return fmt.Errorf("POST %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("SB subscribe returned %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// Packets returns a read-only channel of RTP packets.
func (s *RTPSubscriber) Packets() <-chan *RTPPacket {
	return s.packets
}

// Unsubscribe deregisters from Service Broadcaster and closes the UDP listener.
func (s *RTPSubscriber) Unsubscribe() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.closed.CompareAndSwap(false, true) {
		return nil // already closed
	}
	close(s.closeCh)

	// Deregister with SB
	url := fmt.Sprintf("http://%s/unsubscribe?ssrc=%d&port=%d&addr=127.0.0.1", s.sbAddr, s.ssrc, s.localPort)
	resp, err := http.Post(url, "application/json", bytes.NewReader(nil))
	if err != nil {
		// Log but don't fail — we still want to close the socket
		fmt.Printf("Warning: SB unsubscribe failed: %v\n", err)
	}
	if resp != nil {
		resp.Body.Close()
	}

	// Close the UDP connection
	if s.conn != nil {
		s.conn.Close()
	}

	s.wg.Wait()
	return nil
}

// receiveLoop reads UDP packets and pushes them to the channel.
func (s *RTPSubscriber) receiveLoop() {
	defer s.wg.Done()
	buf := make([]byte, 1500) // MTU-sized buffer

	for {
		select {
		case <-s.closeCh:
			return
		default:
		}

		s.conn.SetReadDeadline(time.Time{}) // no deadline (blocking read)
		n, _, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			if s.closed.Load() {
				return
			}
			continue
		}

		if n < 12 {
			continue // too short for RTP header
		}

		pkt := &RTPPacket{
			Data:    append([]byte{}, buf[:n]...),
			PT:      rtp.ParsePayloadType(buf[:n]),
			SSRC:    rtp.ParseSSRC(buf[:n]),
			Seq:     rtp.ParseSequenceNumber(buf[:n]),
			TS:      parseTimestamp(buf[:n]),
			Marker:  (buf[1] & 0x80) != 0,
			Payload: append([]byte{}, buf[12:n]...),
		}

		select {
		case s.packets <- pkt:
		case <-s.closeCh:
			return
		default:
			// Drop packet if channel is full (backpressure)
		}
	}
}

// parseTimestamp extracts the timestamp from an RTP packet (bytes[4:8]).
func parseTimestamp(packet []byte) uint32 {
	if len(packet) < 8 {
		return 0
	}
	return uint32(packet[4])<<24 | uint32(packet[5])<<16 | uint32(packet[6])<<8 | uint32(packet[7])
}

