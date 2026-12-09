package repository

import (
	"context"

	"github.com/google/uuid"

	"github.com/mayckol/gofloat/internal/entity"
)

// LogisticsSitesRepository provides persistence for the logistics site catalog.
type LogisticsSitesRepository interface {
	GetVisible(context.Context, entity.Principal, string, bool) (entity.LogisticsSite, error)
	LockVisible(context.Context, entity.Principal, string) (entity.LogisticsSite, error)
	ListVisible(context.Context, entity.Principal, entity.LogisticsSiteFilter) ([]entity.LogisticsSite, error)
	Insert(context.Context, entity.NewLogisticsSite, uuid.UUID) (entity.LogisticsSite, error)
	Lock(context.Context, string) (entity.LogisticsSite, error)
	Update(context.Context, entity.LogisticsSite, uuid.UUID) (entity.LogisticsSite, error)
	SetActive(context.Context, string, int32, bool, uuid.UUID) (entity.LogisticsSite, error)
}
