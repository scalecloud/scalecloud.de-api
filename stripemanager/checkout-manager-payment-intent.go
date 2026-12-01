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
	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/invoice"
	"github.com/stripe/stripe-go/v87/subscription"
	"go.uber.org/zap"
)

func (paymentHandler *PaymentHandler) CreateCheckoutSubscription(c context.Context, tokenDetails authmanager.TokenDetails, checkoutCreateSubscriptionRequest CheckoutCreateSubscriptionRequest) (CheckoutCreateSubscriptionReply, error) {
	if checkoutCreateSubscriptionRequest.Quantity < 1 || checkoutCreateSubscriptionRequest.Quantity > 999 {
		return CheckoutCreateSubscriptionReply{}, errors.New("quantity must be between 1 and 999")
	}
	if !isValidCheckoutID(checkoutCreateSubscriptionRequest.CheckoutID) {
		return CheckoutCreateSubscriptionReply{}, errors.New("checkoutID must be a UUID")
	}
	stripe.Key = paymentHandler.StripeConnection.Key
	price, err := paymentHandler.StripeConnection.GetPrice(c, checkoutCreateSubscriptionRequest.ProductID)
	if err != nil {
		return CheckoutCreateSubscriptionReply{}, err
	}
	cus, err := paymentHandler.GetCustomerByUID(c, tokenDetails.UID)
	if err != nil {
		return CheckoutCreateSubscriptionReply{}, err
	}
	paymentMethod, err := paymentHandler.StripeConnection.GetDefaultPaymentMethod(c, cus)
	if err != nil {
		return CheckoutCreateSubscriptionReply{}, err
	}
	product, err := paymentHandler.StripeConnection.GetProduct(c, checkoutCreateSubscriptionRequest.ProductID)
	if err != nil {
		return CheckoutCreateSubscriptionReply{}, err
	}
	productType := ProductType(product.Metadata["productType"])
	if productType != ProductOpenCloud && productType != ProductSynology {
		return CheckoutCreateSubscriptionReply{}, errors.New("unsupported checkout product type")
	}
	if checkoutCreateSubscriptionRequest.AllocationPlan != "" {
		if productType != ProductOpenCloud {
			return CheckoutCreateSubscriptionReply{}, errors.New("allocationPlan is only supported for OpenCloud")
		}
		if err := validateOpenCloudAllocationPlan(checkoutCreateSubscriptionRequest.AllocationPlan, checkoutCreateSubscriptionRequest.Quantity); err != nil {
			return CheckoutCreateSubscriptionReply{}, err
		}
	}
	hasPreviousSubscription, existingCheckout, err := checkoutSubscriptionHistory(
		c, cus.ID, checkoutCreateSubscriptionRequest.ProductID, checkoutCreateSubscriptionRequest.CheckoutID,
	)
	if err != nil {
		return CheckoutCreateSubscriptionReply{}, err
	}
	if existingCheckout != nil && !checkoutSubscriptionMatchesRequest(
		existingCheckout,
		tokenDetails.UID,
		checkoutCreateSubscriptionRequest.CheckoutID,
		checkoutCreateSubscriptionRequest.ProductID,
		checkoutCreateSubscriptionRequest.Quantity,
		checkoutCreateSubscriptionRequest.AllocationPlan,
	) {
		return CheckoutCreateSubscriptionReply{}, errors.New("checkoutID was already used for a different order")
	}

	var sub *stripe.Subscription
	if existingCheckout != nil {
		params := &stripe.SubscriptionParams{}
		params.Context = c
		params.AddExpand("latest_invoice.payments.data.payment.payment_intent")
		sub, err = subscription.Get(existingCheckout.ID, params)
	} else {
		iTrialPeriodDays, _, trialErr := paymentHandler.trialForCheckout(
			c, checkoutCreateSubscriptionRequest.Quantity, paymentMethod, product, cus, hasPreviousSubscription,
		)
		if trialErr != nil {
			return CheckoutCreateSubscriptionReply{}, trialErr
		}
		subscriptionMetadata := map[string]string{
			"authentik_subject": tokenDetails.UID,
			"customer_email":    tokenDetails.EMail,
			"email_verified":    strconv.FormatBool(tokenDetails.EmailVerified),
			"product_type":      string(productType),
			"checkout_id":       checkoutCreateSubscriptionRequest.CheckoutID,
		}
		for key, value := range checkoutAllocationPlanMetadata(checkoutCreateSubscriptionRequest.AllocationPlan) {
			subscriptionMetadata[key] = value
		}
		subscriptionParams := &stripe.SubscriptionParams{
			Customer:        stripe.String(cus.ID),
			PaymentBehavior: stripe.String("default_incomplete"),
			Metadata:        subscriptionMetadata,
			Items: []*stripe.SubscriptionItemsParams{
				{
					Price:    stripe.String(price.ID),
					Quantity: stripe.Int64(checkoutCreateSubscriptionRequest.Quantity),
				},
			},
		}
		subscriptionParams.Context = c
		subscriptionParams.AddExpand("latest_invoice.payments.data.payment.payment_intent")
		subscriptionParams.SetIdempotencyKey(checkoutSubscriptionIdempotencyKey(cus.ID, checkoutCreateSubscriptionRequest.CheckoutID))
		if iTrialPeriodDays > 0 {
			subscriptionParams.TrialPeriodDays = stripe.Int64(iTrialPeriodDays)
		}
		sub, err = subscription.New(subscriptionParams)
		if err != nil {
			paymentHandler.Log.Error("Error creating subscription", zap.Error(err))
			return CheckoutCreateSubscriptionReply{}, err
		}
	}
	if err != nil {
		return CheckoutCreateSubscriptionReply{}, err
	}
	if checkoutCreateSubscriptionRequest.AllocationPlan != "" {
		if err := paymentHandler.MongoDBConnection.SetSubscriptionAllocationPlan(
			c, sub.ID, checkoutCreateSubscriptionRequest.AllocationPlan,
		); err != nil {
			return CheckoutCreateSubscriptionReply{}, fmt.Errorf("store subscription allocation plan: %w", err)
		}
	}
	paymentHandler.Log.Info("Subscription created.", zap.Any("subscriptionID", sub.ID), zap.Any("status", sub.Status))
	switch sub.Status {
	case stripe.SubscriptionStatusIncomplete, stripe.SubscriptionStatusIncompleteExpired:
		paymentHandler.Log.Warn("Subscription requires payment confirmation.", zap.Any("subscriptionID", sub.ID), zap.Any("status", sub.Status))
	case stripe.SubscriptionStatusActive, stripe.SubscriptionStatusTrialing:
		paymentHandler.Log.Info("Subscription awaits verified webhook provisioning.", zap.String("subscriptionID", sub.ID))
	default:
		return CheckoutCreateSubscriptionReply{}, fmt.Errorf("unexpected subscription status %q", sub.Status)
	}
	checkoutSubscriptionModel := CheckoutCreateSubscriptionReply{
		Status:         string(sub.Status),
		SubscriptionID: sub.ID,
		ProductName:    product.Name,
		EMail:          tokenDetails.EMail,
		TrialEnd:       sub.TrialEnd,
	}
	if sub.LatestInvoice != nil && sub.LatestInvoice.Payments != nil {
		for _, invoicePayment := range sub.LatestInvoice.Payments.Data {
			if invoicePayment.Payment != nil && invoicePayment.Payment.PaymentIntent != nil {
				checkoutSubscriptionModel.ClientSecret = invoicePayment.Payment.PaymentIntent.ClientSecret
				break
			}
		}
	}
	return checkoutSubscriptionModel, nil
}

