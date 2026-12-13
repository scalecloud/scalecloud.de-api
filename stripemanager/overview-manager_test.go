package stripemanager

import (
	"testing"

	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
	"github.com/stripe/stripe-go/v87"
)

func TestSubscriptionVisibleInDashboard(t *testing.T) {
	tests := []struct {
		name   string
		status stripe.SubscriptionStatus
		want   bool
	}{
		{name: "active", status: stripe.SubscriptionStatusActive, want: true},
		{name: "trialing", status: stripe.SubscriptionStatusTrialing, want: true},
		{name: "past due", status: stripe.SubscriptionStatusPastDue, want: true},
		{name: "unpaid", status: stripe.SubscriptionStatusUnpaid, want: true},
		{name: "paused", status: stripe.SubscriptionStatusPaused, want: true},
		{name: "incomplete", status: stripe.SubscriptionStatusIncomplete, want: false},
		{name: "incomplete expired", status: stripe.SubscriptionStatusIncompleteExpired, want: false},
		{name: "canceled", status: stripe.SubscriptionStatusCanceled, want: false},
		{name: "unknown", status: stripe.SubscriptionStatus("unknown"), want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := subscriptionVisibleInDashboard(test.status); got != test.want {
				t.Errorf("subscriptionVisibleInDashboard(%q) = %t, want %t", test.status, got, test.want)
			}
		})
	}
}

func TestOpenCloudDashboardCounts(t *testing.T) {
	members := []mongodbmanager.OpenCloudMember{
		{Status: mongodbmanager.OpenCloudMemberActive},
		{Status: mongodbmanager.OpenCloudMemberPending},
		{Status: mongodbmanager.OpenCloudMemberClaiming},
		{Status: mongodbmanager.OpenCloudMemberStatus("removed")},
	}
	resources := []mongodbmanager.OpenCloudResourceRegistry{
		{ResourceType: "space", Scope: openCloudAllocatedSpaceScope},
		{ResourceType: "space", Scope: "project"},
		{ResourceType: "user", Scope: openCloudAllocatedSpaceScope},
	}

	users, spaces := openCloudDashboardCounts(members, resources)
	if users != 3 {
		t.Errorf("user count = %d, want 3", users)
	}
	if spaces != 1 {
		t.Errorf("space count = %d, want 1", spaces)
	}
}
