package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// marineTTL is how long one answer of the Open-Meteo Marine API is reused for the same spot.
const marineTTL = 5 * time.Minute

// seaState is the current sea at a spot. A nil value means the API has none there (on land, say).
type seaState struct {
	WaveHeight    *float64 `json:"wave_height"`
	WaveDirection *float64 `json:"wave_direction"`
	Time          string   `json:"time"`
}

type marineEntry struct {
	state seaState
	at    time.Time
}

// marine reads the sea state from the free Open-Meteo Marine API (no key), with a short timeout and a
// cache per spot rounded to two decimals (about 1 km).
type marine struct {
	baseURL string
	http    *http.Client

	mu    sync.Mutex
	cache map[string]marineEntry
}

func newMarine(baseURL string, client *http.Client) *marine {
	return &marine{baseURL: baseURL, http: client, cache: map[string]marineEntry{}}
}

// current returns the sea state at lat, lng. An error means it is unavailable.
func (m *marine) current(ctx context.Context, lat, lng float64) (seaState, error) {
	lat, lng = math.Round(lat*100)/100, math.Round(lng*100)/100
	key := strconv.FormatFloat(lat, 'f', 2, 64) + "," + strconv.FormatFloat(lng, 'f', 2, 64)
	m.mu.Lock()
	entry, found := m.cache[key]
	m.mu.Unlock()
	if found && time.Since(entry.at) < marineTTL {
		return entry.state, nil
	}

	query := url.Values{
		"latitude":  {strconv.FormatFloat(lat, 'f', 2, 64)},
		"longitude": {strconv.FormatFloat(lng, 'f', 2, 64)},
		"current":   {"wave_height,wave_direction"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/v1/marine?"+query.Encode(), nil)
	if err != nil {
		return seaState{}, fmt.Errorf("build marine request: %w", err)
	}
	resp, err := m.http.Do(req)
	if err != nil {
		return seaState{}, fmt.Errorf("get marine: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return seaState{}, fmt.Errorf("marine answered %d", resp.StatusCode)
	}
	var answer struct {
		Current seaState `json:"current"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return seaState{}, fmt.Errorf("decode marine: %w", err)
	}
	m.mu.Lock()
	m.cache[key] = marineEntry{state: answer.Current, at: time.Now()}
	m.mu.Unlock()
	return answer.Current, nil
}
