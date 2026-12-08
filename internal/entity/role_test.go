package entity_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/mayckol/gofloat/internal/entity"
	"github.com/mayckol/gofloat/pkg/apperr"
)

// TestRolesGrantExactlyTheirRowOfTheTable checks the permission matrix in docs/roles.md.
// Literal expectations catch a misspelled permission as well as an incorrect grant.
func TestRolesGrantExactlyTheirRowOfTheTable(t *testing.T) {
	reads := []string{"vessels:read", "cargoes:read", "tracking:read", "places:read"}
	permissions := []string{
		"vessels:read", "cargoes:read", "tracking:read", "places:read", "places:write",
		"vessels:write", "vessels:location", "vessels:delete",
		"cargoes:write", "cargoes:status", "tracking:write", "cargoes:all", "internal:read",
	}
	granted := map[string][]string{
		"viewer":      reads,
		"tracker":     append([]string{"vessels:location", "cargoes:status", "tracking:write", "cargoes:all", "internal:read"}, reads...),
		"operator":    append([]string{"cargoes:write", "cargoes:status", "tracking:write"}, reads...),
		"fleet_admin": append([]string{"vessels:write", "vessels:location", "vessels:delete", "cargoes:all", "places:write", "internal:read"}, reads...),
		"admin":       permissions,
		"superuser":   nil,
	}

	for name, grants := range granted {
		t.Run(name, func(t *testing.T) {
			role := entity.Role(name)
			if grants != nil {
				parsed, err := entity.ParseRole(name)
				require.NoError(t, err)
				require.Equal(t, role, parsed)
			}
			for _, p := range permissions {
				assert.Equal(t, slices.Contains(grants, p), role.Has(entity.Permission(p)), "permission %q", p)
			}
			assert.False(t, role.Has("ports:read"), "retired permission ports:read")
		})
	}
}

func TestParseRoleRefusesUnknownNames(t *testing.T) {
	for _, name := range []string{"", "superuser", "Admin", "fleet-admin", " viewer"} {
		role, err := entity.ParseRole(name)
		require.ErrorIs(t, err, apperr.ErrValidation, "role %q", name)
		assert.False(t, role.Has(entity.PermVesselsRead), "role %q", name)
	}
}
