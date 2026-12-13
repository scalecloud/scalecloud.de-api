package stripemanager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/scalecloud/scalecloud.de-api/authmanager"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/invoice"
	"github.com/stripe/stripe-go/v87/subscription"
)

type CheckoutPreviewRequest struct {
	ProductID string `json:"productID" binding:"required"`
	Quantity  int64  `json:"quantity" binding:"required"`
}

type CheckoutPreviewReply struct {
	ProductID              string                     `json:"productID" validate:"required"`
	ProductName            string                     `json:"productName" validate:"required"`
	Quantity               int64                      `json:"quantity" validate:"required"`
	StoragePerUnit         int64                      `json:"storagePerUnit" validate:"required"`
	StorageUnit            string                     `json:"storageUnit" validate:"required"`
	Currency               string                     `json:"currency" validate:"required"`
	Interval               string                     `json:"interval" validate:"required"`
	IntervalCount          int64                      `json:"intervalCount" validate:"required"`
	DueToday               int64                      `json:"dueToday" validate:"gte=0"`
	RecurringTotal         int64                      `json:"recurringTotal" validate:"gte=0"`
	RecurringTax           int64                      `json:"recurringTax" validate:"gte=0"`
	TrialDays              int64                      `json:"trialDays" validate:"gte=0"`
	TrialUnavailableReason string                     `json:"trialUnavailableReason"`
	PaymentMethod          PaymentMethodOverviewReply `json:"paymentMethod" validate:"required"`
}

func (paymentHandler *PaymentHandler) GetCheckoutPreview(ctx context.Context, tokenDetails authmanager.TokenDetails, request CheckoutPreviewRequest) (CheckoutPreviewReply, error) {
	if request.ProductID == "" || request.Quantity < 1 || request.Quantity > 999 {
		return CheckoutPreviewReply{}, errors.New("productID is required and quantity must be between 1 and 999")
	}

	stripe.Key = paymentHandler.StripeConnection.Key
	price, err := paymentHandler.StripeConnection.GetPrice(ctx, request.ProductID)
	if err != nil {
		return CheckoutPreviewReply{}, err
	}
	if price.Recurring == nil || price.Recurring.IntervalCount < 1 {
		return CheckoutPreviewReply{}, errors.New("product price must have a recurring interval")
	}
	if price.Recurring.Interval != stripe.PriceRecurringIntervalMonth && price.Recurring.Interval != stripe.PriceRecurringIntervalYear {
		return CheckoutPreviewReply{}, errors.New("product price interval must be monthly or yearly")
	}

	product, err := paymentHandler.StripeConnection.GetProduct(ctx, request.ProductID)
	if err != nil {
		return CheckoutPreviewReply{}, err
	}
	storageAmount, err := parsePositiveInt64(product.Metadata["storageAmount"])
	if err != nil {
		return CheckoutPreviewReply{}, errors.New("product storageAmount is not configured")
	}
	storageUnit := product.Metadata["storageUnit"]
	if storageUnit == "" {
		return CheckoutPreviewReply{}, errors.New("product storageUnit is not configured")
	}
	if product.Name == "" {
		return CheckoutPreviewReply{}, errors.New("product name is not configured")
	}

	customer, err := paymentHandler.GetCustomerByUID(ctx, tokenDetails.UID)
	if err != nil {
		return CheckoutPreviewReply{}, err
	}
	hasPreviousSubscription, _, err := checkoutSubscriptionHistory(ctx, customer.ID, request.ProductID, "")
	if err != nil {
		return CheckoutPreviewReply{}, err
	}
	paymentMethodOverview, err := paymentHandler.GetPaymentMethodOverview(ctx, tokenDetails)
	if err != nil {
		return CheckoutPreviewReply{}, err
	}
	paymentMethod, err := paymentHandler.StripeConnection.GetDefaultPaymentMethod(ctx, customer)
	if err != nil && !errors.Is(err, ErrDefaultPaymentMethodNotFound) {
		return CheckoutPreviewReply{}, err
	}

	trialDays, trialUnavailableReason, err := paymentHandler.trialForCheckout(
		ctx, request.Quantity, paymentMethod, product, customer, hasPreviousSubscription,
	)
	if err != nil {
		return CheckoutPreviewReply{}, err
	}

	previewParams := &stripe.InvoiceCreatePreviewParams{
		Customer: stripe.String(customer.ID),
		SubscriptionDetails: &stripe.InvoiceCreatePreviewSubscriptionDetailsParams{
			Items: []*stripe.InvoiceCreatePreviewSubscriptionDetailsItemParams{{
				Price:    stripe.String(price.ID),
				Quantity: stripe.Int64(request.Quantity),
			}},
		},
	}
	previewParams.Context = ctx
	previewInvoice, err := invoice.CreatePreview(previewParams)
	if err != nil {
		return CheckoutPreviewReply{}, fmt.Errorf("preview subscription invoice: %w", err)
	}
	var recurringTax int64
	for _, tax := range previewInvoice.TotalTaxes {
		recurringTax += tax.Amount
	}
	dueToday := previewInvoice.AmountDue
	if trialDays > 0 {
		dueToday = 0
	}

	return CheckoutPreviewReply{
		ProductID:              request.ProductID,
		ProductName:            product.Name,
		Quantity:               request.Quantity,
		StoragePerUnit:         storageAmount,
		StorageUnit:            storageUnit,
		Currency:               strings.ToUpper(string(previewInvoice.Currency)),
		Interval:               string(price.Recurring.Interval),
		IntervalCount:          price.Recurring.IntervalCount,
		DueToday:               dueToday,
		RecurringTotal:         previewInvoice.Total,
		RecurringTax:           recurringTax,
		TrialDays:              trialDays,
		TrialUnavailableReason: trialUnavailableReason,
		PaymentMethod:          paymentMethodOverview,
	}, nil
}

