package feeder

import (
	"fmt"
	"io"
	"net/http"
)

const sbRegisterPort = "8080"

// SBRegister sends an HTTP request to the Service Broadcaster to register
// a stream. This lets the SB know the stream name for its /streams API.
// The SB registration endpoint is http://{sb}:8080/register?ssrc=X&name=Y&codec=Z
func SBRegister(sbAddr string, ssrc uint32, name, codec string) error {
	url := fmt.Sprintf("http://%s:%s/register?ssrc=%d&name=%s&codec=%s",
		sbAddr, sbRegisterPort, ssrc, name, codec)

	resp, err := http.Get(url)
	if err != nil {
		return fmt.Errorf("register with SB: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("SB register returned %d: %s", resp.StatusCode, string(body))
	}
	return nil
}
