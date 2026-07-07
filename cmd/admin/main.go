package main

import (
	"flag"
	"fmt"
	"log"
	"net/http"

	"github.com/jatis/webrtc-broadcaster/internal/admin"
)

func main() {
	sbAddr := flag.String("sb", "192.168.18.22", "Service Broadcaster address")
	sbAPIPort := flag.Int("sb-api-port", 8080, "SB HTTP API port")
	httpPort := flag.Int("port", 8000, "Admin HTTP server port")
	rtpPort := flag.Int("rtp-port", 15000, "Local UDP port for receiving RTP from SB")
	flag.Parse()

	// Initialize global tracks at startup
	_, _, err := admin.GetOrCreateTracks()
	if err != nil {
		log.Fatalf("Failed to initialize WebRTC tracks: %v", err)
	}

	// Create admin instance
	adm := &admin.Admin{
		SBAddr:  fmt.Sprintf("%s:%d", *sbAddr, *sbAPIPort),
		RTPPort: *rtpPort,
	}

	// Set up HTTP routes
	mux := http.NewServeMux()

	// API routes
	mux.HandleFunc("/offer", admin.HandleOffer)
	mux.HandleFunc("/sources", adm.HandleSources)
	mux.HandleFunc("/switch", adm.HandleSwitch)
	mux.HandleFunc("/status", adm.HandleStatus)

	// Static file serving
	webFS := admin.WebFS()
	mux.Handle("/admin", http.RedirectHandler("/admin/", http.StatusFound))
	mux.Handle("/admin/", http.StripPrefix("/admin/", http.FileServer(webFS)))
	mux.Handle("/user-broadcast", http.RedirectHandler("/user-broadcast/", http.StatusFound))
	mux.Handle("/user-broadcast/", http.StripPrefix("/user-broadcast/", http.FileServer(webFS)))

	addr := fmt.Sprintf(":%d", *httpPort)
	log.Printf("Admin Broadcaster starting on %s", addr)
	log.Printf("  Service Broadcaster: %s:%d", *sbAddr, *sbAPIPort)
	log.Printf("  RTP port: %d", *rtpPort)
	log.Printf("  Admin UI: http://localhost%s/admin/admin.html", addr)
	log.Printf("  User Broadcast: http://localhost%s/user-broadcast/user.html", addr)

	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