func checkoutSubscriptionIdempotencyKey(customerID, checkoutID string) string {
	hash := sha256.Sum256([]byte(fmt.Sprintf("%s:%s", customerID, checkoutID)))
	return "scalecloud-checkout-" + hex.EncodeToString(hash[:])
}

func (paymentHandler *PaymentHandler) GetCheckoutSubscriptionStatus(ctx context.Context, tokenDetails authmanager.TokenDetails, request CheckoutSubscriptionStatusRequest) (CheckoutSubscriptionStatusReply, error) {
	if request.SubscriptionID == "" {
		return CheckoutSubscriptionStatusReply{}, errors.New("subscriptionID is required")
	}
	customerID, err := paymentHandler.GetCustomerIDByUID(ctx, tokenDetails.UID)
	if err != nil {
		return CheckoutSubscriptionStatusReply{}, err
	}
	stripe.Key = paymentHandler.StripeConnection.Key
	params := &stripe.SubscriptionParams{}
	params.Context = ctx
	params.AddExpand("latest_invoice.payments.data.payment.payment_intent")
	sub, err := subscription.Get(request.SubscriptionID, params)
	if err != nil {
		return CheckoutSubscriptionStatusReply{}, err
	}
	if sub.Customer == nil || sub.Customer.ID != customerID {
		return CheckoutSubscriptionStatusReply{}, errors.New("subscription does not belong to the authenticated customer")
	}
	if sub.Items == nil || len(sub.Items.Data) == 0 || sub.Items.Data[0].Price == nil ||
		sub.Items.Data[0].Price.Product == nil || sub.Items.Data[0].Price.Product.ID == "" {
		return CheckoutSubscriptionStatusReply{}, errors.New("subscription product is missing")
	}
	product, err := paymentHandler.StripeConnection.GetProduct(ctx, sub.Items.Data[0].Price.Product.ID)
	if err != nil {
		return CheckoutSubscriptionStatusReply{}, err
	}
	status := string(sub.Status)
	if sub.Status == stripe.SubscriptionStatusActive {
		if sub.LatestInvoice == nil || sub.LatestInvoice.ID == "" {
			status = "processing"
		} else if err := checkLatestInvoicePaid(ctx, sub.LatestInvoice.ID); err != nil {
			if errors.Is(err, errCheckoutInvoiceNotPaid) {
				status = "processing"
			} else {
				return CheckoutSubscriptionStatusReply{}, err
			}
		}
	} else if sub.Status == stripe.SubscriptionStatusIncomplete && sub.LatestInvoice != nil && sub.LatestInvoice.ID != "" {
		if err := checkLatestInvoicePaid(ctx, sub.LatestInvoice.ID); err != nil && !errors.Is(err, errCheckoutInvoiceNotPaid) {
			return CheckoutSubscriptionStatusReply{}, err
		} else if err == nil {
			status = "processing"
		}
	}
	return CheckoutSubscriptionStatusReply{
		Status:         status,
		SubscriptionID: sub.ID,
		ProductName:    product.Name,
		TrialEnd:       sub.TrialEnd,
	}, nil
}

