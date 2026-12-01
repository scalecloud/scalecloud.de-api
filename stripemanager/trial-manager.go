package stripemanager

import (
	"context"
	"errors"
	"strconv"

	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
	"github.com/stripe/stripe-go/v87"
	"go.uber.org/zap"
)

func TrialFor(productTrialDays, quantity int64, hadBefore bool) (days int64, reason string) {
	switch {
	case productTrialDays <= 0:
		return 0, ""
	case hadBefore:
		return 0, "already_used"
	case quantity != 1:
		return 0, "quantity"
	default:
		return productTrialDays, ""
	}
}

func (paymentHandler *PaymentHandler) getTrialDaysForCustomer(ctx context.Context, quantity int64, paymentMethod *stripe.PaymentMethod, product *stripe.Product, customer *stripe.Customer) (int64, error) {
	days, _, err := paymentHandler.trialForCheckout(ctx, quantity, paymentMethod, product, customer, false)
	return days, err
}

func (paymentHandler *PaymentHandler) trialForCheckout(ctx context.Context, quantity int64, paymentMethod *stripe.PaymentMethod, product *stripe.Product, customer *stripe.Customer, hadSubscription bool) (int64, string, error) {
	if product == nil || customer == nil {
		return 0, "", errors.New("product and customer are required to calculate trial eligibility")
	}
	trialPeriodDays, ok := product.Metadata["trialPeriodDays"]
	if !ok {
		return 0, "", errors.New("trialPeriodDays not found for product: " + product.ID)
	}
	productTrialDays, err := strconv.ParseInt(trialPeriodDays, 10, 64)
	if err != nil || productTrialDays < 0 {
		paymentHandler.Log.Error("Invalid trialPeriodDays product metadata", zap.Error(err))
		return 0, "", errors.New("invalid trialPeriodDays")
	}
	hadTrial, err := paymentHandler.hadTrialBefore(ctx, paymentMethod, product, customer)
	if err != nil {
		return 0, "", err
	}
	days, reason := TrialFor(productTrialDays, quantity, hadTrial || hadSubscription)
	return days, reason, nil
}

func (paymentHandler *PaymentHandler) hadTrialBefore(ctx context.Context, paymentMethod *stripe.PaymentMethod, product *stripe.Product, customer *stripe.Customer) (bool, error) {
	if product == nil || customer == nil || customer.ID == "" {
		return false, errors.New("product and customer are required to check trial history")
	}
	productType, ok := product.Metadata["productType"]
	if !ok || productType == "" {
		return false, errors.New("productType not found for product: " + product.ID)
	}
	filter := mongodbmanager.TrialFilter{
		ProductType: productType,
		CustomerID:  customer.ID,
	}
	if paymentMethod != nil {
		if paymentMethod.Card != nil {
			filter.PaymentCardFingerprint = paymentMethod.Card.Fingerprint
		}
		if paymentMethod.Paypal != nil {
			filter.PaymentPayPalEMail = paymentMethod.Paypal.PayerEmail
		}
		if paymentMethod.SEPADebit != nil {
			filter.PaymentSEPAFingerprint = paymentMethod.SEPADebit.Fingerprint
		}
	}
	trial, err := paymentHandler.MongoDBConnection.GetTrial(ctx, filter)
	if err != nil {
		return false, err
	}
	return trial.SubscriptionID != "", nil
}
