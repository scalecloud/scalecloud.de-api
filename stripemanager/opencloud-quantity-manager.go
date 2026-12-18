package stripemanager

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/scalecloud/scalecloud.de-api/authmanager"
	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/invoice"
	"github.com/stripe/stripe-go/v87/subscription"
)

const (
	openCloudMaximumQuantity       = int64(999)
	openCloudProrationPreviewFresh = 5 * time.Minute
)

type OpenCloudSubscriptionQuantityRequest struct {
	SubscriptionID string `json:"subscriptionID" binding:"required" validate:"required"`
	Quantity       int64  `json:"quantity" binding:"required,min=1" validate:"gte=1"`
	ProrationDate  int64  `json:"prorationDate"`
}

type OpenCloudSubscriptionQuantityPreviewReply struct {
	SubscriptionID        string `json:"subscriptionID" validate:"required"`
	CurrentQuantity       int64  `json:"currentQuantity" validate:"gte=1"`
	Quantity              int64  `json:"quantity" validate:"gte=1"`
	MinimumQuantity       int64  `json:"minimumQuantity" validate:"gte=1"`
	StorageAmount         int64  `json:"storageAmount" validate:"gte=1"`
	StorageUnit           string `json:"storageUnit" validate:"required"`
	Currency              string `json:"currency" validate:"required"`
	Interval              string `json:"interval" validate:"required"`
	IntervalCount         int64  `json:"intervalCount" validate:"gte=1"`
	IsTrialing            bool   `json:"isTrialing"`
	DueToday              int64  `json:"dueToday" validate:"gte=0"`
	CurrentRecurringTotal int64  `json:"currentRecurringTotal,omitempty" validate:"gte=0"`
	RecurringTotal        int64  `json:"recurringTotal" validate:"gte=0"`
	RecurringTax          int64  `json:"recurringTax" validate:"gte=0"`
	CurrentPeriodEnd      int64  `json:"currentPeriodEnd" validate:"gte=1"`
	ProrationDate         int64  `json:"prorationDate"`
}

type OpenCloudSubscriptionQuantityUpdateReply struct {
	SubscriptionID              string `json:"subscriptionID" validate:"required"`
	CurrentQuantity             int64  `json:"currentQuantity" validate:"gte=1"`
	PendingQuantity             int64  `json:"pendingQuantity,omitempty"`
	Applied                     bool   `json:"applied"`
	RequiresPaymentConfirmation bool   `json:"requiresPaymentConfirmation"`
	ClientSecret                string `json:"clientSecret,omitempty"`
}

type OpenCloudSubscriptionQuantityStatusReply struct {
	SubscriptionID  string `json:"subscriptionID" validate:"required"`
	CurrentQuantity int64  `json:"currentQuantity" validate:"gte=1"`
	MinimumQuantity int64  `json:"minimumQuantity" validate:"gte=1"`
	PendingQuantity int64  `json:"pendingQuantity,omitempty"`
	Pending         bool   `json:"pending"`
	ClientSecret    string `json:"clientSecret,omitempty"`
}

