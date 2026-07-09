// Package feeder provides MP4 demuxing, RTP packetization, and streaming.
package feeder

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

// StreamKind indicates video or audio.
type StreamKind int

const (
	StreamVideo StreamKind = iota
	StreamAudio
)

// StreamInfo describes one elementary stream from the MP4 file.
type StreamInfo struct {
	Kind       StreamKind
	Codec      string // "h264" or "aac"
	Timescale  int    // e.g. 90000 for video, 48000 for audio
	FrameCount int
	DurationUs int64 // total duration in microseconds
	SampleRate int   // audio only
	Channels   int   // audio only
	Width      int   // video only
	Height     int   // video only
	FrameRate  float64
}

// MediaSample holds one decoded sample (NAL unit or AAC frame).
type MediaSample struct {
	Data []byte
	PTS  uint32 // RTP timestamp (scaled to clock rate)
}

// Demuxer reads an MP4 file and produces raw H.264 / AAC samples.
type Demuxer struct {
	filePath     string
	VideoStream  *StreamInfo
	AudioStream  *StreamInfo
}

// NewDemuxer probes the MP4 file and returns a ready Demuxer.
func NewDemuxer(filePath string) (*Demuxer, error) {
	d := &Demuxer{filePath: filePath}
	if err := d.probe(); err != nil {
		return nil, fmt.Errorf("probe: %w", err)
	}
	return d, nil
}

