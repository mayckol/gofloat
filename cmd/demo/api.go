package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/mayckol/gofloat/internal/entity"
)

// apiClient calls the gofloat API through nginx with the demo key of a role. The keys never leave
// this type: they go only into the X-API-Key header of a request to the API.
type apiClient struct {
	baseURL string
	keys    map[entity.Role]string
	http    *http.Client
}

// problem is an error answer of the API. Only these fields reach the page: never the raw body.
type problem struct {
	Status int          `json:"status"`
	Title  string       `json:"title"`
	Code   string       `json:"code"`
	Errors []fieldError `json:"errors"`
}

type fieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (p *problem) Error() string {
	return fmt.Sprintf("api answered %d %s", p.Status, p.Code)
}

// The JSON the demo reads, with only the fields it shows.
type (
	location struct {
		Latitude     *float64 `json:"latitude,omitempty"`
		Longitude    *float64 `json:"longitude,omitempty"`
		FacilityCode *string  `json:"facility_code"`
	}
	facility struct {
		Code      string  `json:"code"`
		Name      string  `json:"name"`
		Kind      string  `json:"kind"`
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
		Owner     *string `json:"owner_client_id"`
		Active    bool    `json:"active"`
		Version   int     `json:"version"`
	}
	vessel struct {
		ID        string     `json:"id"`
		Name      string     `json:"name"`
		Capacity  float64    `json:"capacity_tonnes"`
		Location  *location  `json:"location"`
		Version   int        `json:"version"`
		DeletedAt *time.Time `json:"deleted_at"`
	}
	cargoLocation struct {
		Latitude     float64 `json:"latitude"`
		Longitude    float64 `json:"longitude"`
		FacilityCode *string `json:"facility_code"`
	}
	cargo struct {
		ID          string        `json:"id"`
		Description string        `json:"description"`
		Weight      float64       `json:"weight_tonnes"`
		Status      string        `json:"status"`
		VesselID    string        `json:"vessel_id"`
		Origin      cargoLocation `json:"origin"`
		Destination cargoLocation `json:"destination"`
		Version     int           `json:"version"`
	}
	historyItem struct {
		ID          string    `json:"id"`
		Source      string    `json:"source"`
		Location    *location `json:"location"`
		Status      string    `json:"status_at_time"`
		Visibility  string    `json:"visibility"`
		Note        *string   `json:"note"`
		RecordedAt  time.Time `json:"recorded_at"`
		CorrectedBy string    `json:"corrected_by"`
	}
	page[T any] struct {
		Data       []T     `json:"data"`
		NextCursor *string `json:"next_cursor"`
	}
)

// call is one request to the API.
type call struct {
	method string
	path   string
	body   any
	// version, when set, is sent as If-Match.
	version string
	// idempotencyKey, when set, is sent as Idempotency-Key.
	idempotencyKey string
}

// do sends c with the key of role and decodes a 2xx JSON answer into out (nil for none). Any other
// answer is a *problem.
func (a *apiClient) do(ctx context.Context, role entity.Role, c call, out any) error {
	var body io.Reader
	if c.body != nil {
		encoded, err := json.Marshal(c.body)
		if err != nil {
			return fmt.Errorf("encode %s %s: %w", c.method, c.path, err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, c.method, a.baseURL+"/api/v1"+c.path, body)
	if err != nil {
		return fmt.Errorf("build %s %s: %w", c.method, c.path, err)
	}
	req.Header.Set("X-API-Key", a.keys[role])
	req.Header.Set("Accept", "application/json")
	if c.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.version != "" {
		req.Header.Set("If-Match", strconv.Quote(c.version))
	}
	if c.idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", c.idempotencyKey)
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", c.method, c.path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		return readProblem(resp)
	}
	if out == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s %s: %w", c.method, c.path, err)
	}
	return nil
}

// readProblem keeps the title, code and field errors of a problem+json answer. A body that is not
// one gets the status text, so nothing else of it reaches the page.
func readProblem(resp *http.Response) error {
	p := &problem{}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(p); err != nil || p.Title == "" {
		p = &problem{Title: http.StatusText(resp.StatusCode)}
	}
	p.Status = resp.StatusCode
	return p
}

func (a *apiClient) get(ctx context.Context, role entity.Role, path string, out any) error {
	return a.do(ctx, role, call{method: http.MethodGet, path: path}, out)
}

// facilities reads deactivated facilities too: every role may see them, and a vessel or a history item
// can still be at one, so the map needs its coordinates.
func (a *apiClient) facilities(ctx context.Context, role entity.Role) ([]facility, error) {
	var list page[facility]
	err := a.get(ctx, role, "/facilities?limit=100&include_inactive=true", &list)
	return list.Data, err
}

func (a *apiClient) vessels(ctx context.Context, role entity.Role) ([]vessel, error) {
	var list page[vessel]
	err := a.get(ctx, role, "/vessels?limit=100", &list)
	return list.Data, err
}

func (a *apiClient) cargoes(ctx context.Context, role entity.Role) ([]cargo, error) {
	var list page[cargo]
	err := a.get(ctx, role, "/cargoes?limit=100", &list)
	return list.Data, err
}

// history reads every page of a cargo's history: a page can be short while next_cursor is set (Q43).
func (a *apiClient) history(ctx context.Context, role entity.Role, cargoID string) ([]historyItem, error) {
	var items []historyItem
	cursor := ""
	for {
		var p page[historyItem]
		path := "/cargoes/" + url.PathEscape(cargoID) + "/tracking?limit=100"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		if err := a.get(ctx, role, path, &p); err != nil {
			return nil, err
		}
		items = append(items, p.Data...)
		if p.NextCursor == nil {
			return items, nil
		}
		cursor = *p.NextCursor
	}
}

// asProblem returns the API's problem in err, or a generic one for a failure to reach the API.
func asProblem(err error) *problem {
	if p, ok := errors.AsType[*problem](err); ok {
		return p
	}
	return &problem{Status: http.StatusBadGateway, Title: "The API could not be reached", Code: "demo.api_unreachable"}
}