func (paymentHandler *PaymentHandler) PreviewOpenCloudSubscriptionQuantity(
	ctx context.Context,
	tokenDetails authmanager.TokenDetails,
	request OpenCloudSubscriptionQuantityRequest,
) (OpenCloudSubscriptionQuantityPreviewReply, error) {
	if err := paymentHandler.requireOpenCloudAdministrator(ctx, tokenDetails, request.SubscriptionID); err != nil {
		return OpenCloudSubscriptionQuantityPreviewReply{}, err
	}
	if err := validateOpenCloudQuantity(request.Quantity); err != nil {
		return OpenCloudSubscriptionQuantityPreviewReply{}, err
	}

	sub, item, product, err := paymentHandler.openCloudSubscriptionDetails(ctx, request.SubscriptionID)
	if err != nil {
		return OpenCloudSubscriptionQuantityPreviewReply{}, err
	}
	if sub.CancelAtPeriodEnd {
		return OpenCloudSubscriptionQuantityPreviewReply{}, errors.New("canceled OpenCloud subscriptions cannot change quantity")
	}
	if sub.PendingUpdate != nil {
		return OpenCloudSubscriptionQuantityPreviewReply{}, errors.New("an OpenCloud quantity change is awaiting payment confirmation")
	}
	if item.Price.Recurring == nil || item.Price.Recurring.IntervalCount < 1 {
		return OpenCloudSubscriptionQuantityPreviewReply{}, errors.New("OpenCloud subscription price must have a recurring interval")
	}
	if item.Price.Recurring.Interval != stripe.PriceRecurringIntervalMonth && item.Price.Recurring.Interval != stripe.PriceRecurringIntervalYear {
		return OpenCloudSubscriptionQuantityPreviewReply{}, errors.New("OpenCloud subscription price interval must be monthly or yearly")
	}

	usedBytes, err := paymentHandler.MongoDBConnection.GetOpenCloudStorageUsedBytes(ctx, request.SubscriptionID)
	if err != nil {
		return OpenCloudSubscriptionQuantityPreviewReply{}, err
	}
	storageAmount, err := parsePositiveInt64(product.Metadata["storageAmount"])
	if err != nil {
		return OpenCloudSubscriptionQuantityPreviewReply{}, errors.New("OpenCloud storage amount is not configured")
	}
	storageUnit := strings.TrimSpace(product.Metadata["storageUnit"])
	unitBytes, err := storageQuotaBytes(storageAmount, storageUnit)
	if err != nil {
		return OpenCloudSubscriptionQuantityPreviewReply{}, err
	}
	minimumQuantity := minimumOpenCloudQuantity(usedBytes, unitBytes)
	if request.Quantity < minimumQuantity {
		return OpenCloudSubscriptionQuantityPreviewReply{}, fmt.Errorf("total storage cannot be reduced below %d allocated units", minimumQuantity)
	}

	prorationDate := time.Now().Unix()
	var dueToday int64
	if request.Quantity > item.Quantity {
		prorationInvoice, err := previewOpenCloudQuantityInvoice(ctx, sub.ID, item.ID, request.Quantity, prorationDate)
		if err != nil {
			return OpenCloudSubscriptionQuantityPreviewReply{}, fmt.Errorf("preview OpenCloud prorated invoice: %w", err)
		}
		dueToday = openCloudProrationAmountDue(prorationInvoice)
	}

	recurringInvoice, err := previewOpenCloudRecurringInvoice(ctx, sub.ID, item.ID, request.Quantity)
	if err != nil {
		return OpenCloudSubscriptionQuantityPreviewReply{}, fmt.Errorf("preview OpenCloud recurring invoice: %w", err)
	}
	recurringTotal, recurringTax := openCloudRecurringAmount(recurringInvoice)
	if recurringTotal < 0 {
		return OpenCloudSubscriptionQuantityPreviewReply{}, errors.New("OpenCloud recurring invoice preview is invalid")
	}

	var currentRecurringTotal int64
	if request.Quantity < item.Quantity {
		currentRecurringInvoice, err := previewOpenCloudRecurringInvoice(ctx, sub.ID, item.ID, item.Quantity)
		if err != nil {
			return OpenCloudSubscriptionQuantityPreviewReply{}, fmt.Errorf("preview current OpenCloud recurring invoice: %w", err)
		}
		currentRecurringTotal, _ = openCloudRecurringAmount(currentRecurringInvoice)
		if currentRecurringTotal < 0 {
			return OpenCloudSubscriptionQuantityPreviewReply{}, errors.New("current OpenCloud recurring invoice preview is invalid")
		}
	}

	return OpenCloudSubscriptionQuantityPreviewReply{
		SubscriptionID:        sub.ID,
		CurrentQuantity:       item.Quantity,
		Quantity:              request.Quantity,
		MinimumQuantity:       minimumQuantity,
		StorageAmount:         storageAmount,
		StorageUnit:           strings.TrimSpace(product.Metadata["storageUnit"]),
		Currency:              strings.ToUpper(string(recurringInvoice.Currency)),
		Interval:              string(item.Price.Recurring.Interval),
		IntervalCount:         item.Price.Recurring.IntervalCount,
		IsTrialing:            sub.Status == stripe.SubscriptionStatusTrialing,
		DueToday:              dueToday,
		CurrentRecurringTotal: currentRecurringTotal,
		RecurringTotal:        recurringTotal,
		RecurringTax:          recurringTax,
		CurrentPeriodEnd:      item.CurrentPeriodEnd,
		ProrationDate:         prorationDate,
	}, nil
}

