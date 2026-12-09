package entity

import (
	"regexp"
	"time"

	"github.com/google/uuid"
)

type LogisticsSiteKind string

const (
	LogisticsSiteKindSeaport   LogisticsSiteKind = "seaport"
	LogisticsSiteKindAirport   LogisticsSiteKind = "airport"
	LogisticsSiteKindTerminal  LogisticsSiteKind = "terminal"
	LogisticsSiteKindWarehouse LogisticsSiteKind = "warehouse"
	LogisticsSiteKindDepot     LogisticsSiteKind = "depot"
	LogisticsSiteKindMessage                     = "must be seaport, airport, terminal, warehouse or depot"
)

func (k LogisticsSiteKind) Valid() bool {
	switch k {
	case LogisticsSiteKindSeaport, LogisticsSiteKindAirport, LogisticsSiteKindTerminal, LogisticsSiteKindWarehouse, LogisticsSiteKindDepot:
		return true
	default:
		return false
	}
}

var logisticsSiteCodePattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{2,15}$`)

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
