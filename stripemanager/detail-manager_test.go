package stripemanager

import (
	"testing"

	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
)

func TestCanViewOpenCloudSubscriptionDetail(t *testing.T) {
	tests := []struct {
		name   string
		member mongodbmanager.OpenCloudMember
		want   bool
	}{
		{
			name: "active administrator",
			member: mongodbmanager.OpenCloudMember{
				SubscriptionID: "sub-1",
				Status:         mongodbmanager.OpenCloudMemberActive,
				Roles:          []mongodbmanager.OpenCloudRole{mongodbmanager.OpenCloudRoleAdministrator},
			},
			want: true,
		},
		{
			name: "active billing member",
			member: mongodbmanager.OpenCloudMember{
				SubscriptionID: "sub-1",
				Status:         mongodbmanager.OpenCloudMemberActive,
				Roles:          []mongodbmanager.OpenCloudRole{mongodbmanager.OpenCloudRoleBilling},
			},
			want: true,
		},
		{
			name: "owner with legacy status",
			member: mongodbmanager.OpenCloudMember{
				SubscriptionID: "sub-1",
				Roles:          []mongodbmanager.OpenCloudRole{mongodbmanager.OpenCloudRoleOwner},
			},
			want: true,
		},
		{
			name: "inactive administrator",
			member: mongodbmanager.OpenCloudMember{
				SubscriptionID: "sub-1",
				Status:         mongodbmanager.OpenCloudMemberPending,
				Roles:          []mongodbmanager.OpenCloudRole{mongodbmanager.OpenCloudRoleAdministrator},
			},
			want: false,
		},
		{
			name: "member without billing access",
			member: mongodbmanager.OpenCloudMember{
				SubscriptionID: "sub-1",
				Status:         mongodbmanager.OpenCloudMemberActive,
			},
			want: false,
		},
		{
			name: "member without subscription",
			member: mongodbmanager.OpenCloudMember{
				Status: mongodbmanager.OpenCloudMemberActive,
				Roles:  []mongodbmanager.OpenCloudRole{mongodbmanager.OpenCloudRoleAdministrator},
			},
			want: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := canViewOpenCloudSubscriptionDetail(test.member); got != test.want {
				t.Fatalf("canViewOpenCloudSubscriptionDetail() = %v, want %v", got, test.want)
			}
		})
	}
}
