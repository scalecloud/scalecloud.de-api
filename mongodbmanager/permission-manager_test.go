package mongodbmanager

import "testing"

func TestContainsRole(t *testing.T) {
	tests := []struct {
		name         string
		seatRoles    []Role
		required     []Role
		wantContains bool
	}{
		{
			name:         "matching role grants permission",
			seatRoles:    []Role{RoleBilling},
			required:     []Role{RoleBilling},
			wantContains: true,
		},
		{
			name:         "owner implicitly has every role",
			seatRoles:    []Role{RoleOwner},
			required:     []Role{RoleAdministrator},
			wantContains: true,
		},
		{
			name:      "unrelated role does not grant permission",
			seatRoles: []Role{RoleAdministrator},
			required:  []Role{RoleBilling},
		},
		{
			name:     "empty roles do not grant permission",
			required: []Role{RoleBilling},
		},
		{
			name:         "owner grants access when no roles are listed",
			seatRoles:    []Role{RoleOwner},
			wantContains: true,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			seat := Seat{Roles: testCase.seatRoles}
			if got := ContainsRole(seat, testCase.required); got != testCase.wantContains {
				t.Fatalf("ContainsRole(%v, %v) = %t, want %t", testCase.seatRoles, testCase.required, got, testCase.wantContains)
			}
		})
	}
}

func TestSeatCanBePersistedWithoutPermissionRoles(t *testing.T) {
	err := ValidateStruct(Seat{
		SubscriptionID: "sub-1",
		EMail:          "person@example.com",
		Roles:          []Role{},
		Status:         SeatStatusActive,
	})
	if err != nil {
		t.Fatalf("ValidateStruct(roleless seat) error = %v, want nil", err)
	}
}

func TestSeatRequiresExplicitStatus(t *testing.T) {
	if err := ValidateStruct(Seat{
		SubscriptionID: "sub-1",
		EMail:          "person@example.com",
		Roles:          []Role{},
	}); err == nil {
		t.Fatal("ValidateStruct(seat without status) succeeded")
	}
}