var errCheckoutInvoiceNotPaid = errors.New("latest checkout invoice is not paid")

func checkLatestInvoicePaid(ctx context.Context, invoiceID string) error {
	params := &stripe.InvoiceParams{}
	params.Context = ctx
	latestInvoice, err := invoice.Get(invoiceID, params)
	if err != nil {
		return err
	}
	if latestInvoice.Status != stripe.InvoiceStatusPaid {
		return errCheckoutInvoiceNotPaid
	}
	return nil
}

func CreateCheckoutOwner(c context.Context, sub *stripe.Subscription, tokenDetails authmanager.TokenDetails, paymentHandler *PaymentHandler, productType ProductType, productMetadata map[string]string) error {
	if sub == nil || sub.ID == "" {
		return errors.New("subscription is required to provision its owner")
	}
	if productType == ProductOpenCloud {
		member, err := paymentHandler.MongoDBConnection.GetOpenCloudMember(c, sub.ID, tokenDetails.UID)
		if err != nil {
			return err
		}
		if member.SubscriptionID != "" {
			return nil
		}
	} else {
		seat, err := paymentHandler.MongoDBConnection.GetSeat(c, sub.ID, tokenDetails.UID)
		if err != nil {
			return err
		}
		if seat.SubscriptionID != "" {
			return nil
		}
	}
	var initialStorageBytes int64
	if productType == ProductOpenCloud {
		if sub.Items == nil || len(sub.Items.Data) == 0 {
			return errors.New("OpenCloud subscription storage quantity is missing")
		}
		var err error
		initialStorageBytes, err = openCloudInitialOwnerStorageBytes(sub.Items.Data[0].Quantity, productMetadata)
		if err != nil {
			return err
		}
	}
	emailVerified := tokenDetails.EmailVerified
	seat := mongodbmanager.Seat{
		SubscriptionID: sub.ID,
		UID:            tokenDetails.UID,
		EMail:          tokenDetails.EMail,
		EMailVerified:  &emailVerified,
		Status:         mongodbmanager.SeatStatusActive,
		Roles: []mongodbmanager.Role{
			mongodbmanager.RoleOwner,
			mongodbmanager.RoleAdministrator,
			mongodbmanager.RoleBilling,
			mongodbmanager.RoleUser,
		},
	}
	user, err := paymentHandler.AuthentikConnection.FindUserByEmail(c, seat.EMail)
	if err != nil {
		return err
	}
	if user.PK == 0 {
		return errors.New("authentik user not found")
	}
	if !user.IsActive {
		return errors.New("owner Authentik account is inactive")
	}
	if err := paymentHandler.AuthentikConnection.AddUserPKToSubscription(c, sub.ID, user.PK); err != nil {
		return err
	}
	var createErr error
	if productType == ProductOpenCloud {
		createErr = paymentHandler.MongoDBConnection.CreateOpenCloudMember(c, mongodbmanager.OpenCloudMember{
			SubscriptionID: sub.ID,
			UID:            tokenDetails.UID,
			EMail:          tokenDetails.EMail,
			EMailVerified:  &emailVerified,
			Roles: []mongodbmanager.OpenCloudRole{
				mongodbmanager.OpenCloudRoleOwner,
				mongodbmanager.OpenCloudRoleAdministrator,
				mongodbmanager.OpenCloudRoleBilling,
			},
			Status:                mongodbmanager.OpenCloudMemberActive,
			AuthentikUserPK:       user.PK,
			OpenCloudStorageBytes: initialStorageBytes,
		})
	} else {
		seat.AuthentikUserPK = user.PK
		createErr = paymentHandler.MongoDBConnection.CreateSeat(c, seat)
	}
	if createErr != nil {
		if removeErr := paymentHandler.AuthentikConnection.RemoveUserFromSubscription(c, sub.ID, user.PK); removeErr != nil {
			paymentHandler.Log.Error("Could not roll back owner group membership after seat creation failed", zap.Error(removeErr))
		}
		return createErr
	}
	return nil
}

