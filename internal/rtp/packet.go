// Package rtp provides shared RTP utilities used by all services.
package rtp

import (
	"encoding/binary"
	"net"
)

// Default SB ports (matches ARCHITECTURE_OPTIONS.md).
const (
	DefaultVideoPort = 10010
	DefaultAudioPort = 10011
)

// StreamInfo represents a stream registered in Service Broadcaster.
type StreamInfo struct {
	SSRC  uint32 `json:"ssrc"`
	Name  string `json:"name"`
	Codec string `json:"codec"`
	Addr  string `json:"addr"`
}

// ParseSSRC extracts the SSRC from an RTP packet (bytes[8:12], big-endian).
func ParseSSRC(packet []byte) uint32 {
	if len(packet) < 12 {
		return 0
	}
	return binary.BigEndian.Uint32(packet[8:12])
}

// ParsePayloadType extracts the PT from an RTP packet (7 bits at byte 1).
func ParsePayloadType(packet []byte) uint8 {
	if len(packet) < 2 {
		return 0
	}
	return packet[1] & 0x7F
}

// ParseSequenceNumber extracts the sequence number from an RTP packet.
func ParseSequenceNumber(packet []byte) uint16 {
	if len(packet) < 4 {
		return 0
	}
	return binary.BigEndian.Uint16(packet[2:4])
}

// BuildRTPHeader writes a 12-byte RTP header into buf.
// Returns the number of header bytes written (always 12).
func BuildRTPHeader(buf []byte, payloadType uint8, ssrc uint32, seq uint16, timestamp uint32, marker bool) int {
	buf[0] = 0x80 // version=2
	if marker {
		buf[1] = payloadType | 0x80
	} else {
		buf[1] = payloadType & 0x7F
	}
	binary.BigEndian.PutUint16(buf[2:4], seq)
	binary.BigEndian.PutUint32(buf[4:8], timestamp)
	binary.BigEndian.PutUint32(buf[8:12], ssrc)
	return 12
}

// ResolveUDPAddr resolves a UDP address, with fallback to default port.
func ResolveUDPAddr(host string, defaultPort int) (*net.UDPAddr, error) {
	addr := host
	if _, _, err := net.SplitHostPort(host); err != nil {
		addr = net.JoinHostPort(host, itoa(defaultPort))
	}
	return net.ResolveUDPAddr("udp", addr)
}

func itoa(i int) string { return formatInt(int64(i)) }

// Local implementation to avoid importing fmt in this shared tiny package.
func formatInt(i int64) string {
	if i == 0 {
		return "0"
	}
	neg := false
	if i < 0 {
		neg = true
		i = -i
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte(i%10) + '0'
		i /= 10
	}
	if neg {
		pos--
		buf[pos] = '-'
	}
	return string(buf[pos:])
}