func (paymentHandler *PaymentHandler) UpdateOpenCloudSubscriptionQuantity(
	ctx context.Context,
	tokenDetails authmanager.TokenDetails,
	request OpenCloudSubscriptionQuantityRequest,
) (OpenCloudSubscriptionQuantityUpdateReply, error) {
	if err := paymentHandler.requireOpenCloudAdministrator(ctx, tokenDetails, request.SubscriptionID); err != nil {
		return OpenCloudSubscriptionQuantityUpdateReply{}, err
	}
	if err := validateOpenCloudQuantity(request.Quantity); err != nil {
		return OpenCloudSubscriptionQuantityUpdateReply{}, err
	}

	var reply OpenCloudSubscriptionQuantityUpdateReply
	err := paymentHandler.MongoDBConnection.WithOpenCloudAllocationLock(ctx, request.SubscriptionID, func() error {
		sub, item, product, err := paymentHandler.openCloudSubscriptionDetails(ctx, request.SubscriptionID)
		if err != nil {
			return err
		}
		if sub.CancelAtPeriodEnd {
			return errors.New("canceled OpenCloud subscriptions cannot change quantity")
		}
		if sub.PendingUpdate != nil {
			pendingQuantity := openCloudPendingQuantity(sub)
			if pendingQuantity != request.Quantity {
				return errors.New("another OpenCloud quantity change is awaiting payment confirmation")
			}
			clientSecret := checkoutInvoiceClientSecret(sub)
			if clientSecret == "" {
				return errors.New("pending OpenCloud quantity change has no payment confirmation secret")
			}
			reply = OpenCloudSubscriptionQuantityUpdateReply{
				SubscriptionID:              sub.ID,
				CurrentQuantity:             item.Quantity,
				PendingQuantity:             pendingQuantity,
				RequiresPaymentConfirmation: true,
				ClientSecret:                clientSecret,
			}
			return nil
		}
		if request.Quantity == item.Quantity {
			reply = OpenCloudSubscriptionQuantityUpdateReply{
				SubscriptionID:  sub.ID,
				CurrentQuantity: item.Quantity,
				Applied:         true,
			}
			return nil
		}

		usedBytes, err := paymentHandler.MongoDBConnection.GetOpenCloudStorageUsedBytes(ctx, request.SubscriptionID)
		if err != nil {
			return err
		}
		storageAmount, err := parsePositiveInt64(product.Metadata["storageAmount"])
		if err != nil {
			return errors.New("OpenCloud storage amount is not configured")
		}
		unitBytes, err := storageQuotaBytes(storageAmount, strings.TrimSpace(product.Metadata["storageUnit"]))
		if err != nil {
			return err
		}
		if err := validateOpenCloudQuantityCapacity(request.Quantity, usedBytes, unitBytes); err != nil {
			return err
		}

		updateParams, err := openCloudQuantityUpdateParams(
			item.ID,
			item.Quantity,
			request.Quantity,
			request.ProrationDate,
			time.Now(),
		)
		if err != nil {
			return err
		}
		updateParams.Context = ctx
		stripe.Key = paymentHandler.StripeConnection.Key
		updated, err := subscription.Update(sub.ID, updateParams)
		if err != nil {
			return fmt.Errorf("update OpenCloud subscription quantity: %w", err)
		}
		if updated.PendingUpdate != nil {
			clientSecret := checkoutInvoiceClientSecret(updated)
			if clientSecret == "" {
				return errors.New("OpenCloud quantity change requires payment confirmation, but Stripe returned no confirmation secret")
			}
			reply = OpenCloudSubscriptionQuantityUpdateReply{
				SubscriptionID:              updated.ID,
				CurrentQuantity:             item.Quantity,
				PendingQuantity:             openCloudPendingQuantity(updated),
				RequiresPaymentConfirmation: true,
				ClientSecret:                clientSecret,
			}
			return nil
		}
		if len(updated.Items.Data) == 0 || updated.Items.Data[0].Quantity != request.Quantity {
			return errors.New("Stripe did not apply the requested OpenCloud quantity")
		}
		reply = OpenCloudSubscriptionQuantityUpdateReply{
			SubscriptionID:  updated.ID,
			CurrentQuantity: updated.Items.Data[0].Quantity,
			Applied:         true,
		}
		return nil
	})
	if err != nil {
		return OpenCloudSubscriptionQuantityUpdateReply{}, err
	}
	return reply, nil
}

