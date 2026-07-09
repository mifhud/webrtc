package sb

import (
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/jatis/webrtc-broadcaster/internal/rtp"
)

// subKey uniquely identifies a subscriber by SSRC and destination address.
type subKey struct {
	SSRC uint32
	Addr string // "ip:port"
}

// Subscriber represents a single RTP forwarding destination.
type Subscriber struct {
	Addr *net.UDPAddr
	Conn *net.UDPConn // persistent connection for forwarding
	Pkts chan []byte  // buffered channel of raw RTP packets
	Done chan struct{}
}

// SBServer is the central RTP relay hub.
type SBServer struct {
	mu          sync.RWMutex
	streams     map[uint32]*StreamSession
	subscribers map[subKey]*Subscriber
	streamNames map[uint32]string // SSRC → human-readable name

	videoConn *net.UDPConn
	audioConn *net.UDPConn

	videoAddr *net.UDPAddr
	audioAddr *net.UDPAddr

	stopCh chan struct{}
	wg     sync.WaitGroup
}

// New creates an SBServer configured to listen on the given UDP addresses.
func New(videoAddr, audioAddr string) (*SBServer, error) {
	vAddr, err := net.ResolveUDPAddr("udp", videoAddr)
	if err != nil {
		return nil, err
	}
	aAddr, err := net.ResolveUDPAddr("udp", audioAddr)
	if err != nil {
		return nil, err
	}
	return &SBServer{
		streams:     make(map[uint32]*StreamSession),
		subscribers: make(map[subKey]*Subscriber),
		streamNames: make(map[uint32]string),
		videoAddr:   vAddr,
		audioAddr:   aAddr,
		stopCh:      make(chan struct{}),
	}, nil
}

// Start begins listening on the video and audio UDP ports.
func (s *SBServer) Start() error {
	vConn, err := net.ListenUDP("udp", s.videoAddr)
	if err != nil {
		return err
	}
	s.videoConn = vConn

	aConn, err := net.ListenUDP("udp", s.audioAddr)
	if err != nil {
		vConn.Close()
		return err
	}
	s.audioConn = aConn

	s.wg.Add(2)
	go s.readLoop(s.videoConn)
	go s.readLoop(s.audioConn)
	return nil
}

// Shutdown gracefully stops all listeners and waits for goroutines.
func (s *SBServer) Shutdown() {
	close(s.stopCh)

	if s.videoConn != nil {
		s.videoConn.Close()
	}
	if s.audioConn != nil {
		s.audioConn.Close()
	}

	// Close all subscriber done channels to unblock forward loops.
	s.mu.Lock()
	for _, sub := range s.subscribers {
		close(sub.Done)
		if sub.Conn != nil {
			sub.Conn.Close()
		}
	}
	s.subscribers = nil
	s.mu.Unlock()

	s.wg.Wait()
}

// readLoop reads UDP packets from a single connection and dispatches them.
func (s *SBServer) readLoop(conn *net.UDPConn) {
	defer s.wg.Done()
	buf := make([]byte, 1500)
	for {
		select {
		case <-s.stopCh:
			return
		default:
		}

		if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			return
		}
		n, addr, err := conn.ReadFromUDP(buf)
		if err != nil {
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				continue
			}
			return
		}
		// Copy the packet so the buffer can be reused.
		pkt := make([]byte, n)
		copy(pkt, buf[:n])
		s.handlePacket(pkt, addr)
	}
}

// handlePacket processes one RTP packet: registers the stream if new and forwards
// to all subscribers of that SSRC.
func (s *SBServer) handlePacket(pkt []byte, addr *net.UDPAddr) {
	ssrc := rtp.ParseSSRC(pkt)
	if ssrc == 0 {
		return
	}

	// Get or create stream session.
	s.mu.Lock()
	sess, ok := s.streams[ssrc]
	if !ok {
		sess = NewStreamSession(ssrc)
		s.streams[ssrc] = sess
	}
	s.mu.Unlock()

	sess.AddPacket(pkt)

	// Forward to subscribers of this SSRC.
	s.mu.RLock()
	for k, sub := range s.subscribers {
		if k.SSRC == ssrc {
			select {
			case sub.Pkts <- pkt:
			default:
				// Subscriber too slow — drop packet.
			}
		}
	}
	s.mu.RUnlock()
}

