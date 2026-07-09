package feeder

import (
	"github.com/jatis/webrtc-broadcaster/internal/rtp"
)

const (
	// Default MTU for RTP payload (standard Ethernet with IP/UDP/RTP headers).
	mtuSize = 1400

	// Payload types.
	ptH264 = 96  // dynamic PT for H.264
	ptAAC  = 97  // dynamic PT for AAC (MPEG4-generic)
)

// Packetizer takes raw media samples and returns RTP packets.
type Packetizer struct {
	ssrc   uint32
	seq    uint16
	pt     uint8
}

// NewPacketizer creates a packetizer for the given payload type and SSRC.
func NewPacketizer(pt uint8, ssrc uint32) *Packetizer {
	return &Packetizer{
		ssrc: ssrc,
		seq:  0,
		pt:   pt,
	}
}

// PacketizeH264 takes one or more NAL units (AnnexB format with start codes)
// and returns RTP packets. Handles single-NAL and FU-A fragmentation.
func (p *Packetizer) PacketizeH264(sample []byte, timestamp uint32, _ bool) [][]byte {
	// Parse NAL units from AnnexB byte stream.
	nalUnits := parseNALUs(sample)
	if len(nalUnits) == 0 {
		return nil
	}

	var packets [][]byte

	for i, nal := range nalUnits {
		isLastNAL := i == len(nalUnits)-1
		if len(nal) <= mtuSize {
			// Single NAL unit packet. Marker only on the last NAL of the frame.
			pkt := p.buildSingleNAL(nal, timestamp, isLastNAL)
			packets = append(packets, pkt)
			continue
		}

		// FU-A fragmentation: split NAL into MTU-sized fragments.
		nalHeader := nal[0]
		nalData := nal[1:] // NAL payload after the header byte
		nalType := nalHeader & 0x1F

		fragments := splitIntoFragments(nalData, mtuSize-2) // 2 bytes for FU indicator + FU header
		for j, frag := range fragments {
			isStart := j == 0
			isEnd := j == len(fragments)-1

			pkt := p.buildFUA(nalType, nalHeader, frag, timestamp, isStart, isEnd, isLastNAL && isEnd)
			packets = append(packets, pkt)
		}
	}

	return packets
}

// PacketizeAAC takes an AAC frame (ADTS or raw) and returns a single RTP packet.
// Uses MPEG4-generic framing: just put the AAC frame(s) as payload.
// Works with ADTS or raw AAC-LC frames.
func (p *Packetizer) PacketizeAAC(sample []byte, timestamp uint32, marker bool) [][]byte {
	// Remove ADTS header if present, keep raw AAC frame.
	var payload []byte
	if len(sample) >= 7 && sample[0] == 0xFF && (sample[1]&0xF0) == 0xF0 {
		// ADTS header present. Strip it and keep the raw AAC frame data.
		// ADTS frame length is at bytes 3-5.
		frameLen := (int(sample[3])&0x03)<<11 | int(sample[4])<<3 | (int(sample[5])>>5)&0x07
		if frameLen >= 7 && frameLen <= len(sample) {
			// AU-header (2 bytes) + raw AAC data.
			rawData := sample[7:frameLen]
			// MPEG4-generic: AU-header with AU-length (in bits)
			payload = make([]byte, 2+len(rawData))
			auLength := len(rawData) * 8 // bits
			payload[0] = byte(auLength >> 8)
			payload[1] = byte(auLength & 0xFF)
			copy(payload[2:], rawData)
		} else {
			payload = sample
		}
	} else {
		// Assume raw AAC.
		auLength := len(sample) * 8 // bits
		payload = make([]byte, 2+len(sample))
		payload[0] = byte(auLength >> 8)
		payload[1] = byte(auLength & 0xFF)
		copy(payload[2:], sample)
	}

	pkt := p.buildPacket(payload, timestamp, marker, ptAAC)
	return [][]byte{pkt}
}

// buildSingleNAL creates an RTP packet for a NAL unit that fits in one MTU.
func (p *Packetizer) buildSingleNAL(nal []byte, timestamp uint32, marker bool) []byte {
	return p.buildPacket(nal, timestamp, marker, ptH264)
}

// buildFUA creates a fragmented NAL unit (FU-A) RTP packet.
func (p *Packetizer) buildFUA(nalType byte, nalHeader byte, frag []byte, timestamp uint32, isStart, isEnd, marker bool) []byte {
	// FU indicator byte: F=0, NRI=nalHeader>>5, Type=28 (FU-A)
	fuIndicator := (nalHeader & 0xE0) | 28

	// FU header: S/E/R/Type
	fuHeader := byte(nalType)
	if isStart {
		fuHeader |= 0x80 // set Start bit
	}
	if isEnd {
		fuHeader |= 0x40 // set End bit
	}

	payload := make([]byte, 2+len(frag))
	payload[0] = fuIndicator
	payload[1] = fuHeader
	copy(payload[2:], frag)

	return p.buildPacket(payload, timestamp, marker, ptH264)
}

// buildPacket constructs the full RTP packet (12-byte header + payload).
func (p *Packetizer) buildPacket(payload []byte, timestamp uint32, marker bool, pt uint8) []byte {
	seq := p.nextSeq()
	buf := make([]byte, 12+len(payload))
	rtp.BuildRTPHeader(buf[:12], pt, p.ssrc, seq, timestamp, marker)
	copy(buf[12:], payload)
	return buf
}

func (p *Packetizer) nextSeq() uint16 {
	s := p.seq
	p.seq++
	return s
}

// parseNALUs parses H.264 AnnexB byte stream into individual NAL units
// (without the start code prefix).
func parseNALUs(data []byte) [][]byte {
	var nalus [][]byte
	i := 0
	for i < len(data) {
		// Find start code.
		startCodeLen := 0
		if i+3 < len(data) && data[i] == 0 && data[i+1] == 0 && data[i+2] == 0 && data[i+3] == 1 {
			startCodeLen = 4
		} else if i+2 < len(data) && data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			startCodeLen = 3
		} else {
			i++
			continue
		}
		nalStart := i + startCodeLen
		// Find next start code.
		found := false
		for j := nalStart; j < len(data); j++ {
			if j+3 < len(data) && data[j] == 0 && data[j+1] == 0 && data[j+2] == 0 && data[j+3] == 1 {
				nalus = append(nalus, data[nalStart:j])
				i = j
				found = true
				break
			}
			if j+2 < len(data) && data[j] == 0 && data[j+1] == 0 && data[j+2] == 1 {
				nalus = append(nalus, data[nalStart:j])
				i = j
				found = true
				break
			}
		}
		if !found {
			// Last NAL in the buffer.
			nalus = append(nalus, data[nalStart:])
			break
		}
	}
	return nalus
}

// splitIntoFragments splits data into chunks of at most fragSize bytes.
func splitIntoFragments(data []byte, fragSize int) [][]byte {
	var fragments [][]byte
	for len(data) > 0 {
		size := fragSize
		if len(data) < size {
			size = len(data)
		}
		frag := make([]byte, size)
		copy(frag, data[:size])
		fragments = append(fragments, frag)
		data = data[size:]
	}
	return fragments
}

// ResetSeq resets the sequence number (useful when looping).
func (p *Packetizer) ResetSeq() {
	p.seq = 0
}
