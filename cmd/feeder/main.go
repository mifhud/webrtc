// Command feeder reads MP4 files, encodes them to RTP, and sends to the
// Service Broadcaster.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/jatis/webrtc-broadcaster/internal/feeder"
)

func main() {
	var (
		sbAddr    = flag.String("sb", "192.168.18.22", "Service Broadcaster address")
		videoPort = flag.Int("video-port", 10010, "SB video RTP port")
		audioPort = flag.Int("audio-port", 10011, "SB audio RTP port")
		filePath  = flag.String("file", "", "path to MP4 file (required)")
		ssrcStr   = flag.String("ssrc", "0x1001", "SSRC for this feed (hex or decimal)")
		loop      = flag.Bool("loop", true, "loop the video on EOF")
		apiPort   = flag.Int("api-port", 8081, "HTTP control API port")
	)
	flag.Parse()

	if *filePath == "" {
		fmt.Fprintln(os.Stderr, "Error: --file is required")
		flag.Usage()
		os.Exit(1)
	}

	ssrc := parseSSRC(*ssrcStr)

	ctrl := feeder.NewController(*sbAddr, *videoPort, *audioPort, *apiPort, *loop)

	// Auto-start with the provided file.
	if err := ctrl.Start(*filePath, ssrc); err != nil {
		log.Fatalf("Failed to start feeder: %v", err)
	}

	// Serve HTTP control API (blocking).
	log.Fatal(ctrl.ServeHTTP())
}

// parseSSRC parses an SSRC value which can be hex (0x...) or decimal.
func parseSSRC(s string) uint32 {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		n, err := strconv.ParseUint(s[2:], 16, 32)
		if err != nil {
			log.Fatalf("Invalid SSRC (hex): %s", s)
		}
		return uint32(n)
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		log.Fatalf("Invalid SSRC (decimal): %s", s)
	}
	return uint32(n)
}