func openCloudInitialOwnerStorageBytes(quantity int64, productMetadata map[string]string) (int64, error) {
	if quantity < 1 {
		return 0, errors.New("OpenCloud subscription quantity must be at least one")
	}
	storageAmount, err := parsePositiveInt64(productMetadata["storageAmount"])
	if err != nil {
		return 0, errors.New("OpenCloud storage amount is not configured")
	}
	unitBytes, err := storageQuotaBytes(storageAmount, productMetadata["storageUnit"])
	if err != nil {
		return 0, err
	}
	return openCloudQuantityBytes(quantity, unitBytes)
}

func (paymentHandler *PaymentHandler) GetCheckoutProduct(c context.Context, tokenDetails authmanager.TokenDetails, checkoutProductRequest CheckoutProductRequest) (CheckoutProductReply, error) {
	stripe.Key = paymentHandler.StripeConnection.Key
	price, err := paymentHandler.StripeConnection.GetPrice(c, checkoutProductRequest.ProductID)
	if err != nil {
		return CheckoutProductReply{}, err
	}
	currency := strings.ToUpper(string(price.Currency))
	product, err := paymentHandler.StripeConnection.GetProduct(c, checkoutProductRequest.ProductID)
	if err != nil {
		return CheckoutProductReply{}, err
	}
	if product.Metadata == nil {
		return CheckoutProductReply{}, errors.New("product metadata not found")
	}
	cus, err := paymentHandler.GetCustomerByUID(c, tokenDetails.UID)
	if err != nil {
		return CheckoutProductReply{}, err
	}
	paymentMethod, err := paymentHandler.StripeConnection.GetDefaultPaymentMethod(c, cus)
	hasValidPaymentMethod := true
	if err != nil {
		if err == ErrDefaultPaymentMethodNotFound {
			hasValidPaymentMethod = false
		} else {
			return CheckoutProductReply{}, err
		}
	}
	iTrialPeriodDays, err := paymentHandler.getTrialDaysForCustomer(c, 1, paymentMethod, product, cus)
	if err != nil {
		return CheckoutProductReply{}, err
	}
	metaDataProduct := product.Metadata
	if metaDataProduct == nil {
		return CheckoutProductReply{}, errors.New("product metadata not found")
	}
	storageAmount, ok := metaDataProduct["storageAmount"]
	if !ok {
		return CheckoutProductReply{}, errors.New("storageAmount not found for priceID: " + price.ID)
	}
	iStorageAmount, err := strconv.ParseInt(storageAmount, 10, 64)
	if err != nil {
		paymentHandler.Log.Warn("Error converting storageAmount to int", zap.Error(err))
		return CheckoutProductReply{}, errors.New("error converting storageAmount")
	}
	storageUnit, ok := metaDataProduct["storageUnit"]
	if !ok {
		return CheckoutProductReply{}, errors.New("StorageUnit not found for priceID: " + price.ID)
	}
	productName := product.Name
	if productName == "" {
		return CheckoutProductReply{}, errors.New("Product name not found for priceID: " + price.ID)
	}
	checkoutProductReply := CheckoutProductReply{
		ProductID:             checkoutProductRequest.ProductID,
		Name:                  productName,
		StorageAmount:         iStorageAmount,
		StorageUnit:           storageUnit,
		TrialDays:             iTrialPeriodDays,
		PricePerMonth:         price.UnitAmount,
		Currency:              currency,
		HasValidPaymentMethod: &hasValidPaymentMethod,
	}
	return checkoutProductReply, nil
}
