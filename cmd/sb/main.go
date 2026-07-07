// Command sb is the Service Broadcaster — the central RTP relay hub.
//
// It listens on two UDP ports (video + audio) for incoming RTP streams,
// maintains a registry of active streams, and forwards packets to
// subscribers registered via its HTTP API.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jatis/webrtc-broadcaster/internal/sb"
)

func main() {
	addr := flag.String("addr", "192.168.18.22", "Listen address")
	videoPort := flag.Int("video-port", 10010, "Video RTP port")
	audioPort := flag.Int("audio-port", 10011, "Audio RTP port")
	apiPort := flag.Int("api-port", 8080, "HTTP API port")
	flag.Parse()

	videoAddr := netJoinHostPort(*addr, *videoPort)
	audioAddr := netJoinHostPort(*addr, *audioPort)

	// Create and start the SB server.
	server, err := sb.New(videoAddr, audioAddr)
	if err != nil {
		log.Fatalf("Failed to create SB server: %v", err)
	}

	if err := server.Start(); err != nil {
		log.Fatalf("Failed to start SB server: %v", err)
	}
	log.Printf("SB listening on video=%s audio=%s", videoAddr, audioAddr)

	// Start the HTTP API server.
	apiAddr := netJoinHostPort(*addr, *apiPort)
	httpServer := &http.Server{
		Addr:    apiAddr,
		Handler: sb.NewHTTPServer(server).Handler(),
	}

	go func() {
		log.Printf("SB API listening on %s", apiAddr)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP API error: %v", err)
		}
	}()

	// Wait for SIGINT or SIGTERM.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	sig := <-sigCh
	log.Printf("Received signal %v, shutting down...", sig)

	// Graceful shutdown.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP API shutdown error: %v", err)
	}
	server.Shutdown()
	log.Println("SB shut down cleanly")
}

// netJoinHostPort joins host and port into a "host:port" string.
func netJoinHostPort(host string, port int) string {
	return host + ":" + itoa(port)
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	neg := false
	if i < 0 {
		neg = true
		i = -i
	}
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
