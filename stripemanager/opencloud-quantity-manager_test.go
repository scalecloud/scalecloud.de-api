package stripemanager

import (
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87"
)

func TestValidateOpenCloudQuantity(t *testing.T) {
	for _, test := range []struct {
		quantity int64
		wantErr  bool
	}{
		{quantity: 1},
		{quantity: openCloudMaximumQuantity},
		{quantity: 0, wantErr: true},
		{quantity: openCloudMaximumQuantity + 1, wantErr: true},
	} {
		if err := validateOpenCloudQuantity(test.quantity); (err != nil) != test.wantErr {
			t.Errorf("validateOpenCloudQuantity(%d) error = %v, wantErr %t", test.quantity, err, test.wantErr)
		}
	}
}

func TestValidateOpenCloudQuantityCapacity(t *testing.T) {
	const unitBytes = int64(1_000_000_000_000)
	for _, test := range []struct {
		name      string
		quantity  int64
		usedBytes int64
		wantErr   bool
	}{
		{name: "free capacity remains", quantity: 3, usedBytes: 2 * unitBytes},
		{name: "exact allocation boundary", quantity: 2, usedBytes: 2 * unitBytes},
		{name: "cannot remove allocated capacity", quantity: 1, usedBytes: 2*unitBytes + 1, wantErr: true},
		{name: "invalid allocation", quantity: 2, usedBytes: -1, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateOpenCloudQuantityCapacity(test.quantity, test.usedBytes, unitBytes)
			if (err != nil) != test.wantErr {
				t.Fatalf("validateOpenCloudQuantityCapacity() error = %v, wantErr %t", err, test.wantErr)
			}
		})
	}
}

func TestMinimumOpenCloudQuantityRoundsUpAllocatedBytes(t *testing.T) {
	const unitBytes = int64(1_000_000_000_000)
	for _, test := range []struct {
		usedBytes int64
		want      int64
	}{
		{usedBytes: 0, want: 1},
		{usedBytes: unitBytes, want: 1},
		{usedBytes: unitBytes + 1, want: 2},
	} {
		if got := minimumOpenCloudQuantity(test.usedBytes, unitBytes); got != test.want {
			t.Errorf("minimumOpenCloudQuantity(%d) = %d, want %d", test.usedBytes, got, test.want)
		}
	}
}

func TestValidateOpenCloudProrationDate(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	if err := validateOpenCloudProrationDate(now.Unix(), now); err != nil {
		t.Fatalf("current preview timestamp was rejected: %v", err)
	}
	if err := validateOpenCloudProrationDate(now.Add(-openCloudProrationPreviewFresh-time.Second).Unix(), now); err == nil {
		t.Fatal("stale preview timestamp was accepted")
	}
	if err := validateOpenCloudProrationDate(now.Add(time.Minute).Unix(), now); err == nil {
		t.Fatal("future preview timestamp was accepted")
	}
}

func TestOpenCloudQuantityUpdateParamsUseNoProrationForDecrease(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	params, err := openCloudQuantityUpdateParams("si-1", 3, 2, 0, now)
	if err != nil {
		t.Fatalf("openCloudQuantityUpdateParams() error = %v", err)
	}
	if *params.ProrationBehavior != "none" {
		t.Fatalf("decrease proration behavior = %q, want none", *params.ProrationBehavior)
	}
	if params.ProrationDate != nil || params.PaymentBehavior != nil {
		t.Fatal("decrease should not set a proration date or trigger an immediate payment")
	}
}

func TestOpenCloudQuantityUpdateParamsInvoiceAndConfirmIncrease(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	params, err := openCloudQuantityUpdateParams("si-1", 2, 3, now.Unix(), now)
	if err != nil {
		t.Fatalf("openCloudQuantityUpdateParams() error = %v", err)
	}
	if *params.ProrationBehavior != "always_invoice" || *params.PaymentBehavior != "pending_if_incomplete" {
		t.Fatalf("increase parameters = (%q, %q), want always_invoice and pending_if_incomplete", *params.ProrationBehavior, *params.PaymentBehavior)
	}
	if params.ProrationDate == nil || *params.ProrationDate != now.Unix() {
		t.Fatalf("increase proration date = %v, want %d", params.ProrationDate, now.Unix())
	}
}

func TestOpenCloudProrationAmountDueIncludesExclusiveTaxOnly(t *testing.T) {
	preview := &stripe.Invoice{
		Lines: &stripe.InvoiceLineItemList{
			Data: []*stripe.InvoiceLineItem{
				{
					Amount: 1200,
					Parent: &stripe.InvoiceLineItemParent{
						SubscriptionItemDetails: &stripe.InvoiceLineItemParentSubscriptionItemDetails{Proration: true},
					},
					Taxes: []*stripe.InvoiceLineItemTax{
						{Amount: 200, TaxBehavior: stripe.InvoiceLineItemTaxTaxBehaviorExclusive},
					},
				},
				{
					Amount: 1100,
					Parent: &stripe.InvoiceLineItemParent{
						SubscriptionItemDetails: &stripe.InvoiceLineItemParentSubscriptionItemDetails{Proration: true},
					},
					Taxes: []*stripe.InvoiceLineItemTax{
						{Amount: 100, TaxBehavior: stripe.InvoiceLineItemTaxTaxBehaviorInclusive},
					},
				},
				{Amount: 9999},
			},
		},
	}
	if got := openCloudProrationAmountDue(preview); got != 2500 {
		t.Fatalf("openCloudProrationAmountDue() = %d, want 2500", got)
	}
}

func TestOpenCloudRecurringAmountIncludesSubscriptionLinesAndTaxes(t *testing.T) {
	preview := &stripe.Invoice{
		Lines: &stripe.InvoiceLineItemList{
			Data: []*stripe.InvoiceLineItem{
				{
					Amount: 2000,
					Parent: &stripe.InvoiceLineItemParent{
						SubscriptionItemDetails: &stripe.InvoiceLineItemParentSubscriptionItemDetails{},
					},
					Taxes: []*stripe.InvoiceLineItemTax{
						{Amount: 300, TaxBehavior: stripe.InvoiceLineItemTaxTaxBehaviorExclusive},
					},
				},
				{
					Amount: 1100,
					Parent: &stripe.InvoiceLineItemParent{
						SubscriptionItemDetails: &stripe.InvoiceLineItemParentSubscriptionItemDetails{},
					},
					Taxes: []*stripe.InvoiceLineItemTax{
						{Amount: 100, TaxBehavior: stripe.InvoiceLineItemTaxTaxBehaviorInclusive},
					},
				},
				{
					Amount: 500,
					Parent: &stripe.InvoiceLineItemParent{
						SubscriptionItemDetails: &stripe.InvoiceLineItemParentSubscriptionItemDetails{Proration: true},
					},
				},
				{Amount: 700},
			},
		},
	}
	total, taxes := openCloudRecurringAmount(preview)
	if total != 3400 || taxes != 400 {
		t.Fatalf("openCloudRecurringAmount() = (%d, %d), want (3400, 400)", total, taxes)
	}
}
