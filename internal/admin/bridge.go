package admin

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// H.264 NAL unit type constants.
const (
	NALTypeIDR  = 5  // Coded slice of an IDR picture
	NALTypeSEI  = 6  // Supplemental enhancement information
	NALTypeSPS  = 7  // Sequence parameter set
	NALTypePPS  = 8  // Picture parameter set
	NALTypeFUA  = 28 // FU-A fragmentation unit
	NALTypeSTAP = 24 // STAP-A aggregation packet
)

// Bridge handles forwarding RTP packets to WebRTC tracks,
// with FU-A reassembly, access-unit grouping, and keyframe-aware bridging.
type Bridge struct {
	videoTrack *webrtc.TrackLocalStaticSample
	audioTrack *webrtc.TrackLocalStaticSample
	sub        *RTPSubscriber

	// FU-A reassembly state
	fuaBuffer     []byte
	fuaSeqStart   uint16
	fuaCollecting bool
	fuaMu         sync.Mutex

	// Access unit accumulation: groups NALs belonging to the same video frame.
	// Flushed when RTP timestamp changes or marker bit is set.
	auBuffer    []byte
	auTimestamp uint32

	// Keyframe tracking
	seenKeyframe bool

	// Timestamp tracking for duration calculation
	lastVideoTS uint32
	lastAudioTS uint32
}

// StartBridge begins forwarding RTP packets from the subscriber to the
// WebRTC tracks. It blocks until the context is cancelled.
func StartBridge(ctx context.Context, videoTrack, audioTrack *webrtc.TrackLocalStaticSample, sub *RTPSubscriber) error {
	b := &Bridge{
		videoTrack: videoTrack,
		audioTrack: audioTrack,
		sub:        sub,
		fuaBuffer:  make([]byte, 0, 1500),
	}

	return b.run(ctx)
}

func (b *Bridge) run(ctx context.Context) error {
	packets := b.sub.Packets()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case pkt, ok := <-packets:
			if !ok {
				return fmt.Errorf("subscriber channel closed")
			}
			b.handlePacket(pkt)
		}
	}
}

func (b *Bridge) handlePacket(pkt *RTPPacket) {
	switch pkt.PT {
	case VideoPayloadType:
		b.handleVideo(pkt)
	case AudioPayloadType:
		b.handleAudio(pkt)
	}
}

func (b *Bridge) handleVideo(pkt *RTPPacket) {
	if len(pkt.Payload) < 1 {
		return
	}

	nalType := pkt.Payload[0] & 0x1F

	switch {
	case nalType == NALTypeFUA:
		// FU-A fragmentation handling
		b.handleFUA(pkt)
		return

	case nalType == NALTypeSTAP:
		// STAP-A aggregation — can unpack but for now skip
		return

	default:
		// Single NAL unit packet.
		// Allow SPS, PPS, and IDR through even before keyframe; other types need keyframe.
		if !b.seenKeyframe && nalType != NALTypeIDR && nalType != NALTypeSPS && nalType != NALTypePPS {
			return
		}
		if nalType == NALTypeIDR {
			b.seenKeyframe = true
		}

		// Access unit accumulation: flush if timestamp changed.
		b.accumulateNAL(pkt.Payload, pkt.TS, pkt.Marker)
	}
}

// accumulateNAL appends a NAL unit (without start code) to the current access
// unit buffer. If the RTP timestamp has changed, the previous access unit is
// flushed first. The access unit is also flushed when marker is set.
func (b *Bridge) accumulateNAL(nalPayload []byte, ts uint32, marker bool) {
	// If timestamp changed from the current access unit, flush the previous one.
	if len(b.auBuffer) > 0 && ts != b.auTimestamp {
		b.flushAccessUnit()
	}

	// Append NAL with Annex B start code.
	b.auBuffer = append(b.auBuffer, []byte{0x00, 0x00, 0x00, 0x01}...)
	b.auBuffer = append(b.auBuffer, nalPayload...)
	b.auTimestamp = ts

	// Flush on marker (end of access unit) or if buffer gets too large.
	if marker || len(b.auBuffer) > 512*1024 {
		b.flushAccessUnit()
	}
}

// flushAccessUnit writes the accumulated access unit as a single WebRTC sample.
func (b *Bridge) flushAccessUnit() {
	if len(b.auBuffer) == 0 {
		return
	}
	dur := b.calcVideoDuration(b.auTimestamp)
	auCopy := make([]byte, len(b.auBuffer))
	copy(auCopy, b.auBuffer)
	b.videoTrack.WriteSample(media.Sample{
		Data:     auCopy,
		Duration: dur,
	})
	b.auBuffer = b.auBuffer[:0]
}