func (paymentHandler *PaymentHandler) GetOpenCloudSubscriptionQuantityStatus(
	ctx context.Context,
	tokenDetails authmanager.TokenDetails,
	request OpenCloudSubscriptionRequest,
) (OpenCloudSubscriptionQuantityStatusReply, error) {
	if err := paymentHandler.requireOpenCloudAdministrator(ctx, tokenDetails, request.SubscriptionID); err != nil {
		return OpenCloudSubscriptionQuantityStatusReply{}, err
	}
	sub, item, product, err := paymentHandler.openCloudSubscriptionDetails(ctx, request.SubscriptionID)
	if err != nil {
		return OpenCloudSubscriptionQuantityStatusReply{}, err
	}
	usedBytes, err := paymentHandler.MongoDBConnection.GetOpenCloudStorageUsedBytes(ctx, request.SubscriptionID)
	if err != nil {
		return OpenCloudSubscriptionQuantityStatusReply{}, err
	}
	storageAmount, err := parsePositiveInt64(product.Metadata["storageAmount"])
	if err != nil {
		return OpenCloudSubscriptionQuantityStatusReply{}, errors.New("OpenCloud storage amount is not configured")
	}
	unitBytes, err := storageQuotaBytes(storageAmount, strings.TrimSpace(product.Metadata["storageUnit"]))
	if err != nil {
		return OpenCloudSubscriptionQuantityStatusReply{}, err
	}
	reply := OpenCloudSubscriptionQuantityStatusReply{
		SubscriptionID:  sub.ID,
		CurrentQuantity: item.Quantity,
		MinimumQuantity: minimumOpenCloudQuantity(usedBytes, unitBytes),
	}
	if sub.PendingUpdate != nil {
		reply.Pending = true
		reply.PendingQuantity = openCloudPendingQuantity(sub)
		reply.ClientSecret = checkoutInvoiceClientSecret(sub)
	}
	return reply, nil
}

func (paymentHandler *PaymentHandler) requireOpenCloudAdministrator(
	ctx context.Context,
	tokenDetails authmanager.TokenDetails,
	subscriptionID string,
) error {
	if paymentHandler.OpenCloudConnection == nil {
		return ErrOpenCloudUnavailable
	}
	if subscriptionID == "" {
		return errors.New("subscription ID is required")
	}
	return paymentHandler.MongoDBConnection.HasOpenCloudPermission(
		ctx,
		tokenDetails,
		subscriptionID,
		[]mongodbmanager.OpenCloudRole{mongodbmanager.OpenCloudRoleAdministrator},
	)
}

