// Package entity holds the domain types every layer shares.
package entity

import (
	"fmt"

	"github.com/mayckol/gofloat/pkg/apperr"
)

// Permission is one thing an API client may do. Every route requires one (docs/decisions.md).
type Permission string

// The permissions a role can grant.
const (
	PermVesselsRead     Permission = "vessels:read"
	PermCargoesRead     Permission = "cargoes:read"
	PermTrackingRead    Permission = "tracking:read"
	PermFacilitiesRead  Permission = "facilities:read"
	PermVesselsWrite    Permission = "vessels:write"
	PermVesselsLocation Permission = "vessels:location"
	PermVesselsDelete   Permission = "vessels:delete"
	PermCargoesWrite    Permission = "cargoes:write"
	PermCargoesStatus   Permission = "cargoes:status"
	PermTrackingWrite   Permission = "tracking:write"
	PermCargoesAll      Permission = "cargoes:all"
	PermFacilitiesWrite Permission = "facilities:write"
	// PermInternalRead sees what customers do not: other clients' private facilities, exact
	// coordinates and the full history (Q34).
	PermInternalRead Permission = "internal:read"
)

// Role is the one role an API client holds. Its values match the api_role database enum.
type Role string

// The roles an API client can hold.
const (
	RoleViewer     Role = "viewer"
	RoleTracker    Role = "tracker"
	RoleOperator   Role = "operator"
	RoleFleetAdmin Role = "fleet_admin"
	RoleAdmin      Role = "admin"
)

var readPermissions = []Permission{PermVesselsRead, PermCargoesRead, PermTrackingRead, PermFacilitiesRead}

// rolePermissions is the table of docs/decisions.md, "Roles and permissions".
var rolePermissions = map[Role]map[Permission]bool{
	RoleViewer: permissionSet(),
	RoleTracker: permissionSet(
		PermVesselsLocation, PermCargoesStatus, PermTrackingWrite, PermCargoesAll, PermInternalRead,
	),
	RoleOperator: permissionSet(
		PermCargoesWrite, PermCargoesStatus, PermTrackingWrite,
	),
	RoleFleetAdmin: permissionSet(
		PermVesselsWrite, PermVesselsLocation, PermVesselsDelete, PermCargoesAll,
		PermFacilitiesWrite, PermInternalRead,
	),
	RoleAdmin: permissionSet(
		PermVesselsWrite, PermVesselsLocation, PermVesselsDelete,
		PermCargoesWrite, PermCargoesStatus, PermTrackingWrite, PermCargoesAll,
		PermFacilitiesWrite, PermInternalRead,
	),
}

// permissionSet returns the read permissions every role holds plus the given ones.
func permissionSet(granted ...Permission) map[Permission]bool {
	set := make(map[Permission]bool, len(readPermissions)+len(granted))
	for _, p := range append(granted, readPermissions...) {
		set[p] = true
	}
	return set
}

// ParseRole returns the role named s. An unknown name fails with apperr.ErrValidation.
func ParseRole(s string) (Role, error) {
	role := Role(s)
	if _, known := rolePermissions[role]; !known {
		return "", fmt.Errorf("%w: unknown role %q", apperr.ErrValidation, s)
	}
	return role, nil
}

// Has reports whether the role grants p. A role ParseRole would refuse grants nothing.
func (r Role) Has(p Permission) bool {
	return rolePermissions[r][p]
}
