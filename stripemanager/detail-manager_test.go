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
			name: "owner with missing status",
			member: mongodbmanager.OpenCloudMember{
				SubscriptionID: "sub-1",
				Roles:          []mongodbmanager.OpenCloudRole{mongodbmanager.OpenCloudRoleOwner},
			},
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

func TestCanViewSynologySubscriptionDetailDoesNotRequireRoles(t *testing.T) {
	if !canViewSynologySubscriptionDetail(mongodbmanager.Seat{
		SubscriptionID: "sub-1",
		Status:         mongodbmanager.SeatStatusActive,
	}) {
		t.Fatal("a seat with no assigned roles should retain subscription detail access")
	}
	if canViewSynologySubscriptionDetail(mongodbmanager.Seat{}) {
		t.Fatal("a missing seat should not have subscription detail access")
	}
	if canViewSynologySubscriptionDetail(mongodbmanager.Seat{
		SubscriptionID: "sub-1",
		Status:         mongodbmanager.SeatStatusPending,
	}) {
		t.Fatal("a pending seat should not have subscription detail access")
	}
}
