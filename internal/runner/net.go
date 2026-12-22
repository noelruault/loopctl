package runner

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"time"
)

// Cycle-output classification (network/limit/transient recognition) moved to the router library — see classify.go in this package for the forwards, and router/classify.go for the implementation and its corpus.
// What stays here is EXECUTION, not recognition: the live connectivity probe the run loop gates on.

// netProbe is the connectivity seam (bash online()). Production probes the API host over HTTP; tests inject a fake that scripts up/down transitions. Any HTTP response (even 4xx) counts as online — a reply means the host is reachable — matching the bash `curl -s` (no -f) contract.
type netProbe interface {
	online() bool
}

// httpProbe is the live probe: a short-timeout GET to the API host. Any response (or any non-connection error such as a bad TLS/status) means we reached the host = online; only a transport/DNS/connect failure means offline. LOOP_PING_URL overrides the target host, mirroring the bash.
type httpProbe struct{}

func (httpProbe) online() bool {
	url := os.Getenv("LOOP_PING_URL")
	if url == "" {
		url = "https://api.anthropic.com"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return probeNC()
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// Transport failure (DNS/connect/timeout) -> host unreachable. Fall back to a raw TCP probe (the bash `nc` branch) before declaring offline.
		return probeNC()
	}
	resp.Body.Close()
	return true
}

// probeNC is the `nc -z -w4 api.anthropic.com 443` fallback (used when curl/HTTP is unavailable or errored). Absence of nc means we cannot prove offline via this path, so it reports false (offline), matching the bash where a failed nc returns non-zero.
func probeNC() bool {
	nc, err := exec.LookPath("nc")
	if err != nil {
		return false
	}
	return exec.Command(nc, "-z", "-w4", "api.anthropic.com", "443").Run() == nil
}