// Subscribe registers a subscriber for the given SSRC and starts forwarding
// RTP packets to the destination address. Old packets from the ring buffer
// are replayed first so the subscriber can catch a keyframe quickly.
func (s *SBServer) Subscribe(ssrc uint32, destAddr *net.UDPAddr) {
	key := subKey{SSRC: ssrc, Addr: destAddr.String()}

	s.mu.Lock()
	if _, ok := s.subscribers[key]; ok {
		s.mu.Unlock()
		return
	}

	sub := &Subscriber{
		Addr: destAddr,
		Pkts: make(chan []byte, 256),
		Done: make(chan struct{}),
	}

	// Establish a persistent UDP connection for forwarding to this subscriber.
	conn, err := net.DialUDP("udp", nil, destAddr)
	if err != nil {
		s.mu.Unlock()
		return // silently skip if we can't dial
	}
	sub.Conn = conn

	s.subscribers[key] = sub

	sess := s.streams[ssrc]
	s.mu.Unlock()

	// Replay ring buffer content so the subscriber gets keyframes quickly.
	// RingBuffer.ForEach holds its own lock.
	if sess != nil && sess.RingBuf != nil {
		sess.RingBuf.ForEach(func(pkt []byte) {
			select {
			case sub.Pkts <- pkt:
			default:
			}
		})
	}

	s.wg.Add(1)
	go s.forwardLoop(sub)
}

// Unsubscribe removes a subscriber and stops its forwarding goroutine.
func (s *SBServer) Unsubscribe(ssrc uint32, destAddr *net.UDPAddr) {
	key := subKey{SSRC: ssrc, Addr: destAddr.String()}

	s.mu.Lock()
	sub, ok := s.subscribers[key]
	if ok {
		delete(s.subscribers, key)
		close(sub.Done)
		// Close the persistent connection.
		if sub.Conn != nil {
			sub.Conn.Close()
		}
	}
	s.mu.Unlock()

	if !ok {
		return
	}
	// Drain remaining packets so the forwardLoop eventually exits.
	go func() {
		for range sub.Pkts {
		}
	}()
}

// forwardLoop reads packets from the subscriber's channel and writes them
// to the subscriber's UDP address via the persistent connection.
func (s *SBServer) forwardLoop(sub *Subscriber) {
	defer s.wg.Done()
	for {
		select {
		case <-sub.Done:
			return
		case pkt, ok := <-sub.Pkts:
			if !ok {
				return
			}
			if sub.Conn != nil {
				if _, err := sub.Conn.Write(pkt); err != nil {
					// Destination unreachable — silently drop.
					continue
				}
			}
		}
	}
}

// Streams returns a snapshot of all active stream sessions.
func (s *SBServer) Streams() map[uint32]*StreamSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m := make(map[uint32]*StreamSession, len(s.streams))
	for k, v := range s.streams {
		m[k] = v
	}
	return m
}

// RegisterStream sets a human-readable name for a given SSRC.
// Used by feeders to label their streams.
func (s *SBServer) RegisterStream(ssrc uint32, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.streamNames[ssrc] = name
}

// StreamName returns the registered name for an SSRC, or a hex default.
func (s *SBServer) StreamName(ssrc uint32) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if name, ok := s.streamNames[ssrc]; ok && name != "" {
		return name
	}
	return fmt.Sprintf("stream_0x%08x", ssrc)
}

// WriteUDP writes a byte slice to a UDP address. Exposed for testing.
var WriteUDP = func(addr *net.UDPAddr, b []byte) (int, error) {
	conn, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	return conn.Write(b)
}
