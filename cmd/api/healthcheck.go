package main

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// healthcheck asks the api at baseURL whether it is alive. It returns nil only when /livez
// answers 200 within 2 s.
func healthcheck(ctx context.Context, baseURL string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/livez", nil)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("get /livez: %w", err)
	}
	if err := resp.Body.Close(); err != nil {
		return fmt.Errorf("close the /livez response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("/livez answered %d, want %d", resp.StatusCode, http.StatusOK)
	}
	return nil
}
