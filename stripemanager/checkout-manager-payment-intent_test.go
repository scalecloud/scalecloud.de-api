package stripemanager

import (
	"context"
	"strings"
	"testing"

	"github.com/scalecloud/scalecloud.de-api/authmanager"
	"github.com/stripe/stripe-go/v87"
)

func TestCreateCheckoutSubscriptionRequiresQuantityAtLeastOne(t *testing.T) {
	paymentHandler := &PaymentHandler{}
	_, err := paymentHandler.CreateCheckoutSubscription(
		context.Background(),
		authmanager.TokenDetails{},
		CheckoutCreateSubscriptionRequest{Quantity: 0},
	)
	if err == nil {
		t.Fatal("CreateCheckoutSubscription() accepted quantity 0")
	}
}

func TestTrialForSuppressesRepeatTrialsAndMultipleQuantity(t *testing.T) {
	tests := []struct {
		name        string
		productDays int64
		quantity    int64
		hadBefore   bool
		wantDays    int64
		wantReason  string
	}{
		{name: "eligible", productDays: 30, quantity: 1, wantDays: 30},
		{name: "multiple units", productDays: 30, quantity: 2, wantReason: "quantity"},
		{name: "former subscriber", productDays: 30, quantity: 1, hadBefore: true, wantReason: "already_used"},
		{name: "no configured trial", quantity: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gotDays, gotReason := TrialFor(test.productDays, test.quantity, test.hadBefore)
			if gotDays != test.wantDays || gotReason != test.wantReason {
				t.Fatalf("TrialFor() = (%d, %q), want (%d, %q)", gotDays, gotReason, test.wantDays, test.wantReason)
			}
		})
	}
}

func TestValidateOpenCloudAllocationPlan(t *testing.T) {
	tests := []struct {
		name     string
		plan     string
		quantity int64
		wantErr  bool
	}{
		{name: "matching plan", plan: "o1,u1", quantity: 2},
		{name: "owner plus storage space", plan: "o2,s1", quantity: 3},
		{name: "wrong total", plan: "o1,u1", quantity: 3, wantErr: true},
		{name: "owner must be first", plan: "u1,o1", quantity: 2, wantErr: true},
		{name: "missing owner", plan: "u2", quantity: 2, wantErr: true},
		{name: "invalid units", plan: "o0", quantity: 0, wantErr: true},
		{name: "unsupported type", plan: "o1,x1", quantity: 2, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateOpenCloudAllocationPlan(test.plan, test.quantity)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateOpenCloudAllocationPlan() error = %v, wantErr %v", err, test.wantErr)
			}
		})
	}
}

func TestCheckoutAllocationPlanMetadataSupportsLargePlans(t *testing.T) {
	plan := "o1," + strings.Repeat("u1,", 250) + "u1"
	metadata := checkoutAllocationPlanMetadata(plan)
	if metadata["allocation_plan"] != "" || metadata["allocation_plan_hash"] == "" {
		t.Fatal("large allocation plan should use hash metadata instead of exceeding Stripe metadata limits")
	}
	if err := validateOpenCloudAllocationPlan(plan, 252); err != nil {
		t.Fatalf("validateOpenCloudAllocationPlan() rejected a valid large plan: %v", err)
	}
}

func TestCheckoutSubscriptionIdempotencyKey(t *testing.T) {
	key := checkoutSubscriptionIdempotencyKey("cus_1", "123e4567-e89b-42d3-a456-426614174000")
	if key != checkoutSubscriptionIdempotencyKey("cus_1", "123e4567-e89b-42d3-a456-426614174000") {
		t.Fatal("idempotency key is not stable for a retry")
	}
	if key == checkoutSubscriptionIdempotencyKey("cus_1", "123e4567-e89b-42d3-a456-426614174001") {
		t.Fatal("idempotency key did not change for a separate checkout")
	}
}