func (b *Bridge) handleFUA(pkt *RTPPacket) {
	if len(pkt.Payload) < 2 {
		return
	}

	fuIndicator := pkt.Payload[0]
	fuHeader := pkt.Payload[1]
	nalTypeFU := fuHeader & 0x1F
	startBit := (fuHeader >> 7) & 0x1
	endBit := (fuHeader >> 6) & 0x1

	// Reconstructed NAL header: NRI from FU indicator + type from FU header
	nalHeader := (fuIndicator & 0xE0) | nalTypeFU

	fragmentPayload := pkt.Payload[2:] // FU indicator and header omitted

	b.fuaMu.Lock()
	defer b.fuaMu.Unlock()

	if startBit == 1 {
		// Start of FU-A — begin accumulating
		b.fuaBuffer = b.fuaBuffer[:0]
		b.fuaBuffer = append(b.fuaBuffer, nalHeader)
		b.fuaBuffer = append(b.fuaBuffer, fragmentPayload...)
		b.fuaCollecting = true
		b.fuaSeqStart = pkt.Seq
	} else if b.fuaCollecting {
		// Continue accumulation — check for seq gap
		if !isSequential(b.fuaSeqStart, pkt.Seq, len(b.fuaBuffer) > 0) {
			// Packet loss or out of order — discard
			b.fuaCollecting = false
			b.fuaBuffer = b.fuaBuffer[:0]
			return
		}
		b.fuaBuffer = append(b.fuaBuffer, fragmentPayload...)
		b.fuaSeqStart = pkt.Seq

		if endBit == 1 {
			// End of FU-A — reconstruct and accumulate.
			if !b.seenKeyframe && nalTypeFU != NALTypeIDR && nalTypeFU != NALTypeSPS && nalTypeFU != NALTypePPS {
				b.fuaCollecting = false
				b.fuaBuffer = b.fuaBuffer[:0]
				return
			}
			if nalTypeFU == NALTypeIDR {
				b.seenKeyframe = true
			}

			// Accumulate reconstructed NAL into the access unit.
			b.accumulateNAL(b.fuaBuffer, pkt.TS, pkt.Marker)
			b.fuaCollecting = false
			b.fuaBuffer = b.fuaBuffer[:0]
		}
	}
}

func (b *Bridge) handleAudio(pkt *RTPPacket) {
	// Opus audio — direct write
	dur := b.calcAudioDuration(pkt.TS)
	b.audioTrack.WriteSample(media.Sample{
		Data:     pkt.Payload,
		Duration: dur,
	})
}

// calcVideoDuration returns the duration since the last video frame.
// Uses the RTP timestamp (90kHz clock for H.264).
// Detects PTS wrap-around (e.g. feeder loop) and falls back to a default duration.
func (b *Bridge) calcVideoDuration(ts uint32) time.Duration {
	if b.lastVideoTS == 0 {
		b.lastVideoTS = ts
		return time.Second / 30 // default 30fps on first frame
	}
	delta := ts - b.lastVideoTS
	// Detect unreasonable delta: more than 5 seconds worth of ticks at 90kHz
	// indicates a PTS reset (feeder loop or source switch).
	if delta > 450000 {
		// Treat as a fresh stream: reset timestamps and keyframe flag.
		b.lastVideoTS = ts
		b.seenKeyframe = false
		return time.Second / 30
	}
	b.lastVideoTS = ts
	return time.Duration(delta) * time.Second / 90000
}

// calcAudioDuration returns the duration since the last audio packet.
// Uses the RTP timestamp (48kHz clock for Opus).
func (b *Bridge) calcAudioDuration(ts uint32) time.Duration {
	if b.lastAudioTS == 0 {
		b.lastAudioTS = ts
		return time.Second / 50 // default 20ms
	}
	delta := ts - b.lastAudioTS
	b.lastAudioTS = ts
	return time.Duration(delta) * time.Second / 48000
}

// isSequential checks if the current sequence number follows the previous one,
// accounting for 16-bit wrap-around and feeder loop resets.
func isSequential(prev, curr uint16, hasData bool) bool {
	if !hasData {
		return true
	}
	diff := int16(curr - prev)
	// Normal sequential: diff is a small positive number (1 to 100, allowing reordering).
	// Large negative diff (> -1000) means the feeder looped and reset sequences;
	// treat this as a valid reset, not packet loss.
	if diff > 0 && diff <= 100 {
		return true
	}
	if diff < -1000 {
		return true // sequence reset (feeder loop or source switch)
	}
	return false
}

// ResetBridgeState clears the bridge state (FU-A buffer, keyframe flag, timestamps).
var ResetBridgeState = func(b *Bridge) {
	b.fuaMu.Lock()
	defer b.fuaMu.Unlock()
	b.fuaBuffer = b.fuaBuffer[:0]
	b.fuaCollecting = false
	b.auBuffer = b.auBuffer[:0]
	b.auTimestamp = 0
	b.seenKeyframe = false
	b.lastVideoTS = 0
	b.lastAudioTS = 0
}
