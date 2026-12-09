package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/httpx"
	"github.com/mayckol/gofloat/internal/service"
)

type cargoEditProbe struct {
	cargoService
	dispatched bool
}

func (s *cargoEditProbe) Edit(context.Context, entity.Principal, uuid.UUID, int64, service.CargoChanges) (entity.Cargo, error) {
	s.dispatched = true
	return entity.Cargo{Version: 2}, nil
}

func TestCargoPatchRejectsUnquotedVersionBeforeEditing(t *testing.T) {
	svc := &cargoEditProbe{}
	router := chi.NewRouter()
	router.Patch("/cargoes/{id}", httpx.Handle(NewCargoes(svc).Edit))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/cargoes/"+uuid.NewString(),
		strings.NewReader(`{"description":"Revised manifest"}`))
	req.Header.Set("If-Match", "1")
	rec := httptest.NewRecorder()

	router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusPreconditionFailed, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"code":"precondition.failed"`)
	assert.Empty(t, rec.Header().Get("ETag"))
	assert.False(t, svc.dispatched, "an invalid conditional header must stop the write")
}