func TestIsValidCheckoutID(t *testing.T) {
	if !isValidCheckoutID("123e4567-e89b-42d3-a456-426614174000") {
		t.Fatal("valid checkout UUID was rejected")
	}
	if isValidCheckoutID("not-a-uuid") {
		t.Fatal("invalid checkout ID was accepted")
	}
}

func TestCheckoutInvoiceClientSecret(t *testing.T) {
	sub := &stripe.Subscription{
		LatestInvoice: &stripe.Invoice{
			ConfirmationSecret: &stripe.InvoiceConfirmationSecret{
				ClientSecret: "pi_secret",
			},
		},
	}
	if got := checkoutInvoiceClientSecret(sub); got != "pi_secret" {
		t.Fatalf("checkoutInvoiceClientSecret() = %q, want %q", got, "pi_secret")
	}
	if got := checkoutInvoiceClientSecret(&stripe.Subscription{}); got != "" {
		t.Fatalf("checkoutInvoiceClientSecret() without invoice = %q, want empty", got)
	}
}

func TestCheckoutSubscriptionStatus(t *testing.T) {
	tests := []struct {
		status      stripe.SubscriptionStatus
		wantActive  bool
		wantHistory bool
	}{
		{status: stripe.SubscriptionStatusActive, wantActive: true, wantHistory: true},
		{status: stripe.SubscriptionStatusTrialing, wantActive: true, wantHistory: true},
		{status: stripe.SubscriptionStatusPastDue, wantActive: true, wantHistory: true},
		{status: stripe.SubscriptionStatusCanceled, wantHistory: true},
		{status: stripe.SubscriptionStatusIncomplete},
		{status: stripe.SubscriptionStatusIncompleteExpired},
	}
	for _, test := range tests {
		active, history := checkoutSubscriptionStatus(test.status)
		if active != test.wantActive || history != test.wantHistory {
			t.Errorf("checkoutSubscriptionStatus(%q) = (%t, %t), want (%t, %t)",
				test.status, active, history, test.wantActive, test.wantHistory)
		}
	}
}

func TestCheckoutSubscriptionMatchesRequest(t *testing.T) {
	sub := &stripe.Subscription{
		Metadata: map[string]string{
			"authentik_subject": "user_1",
			"checkout_id":       "123e4567-e89b-42d3-a456-426614174000",
			"allocation_plan":   "o1,u1",
		},
		Items: &stripe.SubscriptionItemList{
			Data: []*stripe.SubscriptionItem{{
				Quantity: 2,
				Price:    &stripe.Price{Product: &stripe.Product{ID: "prod_1"}},
			}},
		},
	}
	if !checkoutSubscriptionMatchesRequest(sub, "user_1", "123e4567-e89b-42d3-a456-426614174000", "prod_1", 2, "o1,u1") {
		t.Fatal("matching checkout subscription was not recognized for a retry")
	}
	if checkoutSubscriptionMatchesRequest(sub, "user_1", "123e4567-e89b-42d3-a456-426614174000", "prod_1", 3, "o1,u1") {
		t.Fatal("subscription with a different quantity was accepted as the same checkout")
	}
	if checkoutSubscriptionMatchesRequest(sub, "user_2", "123e4567-e89b-42d3-a456-426614174000", "prod_1", 2, "o1,u1") {
		t.Fatal("subscription from a different account was accepted as the same checkout")
	}
}

func TestOpenCloudInitialOwnerStorageBytesAllocatesAllPurchasedQuantity(t *testing.T) {
	got, err := openCloudInitialOwnerStorageBytes(2, map[string]string{
		"storageAmount": "1",
		"storageUnit":   "TB",
	})
	if err != nil {
		t.Fatalf("openCloudInitialOwnerStorageBytes() error = %v", err)
	}
	if want := int64(2_000_000_000_000); got != want {
		t.Fatalf("initial owner allocation = %d bytes, want %d", got, want)
	}

	if _, err := openCloudInitialOwnerStorageBytes(0, map[string]string{
		"storageAmount": "1",
		"storageUnit":   "TB",
	}); err == nil {
		t.Fatal("openCloudInitialOwnerStorageBytes() accepted zero quantity")
	}
}
