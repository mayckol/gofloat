package dto

import (
	"net/http"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/internal/infra/webserver/httpx"
)

// idempotencyKey reads the optional Idempotency-Key of r (Q16): nil without the header. Read it before
// the body, so the hash covers the raw bytes.
func idempotencyKey(r *http.Request) (*entity.IdempotencyKey, error) {
	key, hash, err := httpx.IdempotencyKey(r)
	if err != nil || key == "" {
		return nil, err
	}
	return &entity.IdempotencyKey{Method: r.Method, Path: r.URL.Path, Key: key, RequestHash: hash}, nil
}

var _ Out = AnswerOut{}

// AnswerOut sends an answer the service gave back: the first one, or the stored one a retry replays.
type AnswerOut struct {
	answer entity.Answer
}

// Answered is the answer as the service returned it.
func Answered(a entity.Answer) AnswerOut { return AnswerOut{answer: a} }

func (o AnswerOut) Send(w http.ResponseWriter) error { return httpx.Send(w, o.answer) }
