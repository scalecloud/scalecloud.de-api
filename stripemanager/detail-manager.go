package stripemanager

import (
	"context"
	"errors"
	"strconv"

	"github.com/scalecloud/scalecloud.de-api/authmanager"
	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
	"github.com/stripe/stripe-go/v87"
	"go.uber.org/zap"
)

func (paymentHandler *PaymentHandler) GetSubscriptionDetailByID(c context.Context, tokenDetails authmanager.TokenDetails, subscriptionID string) (SubscriptionDetailReply, error) {
	seat, err := paymentHandler.MongoDBConnection.GetSeat(c, subscriptionID, tokenDetails.UID)
	if err != nil {
		return SubscriptionDetailReply{}, err
	}
	if !canViewSynologySubscriptionDetail(seat) {
		member, memberErr := paymentHandler.MongoDBConnection.GetOpenCloudMember(c, subscriptionID, tokenDetails.UID)
		if memberErr != nil {
			return SubscriptionDetailReply{}, memberErr
		}
		if !canViewOpenCloudSubscriptionDetail(member) {
			return SubscriptionDetailReply{}, errors.New("Forbidden")
		}
	}
	return paymentHandler.getSubscriptionDetail(c, tokenDetails, subscriptionID)
}

func canViewSynologySubscriptionDetail(seat mongodbmanager.Seat) bool {
	return seat.SubscriptionID != "" && seat.Status == mongodbmanager.SeatStatusActive
}

func (paymentHandler *PaymentHandler) getSubscriptionDetail(c context.Context, tokenDetails authmanager.TokenDetails, subscriptionID string) (SubscriptionDetailReply, error) {
	stripe.Key = paymentHandler.StripeConnection.Key
	subscription, err := paymentHandler.StripeConnection.GetSubscriptionByID(c, subscriptionID)
	if err != nil {
		return SubscriptionDetailReply{}, errors.New("subscription not found")
	}
	paymentHandler.Log.Debug("subscription", zap.Any("subscription", subscription))
	subscriptionDetailReply, err := paymentHandler.StripeConnection.mapSubscriptionItemToSubscriptionDetail(c, subscription)
	if err != nil {
		return SubscriptionDetailReply{}, err
	}
	subscriptionDetailReply.CustomName, err = paymentHandler.MongoDBConnection.GetSubscriptionCustomName(c, subscriptionID)
	if err != nil {
		return SubscriptionDetailReply{}, err
	}
	subscriptionDetailReply.CanEditCustomName, err = paymentHandler.canManageSubscriptionCustomName(c, tokenDetails.UID, subscriptionID)
	if err != nil {
		return SubscriptionDetailReply{}, err
	}
	return subscriptionDetailReply, nil
}

func canViewOpenCloudSubscriptionDetail(member mongodbmanager.OpenCloudMember) bool {
	return member.SubscriptionID != "" &&
		member.Status == mongodbmanager.OpenCloudMemberActive &&
		mongodbmanager.ContainsOpenCloudRole(member, []mongodbmanager.OpenCloudRole{
			mongodbmanager.OpenCloudRoleAdministrator,
			mongodbmanager.OpenCloudRoleBilling,
		})
}

func (paymentHandler *PaymentHandler) GetCancelState(c context.Context, tokenDetails authmanager.TokenDetails, subscriptionID string) (CancelStateReply, error) {
	err := paymentHandler.MongoDBConnection.HasPermission(c, tokenDetails, subscriptionID, []mongodbmanager.Role{mongodbmanager.RoleAdministrator})
	if err != nil {
		return CancelStateReply{}, err
	}
	stripe.Key = paymentHandler.StripeConnection.Key
	subscription, err := paymentHandler.StripeConnection.GetSubscriptionByID(c, subscriptionID)
	if err != nil {
		return CancelStateReply{}, errors.New("subscription not found")
	}
	paymentHandler.Log.Debug("subscription", zap.Any("subscription", subscription))
	return CancelStateReply{
		SubscriptionID:    subscription.ID,
		CancelAtPeriodEnd: &subscription.CancelAtPeriodEnd,
	}, nil
}

func (stripeConnection *StripeConnection) mapSubscriptionItemToSubscriptionDetail(c context.Context, subscription *stripe.Subscription) (reply SubscriptionDetailReply, err error) {
	reply.ID = subscription.ID
	productID := subscription.Items.Data[0].Price.Product.ID
	stripeConnection.Log.Debug("Product ID", zap.String("productID", productID))

	prod, err := stripeConnection.GetProduct(c, productID)
	if err != nil {
		return SubscriptionDetailReply{}, errors.New("product not found")
	}
	reply.ProductName = prod.Name

	reply.Active = &prod.Active

	metaData := prod.Metadata
	if metaData == nil {
		return SubscriptionDetailReply{}, errors.New("product metadata not found")
	}
	storageAmount, ok := metaData["storageAmount"]
	if !ok {
		return SubscriptionDetailReply{}, errors.New("storage amount not found")
	}
	iStorageAmount, err := strconv.Atoi(storageAmount)
	if err != nil {
		return SubscriptionDetailReply{}, errors.New("error converting storage amount to int")
	}
	reply.StorageAmount = iStorageAmount
	productType, ok := metaData["productType"]
	if !ok {
		return SubscriptionDetailReply{}, errors.New("ProductType not found")
	}
	reply.ProductType = productType
	reply.StorageUnit = metaData["storageUnit"]

	reply.UserCount = subscription.Items.Data[0].Quantity

	pri, err := stripeConnection.GetPrice(c, subscription.Items.Data[0].Price.Product.ID)
	if err != nil {
		return SubscriptionDetailReply{}, errors.New("price not found")
	}

	reply.PricePerMonth = pri.UnitAmount

	reply.Currency = string(pri.Currency)

	reply.CancelAtPeriodEnd = &subscription.CancelAtPeriodEnd

	reply.CancelAt = subscription.CancelAt

	reply.Status = string(subscription.Status)

	reply.TrialEnd = subscription.TrialEnd

	if len(subscription.Items.Data) > 0 {
		reply.CurrentPeriodEnd = subscription.Items.Data[0].CurrentPeriodEnd
	} else {
		return SubscriptionDetailReply{}, errors.New("no subscription items found")
	}

	return reply, nil
}
