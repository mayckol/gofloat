package dto

import (
	"encoding/base64"
	"strings"
	"time"

	z "github.com/Oudwins/zog"
	"github.com/google/uuid"
)

// uuidRule checks an id the client sends, in a path or a body.
func uuidRule() *z.StringSchema[string] {
	return z.String().Required(z.Message("is required")).UUID(z.Message("must be a UUID"))
}

// idPathSchema checks the {id} of a path such as /vessels/{id} or /cargoes/{id}.
var idPathSchema = z.Struct(z.Shape{"ID": uuidRule()})

// pageCursor is the sort key of the last row of a page, created_at and id, in URL-safe base64.
func pageCursor(createdAt time.Time, id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString([]byte(createdAt.Format(time.RFC3339Nano) + "_" + id.String()))
}

// keyOfCursor returns the key cursor holds. The empty cursor, the first page, holds the zero key.
func keyOfCursor(cursor string) (time.Time, uuid.UUID, bool) {
	if cursor == "" {
		return time.Time{}, uuid.Nil, true
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return time.Time{}, uuid.Nil, false
	}
	createdAt, id, found := strings.Cut(string(raw), "_")
	at, timeErr := time.Parse(time.RFC3339Nano, createdAt)
	parsedID, idErr := uuid.Parse(id)
	if !found || timeErr != nil || idErr != nil {
		return time.Time{}, uuid.Nil, false
	}
	return at, parsedID, true
}
