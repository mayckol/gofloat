package entity

import (
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/pkg/apperr"
)

type LogisticsSiteKind string

const (
	LogisticsSiteKindSeaport   LogisticsSiteKind = "seaport"
	LogisticsSiteKindAirport   LogisticsSiteKind = "airport"
	LogisticsSiteKindTerminal  LogisticsSiteKind = "terminal"
	LogisticsSiteKindWarehouse LogisticsSiteKind = "warehouse"
	LogisticsSiteKindDepot     LogisticsSiteKind = "depot"
)

func (k LogisticsSiteKind) Valid() bool {
	switch k {
	case LogisticsSiteKindSeaport, LogisticsSiteKindAirport, LogisticsSiteKindTerminal, LogisticsSiteKindWarehouse, LogisticsSiteKindDepot:
		return true
	default:
		return false
	}
}

var (
	logisticsSiteCodePattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{2,15}$`)
	unlocodePattern          = regexp.MustCompile(`^[A-Z]{2}[A-Z2-9]{3}$`)
)

func ValidLogisticsSiteCode(code string) bool {
	return logisticsSiteCodePattern.MatchString(code)
}

// LogisticsSite represents a named site in the logistics catalog and its current audit state.
type LogisticsSite struct {
	Code          string
	Unlocode      *string
	Name          string
	Kind          LogisticsSiteKind
	Latitude      float64
	Longitude     float64
	OwnerClientID *uuid.UUID
	Version       int32
	CreatedAt     time.Time
	UpdatedAt     time.Time
	CreatedBy     uuid.UUID
	UpdatedBy     uuid.UUID
	DeactivatedAt *time.Time
	DeactivatedBy *uuid.UUID
}

type NewLogisticsSite struct {
	Code          string
	Unlocode      *string
	Name          string
	Kind          LogisticsSiteKind
	Latitude      float64
	Longitude     float64
	OwnerClientID *uuid.UUID
}

// LogisticsSitePatch changes only the supplied fields.
type LogisticsSitePatch struct {
	Name      *string
	Kind      *LogisticsSiteKind
	Latitude  *float64
	Longitude *float64
}

// LogisticsSiteFilter holds the decoded list position and maximum number of rows to fetch.
type LogisticsSiteFilter struct {
	Kind            LogisticsSiteKind
	IncludeInactive bool
	AfterCode       string
	Limit           int32
}

func (p NewLogisticsSite) Validate() error {
	fields := LogisticsSitePatch{&p.Name, &p.Kind, &p.Latitude, &p.Longitude}.invalidFields()
	if !ValidLogisticsSiteCode(p.Code) {
		fields = append(fields, apperr.FieldError{Field: "code", Message: "must be 3 to 16 uppercase letters, digits or hyphens and begin with a letter or digit"})
	} else if p.OwnerClientID == nil && !unlocodePattern.MatchString(p.Code) {
		fields = append(fields, apperr.FieldError{Field: "code", Message: "must be a valid UN/LOCODE for a public site"})
	}
	if p.Unlocode != nil && !unlocodePattern.MatchString(*p.Unlocode) {
		fields = append(fields, apperr.FieldError{Field: "unlocode", Message: "must be a valid UN/LOCODE"})
	} else if p.Unlocode != nil && p.OwnerClientID == nil && *p.Unlocode != p.Code {
		fields = append(fields, apperr.FieldError{Field: "unlocode", Message: "must match the code for a public site"})
	}
	return logisticsSiteFieldErrors(fields)
}

func (p LogisticsSitePatch) Validate() error {
	return logisticsSiteFieldErrors(p.invalidFields())
}

func (p LogisticsSitePatch) invalidFields() []apperr.FieldError {
	var fields []apperr.FieldError
	if p.Name != nil && !validLogisticsSiteName(*p.Name) {
		fields = append(fields, apperr.FieldError{Field: "name", Message: "must be nonblank text of at most 200 characters"})
	}
	if p.Kind != nil && !p.Kind.Valid() {
		fields = append(fields, apperr.FieldError{Field: "kind", Message: "must be seaport, airport, terminal, warehouse or depot"})
	}
	if p.Latitude != nil && !validCoordinate(*p.Latitude, 90) {
		fields = append(fields, apperr.FieldError{Field: "latitude", Message: "must be between -90 and 90 with at most six decimal places"})
	}
	if p.Longitude != nil && !validCoordinate(*p.Longitude, 180) {
		fields = append(fields, apperr.FieldError{Field: "longitude", Message: "must be between -180 and 180 with at most six decimal places"})
	}
	return fields
}

func validLogisticsSiteName(name string) bool {
	return utf8.RuneCountInString(name) <= 200 && strings.TrimSpace(name) != "" && !strings.ContainsRune(name, 0)
}

func validCoordinate(value, bound float64) bool {
	return math.Abs(value) <= bound && math.Round(value*1e6)/1e6 == value
}

func logisticsSiteFieldErrors(fields []apperr.FieldError) error {
	if len(fields) == 0 {
		return nil
	}
	return &apperr.Error{Kind: apperr.ErrValidation, Code: "validation.failed", Detail: "One or more fields are invalid.", Fields: fields}
}
