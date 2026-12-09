package dto

import (
	"net/http"
	"time"

	z "github.com/Oudwins/zog"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/httpx"
	"github.com/mayckol/gofloat/internal/service"
)

var (
	_ In  = (*ReportTrackingIn)(nil)
	_ In  = (*ListHistoryIn)(nil)
	_ Out = HistoryListOut{}
)

// ReportTrackingIn is POST /cargoes/{id}/tracking: where the cargo is now (UC-07), or, with corrects_id
// and a note, the right location of an earlier report (UC-14).
type ReportTrackingIn struct {
	ID         string      `json:"-" zog:"id"`
	Location   *LocationIn `json:"location" zog:"location"`
	Note       *string     `json:"note" zog:"note"`
	Visibility *string     `json:"visibility" zog:"visibility"`
	CorrectsID *string     `json:"corrects_id" zog:"corrects_id"`
	key        *entity.IdempotencyKey
}

var reportTrackingSchema = z.Struct(z.Shape{
	"ID":       uuidRule(),
	"Location": z.Ptr(locationSchema()).NotNil(z.Message("is required")),
	"Note":     z.Ptr(noteRule()),
	"Visibility": z.Ptr(z.String().OneOf(entity.TrackingVisibilities,
		z.Message("must be internal or customer"))),
	"CorrectsID": z.Ptr(z.String().UUID(z.Message("must be a UUID"))),
}).TestFunc(func(value any, _ z.Ctx) bool {
	in, ok := value.(*ReportTrackingIn)
	return !ok || in.CorrectsID == nil || in.Note != nil
}, z.Message("is required on a correction"), z.IssuePath([]string{"note"}))

// Schema implements httpx.RequestBody.
func (in *ReportTrackingIn) Schema() *z.StructSchema { return reportTrackingSchema }

// Parse implements In.
func (in *ReportTrackingIn) Parse(r *http.Request) error {
	in.ID = chi.URLParam(r, "id")
	key, err := idempotencyKey(r)
	if err != nil {
		return err
	}
	in.key = key
	return httpx.Decode(r, in)
}

// Key is the optional Idempotency-Key of the report (Q16), nil without one.
func (in *ReportTrackingIn) Key() *entity.IdempotencyKey { return in.key }

// CargoID is the cargo the report is about. Call it only after Parse succeeded.
func (in *ReportTrackingIn) CargoID() uuid.UUID { return uuid.MustParse(in.ID) }

// Report is what the service writes. Call it only after Parse succeeded.
func (in *ReportTrackingIn) Report() service.TrackingReport {
	report := service.TrackingReport{Location: in.Location.Location(), Note: in.Note}
	if in.Visibility != nil {
		report.Visibility = new(entity.TrackingVisibility(*in.Visibility))
	}
	if in.CorrectsID != nil {
		report.CorrectsID = new(uuid.MustParse(*in.CorrectsID))
	}
	return report
}

// ListHistoryIn is GET /cargoes/{id}/tracking: one page of the history, oldest first.
type ListHistoryIn struct {
	ID     string `zog:"-"`
	Limit  int    `zog:"limit"`
	Cursor string `zog:"cursor"`
}

var listHistorySchema = z.Struct(z.Shape{
	"Limit": z.Int().Default(20).GTE(1, z.Message("must be at least 1")).LTE(100, z.Message("must be at most 100")),
	"Cursor": z.String().TestFunc(func(cursor *string, _ z.Ctx) bool {
		_, _, ok := keyOfCursor(*cursor)
		return ok
	}, z.Message("is not a cursor this API returned")),
})

// Schema implements httpx.RequestBody.
func (in *ListHistoryIn) Schema() *z.StructSchema { return listHistorySchema }

// Parse implements In.
func (in *ListHistoryIn) Parse(r *http.Request) error {
	var path CargoIDIn
	if err := path.Parse(r); err != nil {
		return err
	}
	in.ID = path.ID
	return httpx.ParseQuery(r, in)
}

// CargoID is the cargo whose history is read. Call it only after Parse succeeded.
func (in *ListHistoryIn) CargoID() uuid.UUID { return uuid.MustParse(in.ID) }

// Query is the page to read. Call it only after Parse succeeded.
func (in *ListHistoryIn) Query() service.HistoryListQuery {
	at, id, _ := keyOfCursor(in.Cursor)
	return service.HistoryListQuery{AfterRecordedAt: at, AfterID: id, Limit: in.Limit}
}

// HistoryItemOut is one item of a cargo's history. The customer view (Q34) leaves out the coordinates,
// created_by, corrects_id and corrected_by; an arrival or departure has no status or visibility.
type HistoryItemOut struct {
	ID           uuid.UUID                 `json:"id"`
	Source       entity.TrackingSource     `json:"source"`
	Location     *LocationOut              `json:"location"`
	StatusAtTime entity.CargoStatus        `json:"status_at_time,omitempty"`
	Visibility   entity.TrackingVisibility `json:"visibility,omitempty"`
	Note         *string                   `json:"note"`
	RecordedAt   time.Time                 `json:"recorded_at"`
	VesselID     uuid.UUID                 `json:"vessel_id"`
	CorrectsID   *uuid.UUID                `json:"corrects_id,omitempty"`
	CorrectedBy  *uuid.UUID                `json:"corrected_by,omitempty"`
	CreatedBy    *uuid.UUID                `json:"created_by,omitempty"`
}

// HistoryItem is the answer for item h, which the service already put in the caller's view.
func HistoryItem(h entity.HistoryItem) HistoryItemOut {
	out := HistoryItemOut{
		ID: h.ID, Source: h.Source, StatusAtTime: h.StatusAtTime, Visibility: h.Visibility, Note: h.Note,
		RecordedAt: h.RecordedAt, VesselID: h.VesselID, CorrectsID: h.CorrectsID, CorrectedBy: h.CorrectedBy,
	}
	if h.Location != nil {
		out.Location = new(locationOut(*h.Location))
	}
	if h.CreatedBy != uuid.Nil {
		out.CreatedBy = new(h.CreatedBy)
	}
	return out
}

// Send implements Out: the 201 answer of POST /cargoes/{id}/tracking.
// ReportAnswer is the 201 of a new entry, in the reporter's view, encoded so a retry with its key
// replays it (Q16).
func ReportAnswer(item entity.HistoryItem) (entity.Answer, error) {
	return httpx.Encode(http.StatusCreated, HistoryItem(item), httpx.JSONOptions{})
}

// HistoryListOut is one page of a history: {"data": [...], "next_cursor": "..." | null}.
type HistoryListOut struct {
	Data       []HistoryItemOut `json:"data"`
	NextCursor *string          `json:"next_cursor"`
}

// HistoryList is the answer for page.
func HistoryList(page service.HistoryPage) HistoryListOut {
	out := HistoryListOut{Data: make([]HistoryItemOut, 0, len(page.Items))}
	for _, item := range page.Items {
		out.Data = append(out.Data, HistoryItem(item))
	}
	if page.More {
		out.NextCursor = new(pageCursor(page.LastAt, page.LastID))
	}
	return out
}

// Send implements Out.
func (o HistoryListOut) Send(w http.ResponseWriter) error {
	return httpx.JSON(w, http.StatusOK, o, httpx.JSONOptions{})
}
