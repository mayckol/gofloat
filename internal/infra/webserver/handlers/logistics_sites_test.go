package handlers_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/infra/webserver/handlers"
	"github.com/mayckol/gofloat/pkg/apperr"
)

func TestLogisticsSiteCreateReportsFieldRulesWithWrongTypes(t *testing.T) {
	const body = `{"code":"ACME-WH01","name":42,"kind":"warehouse","latitude":0,"longitude":181,"unlocode":"USZZ9","owner_client_id":null}`
	handler := handlers.LogisticsSites{}
	rec, _ := handle(t, t.Context(), func(w http.ResponseWriter, r *http.Request) error {
		r.Body = io.NopCloser(strings.NewReader(body))
		return handler.Create(w, r)
	})

	assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
	want := wantProblem(422, "Unprocessable Entity", "validation.failed", "The request body has invalid fields.")
	want["errors"] = fieldErrors(
		"code", "must be a valid UN/LOCODE for a public site",
		"longitude", "must be between -180 and 180 with at most six decimal places",
		"name", "must be a string",
		"unlocode", "must match the code for a public site",
	)
	assert.Equal(t, want, problemBody(t, rec))
}

func TestLogisticsSitesListRejectsInvalidQueryBeforeCallingTheService(t *testing.T) {
	handler := handlers.LogisticsSites{}
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?limit=101&kind=port&cursor=%21", nil)
	err := handler.List(httptest.NewRecorder(), request)

	var problem *apperr.Error
	require.ErrorAs(t, err, &problem)
	require.ErrorIs(t, err, apperr.ErrValidation)
	require.Equal(t, "validation.failed", problem.Code)
	require.Equal(t, []apperr.FieldError{
		{Field: "limit", Message: "must be between 1 and 100"},
		{Field: "kind", Message: "must be seaport, airport, terminal, warehouse or depot"},
		{Field: "cursor", Message: "must be a valid catalog cursor"},
	}, problem.Fields)
}
