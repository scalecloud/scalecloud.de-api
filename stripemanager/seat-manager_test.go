package stripemanager

import (
	"testing"

	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
)

func TestValidateSeatUpdateRolesAllowsNoAssignedRoles(t *testing.T) {
	if err := validateSeatUpdateRoles(nil); err != nil {
		t.Fatalf("validateSeatUpdateRoles(nil) error = %v, want nil", err)
	}
	if err := validateSeatUpdateRoles([]mongodbmanager.Role{
		mongodbmanager.RoleAdministrator,
		mongodbmanager.RoleBilling,
	}); err != nil {
		t.Fatalf("validateSeatUpdateRoles(valid roles) error = %v, want nil", err)
	}
	if err := validateSeatUpdateRoles([]mongodbmanager.Role{"Unsupported"}); err == nil {
		t.Fatal("validateSeatUpdateRoles() accepted an unsupported role")
	}
}