// ffprobeStream is the JSON structure from ffprobe -show_streams.
type ffprobeStream struct {
	Index       int    `json:"index"`
	CodecType   string `json:"codec_type"`
	CodecName   string `json:"codec_name"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	RFrameRate  string `json:"r_frame_rate"`
	AvgFrameRate string `json:"avg_frame_rate"`
	SampleRate  string `json:"sample_rate"`
	Channels    int    `json:"channels"`
	Duration    string `json:"duration"`
	NbFrames    string `json:"nb_frames"`
	TimeBase    string `json:"time_base"`
}

type ffprobeOutput struct {
	Streams []ffprobeStream `json:"streams"`
}

func (d *Demuxer) probe() error {
	cmd := exec.Command("ffprobe", "-v", "quiet",
		"-print_format", "json",
		"-show_streams",
		d.filePath)
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("ffprobe: %w", err)
	}
	var res ffprobeOutput
	if err := json.Unmarshal(out, &res); err != nil {
		return fmt.Errorf("parse ffprobe output: %w", err)
	}
	for _, s := range res.Streams {
		switch s.CodecType {
		case "video":
			if d.VideoStream != nil {
				continue
			}
			fps := parseFraction(s.AvgFrameRate)
			if fps == 0 {
				fps = parseFraction(s.RFrameRate)
			}
			dur := parseDuration(s.Duration)
			nb := parseInt(s.NbFrames)
			d.VideoStream = &StreamInfo{
				Kind:       StreamVideo,
				Codec:      s.CodecName,
				Timescale:  90000, // RTP standard for video
				FrameCount: nb,
				DurationUs: dur,
				Width:      s.Width,
				Height:     s.Height,
				FrameRate:  fps,
			}
		case "audio":
			if d.AudioStream != nil {
				continue
			}
			sr := parseInt(s.SampleRate)
			if sr == 0 {
				sr = 48000
			}
			dur := parseDuration(s.Duration)
			nb := parseInt(s.NbFrames)
			d.AudioStream = &StreamInfo{
				Kind:       StreamAudio,
				Codec:      s.CodecName,
				Timescale:  sr,
				FrameCount: nb,
				DurationUs: dur,
				SampleRate: sr,
				Channels:   s.Channels,
			}
		}
	}
	if d.VideoStream == nil {
		return fmt.Errorf("no video track found in %s", d.filePath)
	}
	return nil
}

// ReadVideoSamples returns a channel that delivers H.264 AnnexB NAL units.
// The caller must close doneCh to abort reading.
func (d *Demuxer) ReadVideoSamples(doneCh <-chan struct{}) (<-chan MediaSample, error) {
	return d.readSamples(doneCh,
		"h264",
		[]string{"-c:v", "copy", "-bsf:v", "h264_mp4toannexb", "-f", "h264"},
		d.VideoStream,
	)
}

// ReadAudioSamples returns a channel that delivers AAC frames (ADTS).
// The caller must close doneCh to abort reading.
func (d *Demuxer) ReadAudioSamples(doneCh <-chan struct{}) (<-chan MediaSample, error) {
	return d.readSamples(doneCh,
		"aac",
		[]string{"-c:a", "copy", "-f", "adts"},
		d.AudioStream,
	)
}

// readSamples spawns ffmpeg to extract raw bitstream and parses it into samples.
func (d *Demuxer) readSamples(doneCh <-chan struct{}, codec string, extraArgs []string, stream *StreamInfo) (<-chan MediaSample, error) {
	if stream == nil {
		return nil, fmt.Errorf("no %s stream available", codec)
	}
	args := []string{"-i", d.filePath}
	args = append(args, extraArgs...)
	args = append(args, "pipe:1")

	ch := make(chan MediaSample, 100)
	go func() {
		defer close(ch)

		// Calculate sample duration in RTP clock units.
		var sampleDuration uint32
		if stream.FrameRate > 0 && stream.Timescale > 0 {
			sampleDuration = uint32(float64(stream.Timescale) / stream.FrameRate)
		} else if stream.FrameCount > 0 && stream.DurationUs > 0 {
			// frames per microsecond -> RTP units per frame
			sampleDuration = uint32(uint64(stream.Timescale) * uint64(stream.DurationUs) / uint64(stream.FrameCount) / 1000000)
		}
		if sampleDuration == 0 {
			sampleDuration = uint32(stream.Timescale / 30) // fallback 30fps
		}

		for {
			select {
			case <-doneCh:
				return
			default:
			}

			cmd := exec.Command("ffmpeg", args...)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				return
			}
			if err := cmd.Start(); err != nil {
				return
			}

			var pts uint32
			var ptsAssigned bool // tracks whether first frame PTS has been emitted
			reader := bufio.NewReaderSize(stdout, 256*1024)
			// Buffer for accumulating H.264 data across reads.
			buf := make([]byte, 0, 512*1024)
			readBuf := make([]byte, 64*1024)

			// Access unit accumulator: groups NAL units belonging to the same video frame.
			var accessUnit []byte
			var hasVCL bool // true if current access unit already contains a VCL NAL

			streamDone := false
			for !streamDone {
				select {
				case <-doneCh:
					cmd.Process.Kill()
					cmd.Wait()
					return
				default:
				}

				n, err := reader.Read(readBuf)
				if err != nil {
					if err == io.EOF {
						streamDone = true
						break
					}
					return
				}
				buf = append(buf, readBuf[:n]...)

				// Extract complete NAL units / ADTS frames from the buffer.
				for {
					if len(buf) < 4 {
						break
					}

					if codec == "h264" {
						// Find start code (0x00000001).
						nalStart := findH264StartCode(buf)
						if nalStart < 0 {
							break // need more data
						}
						if nalStart > 0 {
							// Data before this start code belongs to the previous NAL.
							// But we already emitted it. Drop it.
							buf = buf[nalStart:]
							continue
						}
						// Determine NAL unit type from header byte (after 4-byte start code).
						var nalType byte
						if len(buf) > 4 {
							nalType = buf[4] & 0x1F
						}
						// VCL NAL units are types 1-5 (non-IDR slices + IDR).
						isVCL := nalType >= 1 && nalType <= 5

						// Find the next start code.
						nextStart := findH264StartCode(buf[4:])
						if nextStart < 0 {
							// No next start code found yet; might need more data.
							// If buffer is getting large, flush what we have.
							if len(buf) > 256*1024 {
								accessUnit = append(accessUnit, buf...)
								buf = buf[:0]
								if !ptsAssigned {
									// Emit accumulated access unit as one frame.
									au := make([]byte, len(accessUnit))
									copy(au, accessUnit)
									ch <- MediaSample{Data: au, PTS: pts}
									pts += sampleDuration
									ptsAssigned = true
								} else {
									// Flush with current PTS (no increment — partial frame).
									au := make([]byte, len(accessUnit))
									copy(au, accessUnit)
									ch <- MediaSample{Data: au, PTS: pts}
								}
								accessUnit = accessUnit[:0]
								hasVCL = false
							}
							break
						}
						nextStart += 4 // adjust for the slice offset
						nalLen := nextStart

						nalData := make([]byte, nalLen)
						copy(nalData, buf[:nalLen])

						// If this is a VCL NAL and we already have VCL data in the
						// accumulator, flush the accumulated access unit as a complete frame.
						if isVCL && hasVCL {
							au := make([]byte, len(accessUnit))
							copy(au, accessUnit)
							ch <- MediaSample{Data: au, PTS: pts}
							pts += sampleDuration
							ptsAssigned = true
							accessUnit = accessUnit[:0]
							hasVCL = false
						}

						// Append NAL to current access unit.
						if isVCL {
							hasVCL = true
						}
						accessUnit = append(accessUnit, nalData...)

						// Remove processed data.
						buf = buf[nalLen:]
					} else {
						// AAC ADTS: frame header is 7 bytes, length in header.
						if len(buf) < 7 {
							break
						}
						if buf[0] != 0xFF || (buf[1]&0xF0) != 0xF0 {
							// Not a valid ADTS sync word; skip byte.
							buf = buf[1:]
							continue
						}
						// ADTS frame length is 13 bits spread across bytes 3,4,5.
						frameLen := (int(buf[3])&0x03)<<11 | int(buf[4])<<3 | (int(buf[5])>>5)&0x07
						if frameLen < 7 {
							buf = buf[1:]
							continue
						}
						if len(buf) < frameLen {
							break // need more data
						}

						sample := make([]byte, frameLen)
						copy(sample, buf[:frameLen])
						ch <- MediaSample{Data: sample, PTS: pts}
						if sampleDuration == 0 {
							// AAC frame is typically 1024 samples at the sample rate.
							pts += 1024
						} else {
							pts += sampleDuration
						}
						buf = buf[frameLen:]
					}
				}
			}

			// Flush remaining data: append any leftover buffer to the access unit
			// accumulator and emit the final access unit.
			if len(buf) > 0 {
				accessUnit = append(accessUnit, buf...)
			}
			if len(accessUnit) > 0 {
				au := make([]byte, len(accessUnit))
				copy(au, accessUnit)
				ch <- MediaSample{Data: au, PTS: pts}
			}

			cmd.Wait()
		}
	}()
	return ch, nil
}

// findH264StartCode looks for the 4-byte H.264 start code 0x00000001 in buf.
// Returns the index of the first byte of the start code, or -1 if not found.
func findH264StartCode(buf []byte) int {
	for i := 0; i <= len(buf)-4; i++ {
		if buf[i] == 0 && buf[i+1] == 0 && buf[i+2] == 0 && buf[i+3] == 1 {
			return i
		}
	}
	return -1
}

// --- helper parsers ---

func parseFraction(s string) float64 {
	parts := strings.Split(s, "/")
	if len(parts) != 2 {
		return 0
	}
	num := parseInt(parts[0])
	den := parseInt(parts[1])
	if den == 0 {
		return 0
	}
	return float64(num) / float64(den)
}

func parseDuration(s string) int64 {
	if s == "" || s == "N/A" {
		return 0
	}
	// Try parsing as seconds (float).
	f, err := strconv.ParseFloat(s, 64)
	if err == nil {
		return int64(f * 1_000_000)
	}
	return 0
}

func parseInt(s string) int {
	if s == "" || s == "N/A" {
		return 0
	}
	n, _ := strconv.Atoi(s)
	return n
}
