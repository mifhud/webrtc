// Package sb implements the Service Broadcaster — the central RTP relay hub.
package sb

import (
	"sync"
	"time"
)

// RingBufferSize is the number of recent RTP packets retained for keyframe replay.
const RingBufferSize = 30

// StreamSession tracks a single RTP stream identified by its SSRC.
type StreamSession struct {
	SSRC        uint32
	LastSeen    time.Time
	PacketCount uint64
	RingBuf     *RingBuffer

	mu sync.Mutex
}

// NewStreamSession creates a new StreamSession with a ring buffer.
func NewStreamSession(ssrc uint32) *StreamSession {
	return &StreamSession{
		SSRC:     ssrc,
		LastSeen: time.Now(),
		RingBuf:  NewRingBuffer(RingBufferSize),
	}
}

// AddPacket records a received RTP packet into the session.
func (s *StreamSession) AddPacket(pkt []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LastSeen = time.Now()
	s.PacketCount++
	s.RingBuf.Push(pkt)
}

// RingBuffer is a fixed-size circular buffer of raw RTP packets.
type RingBuffer struct {
	buf  [][]byte
	size int
	pos  int
	full bool
	mu   sync.Mutex
}

// NewRingBuffer creates a ring buffer that holds at most size packets.
func NewRingBuffer(size int) *RingBuffer {
	return &RingBuffer{
		buf:  make([][]byte, size),
		size: size,
	}
}

// Push inserts a copy of data into the ring buffer.
func (rb *RingBuffer) Push(data []byte) {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	clone := make([]byte, len(data))
	copy(clone, data)
	rb.buf[rb.pos] = clone
	rb.pos = (rb.pos + 1) % rb.size
	if rb.pos == 0 {
		rb.full = true
	}
}

// ForEach calls fn once for each stored packet in insertion order.
func (rb *RingBuffer) ForEach(fn func([]byte)) {
	rb.mu.Lock()
	defer rb.mu.Unlock()
	n := rb.size
	if !rb.full {
		n = rb.pos
	}
	start := 0
	if rb.full {
		start = rb.pos
	}
	for i := 0; i < n; i++ {
		idx := (start + i) % rb.size
		if rb.buf[idx] != nil {
			fn(rb.buf[idx])
		}
	}
}