func checkoutSubscriptionHistory(ctx context.Context, customerID, productID, checkoutID string) (before bool, matchingCheckout *stripe.Subscription, err error) {
	if customerID == "" || productID == "" {
		return false, nil, errors.New("customer and product IDs are required to check subscription history")
	}
	params := &stripe.SubscriptionListParams{
		Customer: stripe.String(customerID),
		Status:   stripe.String("all"),
	}
	params.Context = ctx
	iter := subscription.List(params)
	for iter.Next() {
		sub := iter.Subscription()
		if !subscriptionHasProduct(sub, productID) {
			continue
		}
		if checkoutID != "" && sub.Metadata["checkout_id"] == checkoutID && matchingCheckout == nil {
			matchingCheckout = sub
		}
		_, subBefore := checkoutSubscriptionStatus(sub.Status)
		if subBefore {
			before = true
		}
	}
	if err := iter.Err(); err != nil {
		return false, nil, fmt.Errorf("list customer subscriptions: %w", err)
	}
	return before, matchingCheckout, nil
}

func checkoutSubscriptionStatus(status stripe.SubscriptionStatus) (active, before bool) {
	switch status {
	case stripe.SubscriptionStatusIncomplete, stripe.SubscriptionStatusIncompleteExpired:
		return false, false
	case stripe.SubscriptionStatusCanceled:
		return false, true
	default:
		return true, true
	}
}

func subscriptionHasProduct(sub *stripe.Subscription, productID string) bool {
	if sub == nil || sub.Items == nil {
		return false
	}
	for _, item := range sub.Items.Data {
		if item.Price != nil && item.Price.Product != nil && item.Price.Product.ID == productID {
			return true
		}
	}
	return false
}

func checkoutSubscriptionMatchesRequest(sub *stripe.Subscription, uid, checkoutID, productID string, quantity int64, allocationPlan string) bool {
	expectedPlanMetadata := checkoutAllocationPlanMetadata(allocationPlan)
	if sub == nil || sub.Metadata["authentik_subject"] != uid || sub.Metadata["checkout_id"] != checkoutID ||
		sub.Metadata["allocation_plan"] != expectedPlanMetadata["allocation_plan"] ||
		sub.Metadata["allocation_plan_hash"] != expectedPlanMetadata["allocation_plan_hash"] ||
		sub.Items == nil || len(sub.Items.Data) != 1 {
		return false
	}
	item := sub.Items.Data[0]
	return item != nil && item.Quantity == quantity &&
		item.Price != nil && item.Price.Product != nil && item.Price.Product.ID == productID
}

func isValidCheckoutID(checkoutID string) bool {
	if len(checkoutID) != 36 || checkoutID[8] != '-' || checkoutID[13] != '-' ||
		checkoutID[18] != '-' || checkoutID[23] != '-' {
		return false
	}
	_, err := hex.DecodeString(strings.ReplaceAll(checkoutID, "-", ""))
	return err == nil
}

func checkoutAllocationPlanMetadata(allocationPlan string) map[string]string {
	if allocationPlan == "" {
		return nil
	}
	if len(allocationPlan) <= 500 {
		return map[string]string{"allocation_plan": allocationPlan}
	}
	hash := sha256.Sum256([]byte(allocationPlan))
	return map[string]string{"allocation_plan_hash": hex.EncodeToString(hash[:])}
}

func validateOpenCloudAllocationPlan(plan string, quantity int64) error {
	if plan == "" {
		return nil
	}
	if len(plan) > 4096 {
		return errors.New("allocationPlan exceeds the maximum supported length")
	}
	entries := strings.Split(plan, ",")
	var total int64
	owners := 0
	for index, entry := range entries {
		if len(entry) < 2 {
			return errors.New("allocationPlan contains an invalid entry")
		}
		kind := strings.ToLower(entry[:1])
		if kind != "o" && kind != "u" && kind != "s" {
			return errors.New("allocationPlan contains an invalid allocation kind")
		}
		for _, digit := range entry[1:] {
			isAlphaNumeric := (digit >= '0' && digit <= '9') ||
				(digit >= 'a' && digit <= 'z') ||
				(digit >= 'A' && digit <= 'Z')
			if !isAlphaNumeric {
				return errors.New("allocationPlan contains an invalid quantity")
			}
		}
		units, err := strconv.ParseInt(entry[1:], 36, 64)
		if err != nil || units < 1 || units > 999 {
			return errors.New("allocationPlan quantities must be between 1 and 999")
		}
		total += units
		if total > 999 {
			return errors.New("allocationPlan quantity exceeds 999")
		}
		if kind == "o" {
			owners++
			if index != 0 || owners > 1 {
				return errors.New("allocationPlan must contain one owner allocation first")
			}
		}
	}
	if owners != 1 || total != quantity {
		return errors.New("allocationPlan must include one owner and its units must match quantity")
	}
	return nil
}
