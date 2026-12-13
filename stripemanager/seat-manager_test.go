package stripemanager

import (
	"testing"

	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
)

func TestSeatRolesWithImmutableOwner(t *testing.T) {
	tests := []struct {
		name      string
		existing  mongodbmanager.Seat
		requested []mongodbmanager.Role
		want      []mongodbmanager.Role
		wantErr   bool
	}{
		{
			name:      "preserves creator Owner role",
			existing:  mongodbmanager.Seat{Roles: []mongodbmanager.Role{mongodbmanager.RoleOwner, mongodbmanager.RoleAdministrator}},
			requested: []mongodbmanager.Role{mongodbmanager.RoleBilling},
			want:      []mongodbmanager.Role{mongodbmanager.RoleOwner, mongodbmanager.RoleBilling},
		},
		{
			name:      "rejects assigning Owner",
			existing:  mongodbmanager.Seat{Roles: []mongodbmanager.Role{mongodbmanager.RoleAdministrator}},
			requested: []mongodbmanager.Role{mongodbmanager.RoleOwner},
			wantErr:   true,
		},
		{
			name:      "allows removing all non-owner roles",
			existing:  mongodbmanager.Seat{Roles: []mongodbmanager.Role{mongodbmanager.RoleAdministrator}},
			requested: nil,
			want:      []mongodbmanager.Role{},
		},
		{
			name:      "rejects unsupported roles",
			existing:  mongodbmanager.Seat{Roles: []mongodbmanager.Role{mongodbmanager.RoleAdministrator}},
			requested: []mongodbmanager.Role{"Unsupported"},
			wantErr:   true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := seatRolesWithImmutableOwner(test.existing, test.requested)
			if (err != nil) != test.wantErr {
				t.Fatalf("seatRolesWithImmutableOwner() error = %v, wantErr %t", err, test.wantErr)
			}
			if test.wantErr {
				return
			}
			if len(got) != len(test.want) {
				t.Fatalf("roles = %v, want %v", got, test.want)
			}
			for index := range got {
				if got[index] != test.want[index] {
					t.Fatalf("roles = %v, want %v", got, test.want)
				}
			}
		})
	}
}