func (paymentHandler *PaymentHandler) openCloudSubscriptionDetails(
	ctx context.Context,
	subscriptionID string,
) (*stripe.Subscription, *stripe.SubscriptionItem, *stripe.Product, error) {
	sub, err := paymentHandler.StripeConnection.GetSubscriptionByID(ctx, subscriptionID)
	if err != nil || sub == nil || len(sub.Items.Data) == 0 || sub.Items.Data[0].Price == nil || sub.Items.Data[0].Price.Product == nil {
		return nil, nil, nil, errors.New("OpenCloud subscription not found")
	}
	if sub.Status != stripe.SubscriptionStatusActive && sub.Status != stripe.SubscriptionStatusTrialing {
		return nil, nil, nil, ErrInvitationSubscription
	}
	if sub.PendingUpdate != nil {
		params := &stripe.SubscriptionParams{}
		params.AddExpand("latest_invoice.confirmation_secret")
		params.Context = ctx
		stripe.Key = paymentHandler.StripeConnection.Key
		sub, err = subscription.Get(sub.ID, params)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("load pending OpenCloud payment confirmation: %w", err)
		}
		if len(sub.Items.Data) == 0 || sub.Items.Data[0].Price == nil || sub.Items.Data[0].Price.Product == nil {
			return nil, nil, nil, errors.New("OpenCloud subscription not found")
		}
	}
	item := sub.Items.Data[0]
	product, err := paymentHandler.StripeConnection.GetProduct(ctx, item.Price.Product.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	if product.Metadata["productType"] != "OpenCloud" {
		return nil, nil, nil, errors.New("subscription is not an OpenCloud product")
	}
	if _, err := parsePositiveInt64(product.Metadata["storageAmount"]); err != nil {
		return nil, nil, nil, errors.New("OpenCloud storage amount is not configured")
	}
	if strings.TrimSpace(product.Metadata["storageUnit"]) == "" {
		return nil, nil, nil, errors.New("OpenCloud storage unit is not configured")
	}
	if item.Quantity < 1 {
		return nil, nil, nil, errors.New("OpenCloud subscription quantity is invalid")
	}
	return sub, item, product, nil
}

func previewOpenCloudQuantityInvoice(ctx context.Context, subscriptionID, itemID string, quantity, prorationDate int64) (*stripe.Invoice, error) {
	params := &stripe.InvoiceCreatePreviewParams{
		Subscription: stripe.String(subscriptionID),
		SubscriptionDetails: &stripe.InvoiceCreatePreviewSubscriptionDetailsParams{
			Items: []*stripe.InvoiceCreatePreviewSubscriptionDetailsItemParams{{
				ID:       stripe.String(itemID),
				Quantity: stripe.Int64(quantity),
			}},
			ProrationBehavior: stripe.String("always_invoice"),
			ProrationDate:     stripe.Int64(prorationDate),
		},
	}
	params.Context = ctx
	return invoice.CreatePreview(params)
}

func previewOpenCloudRecurringInvoice(ctx context.Context, subscriptionID, itemID string, quantity int64) (*stripe.Invoice, error) {
	params := &stripe.InvoiceCreatePreviewParams{
		Subscription: stripe.String(subscriptionID),
		SubscriptionDetails: &stripe.InvoiceCreatePreviewSubscriptionDetailsParams{
			ProrationBehavior: stripe.String("none"),
			Items: []*stripe.InvoiceCreatePreviewSubscriptionDetailsItemParams{{
				ID:       stripe.String(itemID),
				Quantity: stripe.Int64(quantity),
			}},
		},
	}
	params.Context = ctx
	return invoice.CreatePreview(params)
}

func openCloudProrationAmountDue(preview *stripe.Invoice) int64 {
	var amount int64
	for _, line := range preview.Lines.Data {
		if line.Parent == nil || line.Parent.SubscriptionItemDetails == nil || !line.Parent.SubscriptionItemDetails.Proration {
			continue
		}
		amount += line.Amount
		for _, tax := range line.Taxes {
			if tax.TaxBehavior != stripe.InvoiceLineItemTaxTaxBehaviorInclusive {
				amount += tax.Amount
			}
		}
	}
	if amount < 0 {
		return 0
	}
	return amount
}

func openCloudRecurringAmount(preview *stripe.Invoice) (int64, int64) {
	var total int64
	var taxTotal int64
	for _, line := range preview.Lines.Data {
		if line.Parent == nil || line.Parent.SubscriptionItemDetails == nil || line.Parent.SubscriptionItemDetails.Proration {
			continue
		}
		total += line.Amount
		for _, tax := range line.Taxes {
			taxTotal += tax.Amount
			if tax.TaxBehavior != stripe.InvoiceLineItemTaxTaxBehaviorInclusive {
				total += tax.Amount
			}
		}
	}
	return total, taxTotal
}

func validateOpenCloudQuantity(quantity int64) error {
	if quantity < 1 || quantity > openCloudMaximumQuantity {
		return fmt.Errorf("OpenCloud quantity must be between 1 and %d", openCloudMaximumQuantity)
	}
	return nil
}

func validateOpenCloudQuantityCapacity(quantity, usedBytes, unitBytes int64) error {
	if usedBytes < 0 {
		return errors.New("OpenCloud allocated storage is invalid")
	}
	newCapacityBytes, err := openCloudQuantityBytes(quantity, unitBytes)
	if err != nil {
		return err
	}
	if newCapacityBytes < usedBytes {
		minimumQuantity := minimumOpenCloudQuantity(usedBytes, unitBytes)
		return fmt.Errorf("total storage cannot be reduced below %d allocated units", minimumQuantity)
	}
	return nil
}

func minimumOpenCloudQuantity(usedBytes, unitBytes int64) int64 {
	if usedBytes <= 0 || unitBytes <= 0 {
		return 1
	}
	quantity := usedBytes / unitBytes
	if usedBytes%unitBytes != 0 {
		quantity++
	}
	if quantity < 1 {
		return 1
	}
	return quantity
}

func validateOpenCloudProrationDate(prorationDate int64, now time.Time) error {
	minimum := now.Add(-openCloudProrationPreviewFresh).Unix()
	maximum := now.Add(30 * time.Second).Unix()
	if prorationDate < minimum || prorationDate > maximum {
		return errors.New("OpenCloud quantity preview expired; review the change again")
	}
	return nil
}

func openCloudQuantityUpdateParams(
	itemID string,
	currentQuantity, targetQuantity, prorationDate int64,
	now time.Time,
) (*stripe.SubscriptionParams, error) {
	if itemID == "" {
		return nil, errors.New("OpenCloud subscription item ID is required")
	}
	params := &stripe.SubscriptionParams{
		Items: []*stripe.SubscriptionItemsParams{{
			ID:       stripe.String(itemID),
			Quantity: stripe.Int64(targetQuantity),
		}},
	}
	if targetQuantity > currentQuantity {
		if err := validateOpenCloudProrationDate(prorationDate, now); err != nil {
			return nil, err
		}
		params.ProrationBehavior = stripe.String("always_invoice")
		params.ProrationDate = stripe.Int64(prorationDate)
		params.PaymentBehavior = stripe.String("pending_if_incomplete")
		params.AddExpand("latest_invoice.confirmation_secret")
	} else {
		params.ProrationBehavior = stripe.String("none")
	}
	return params, nil
}

func openCloudPendingQuantity(sub *stripe.Subscription) int64 {
	if sub == nil || sub.PendingUpdate == nil || len(sub.PendingUpdate.SubscriptionItems) == 0 {
		return 0
	}
	return sub.PendingUpdate.SubscriptionItems[0].Quantity
}
