package stripemanager

import (
	"context"
	"errors"
	"strconv"

	"github.com/scalecloud/scalecloud.de-api/authmanager"
	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/subscription"
	"go.uber.org/zap"
)

func (paymentHandler *PaymentHandler) GetSubscriptionsOverview(c context.Context, tokenDetails authmanager.TokenDetails) (subscriptionOverview []SubscriptionOverviewReply, err error) {
	paymentHandler.Log.Warn("Change implementation to not use GetCustomerIDByUID for permission check")
	customerID, err := paymentHandler.GetCustomerIDByUID(c, tokenDetails.UID)
	if err != nil {
		return []SubscriptionOverviewReply{}, err
	}
	subscriptions := []SubscriptionOverviewReply{}
	stripe.Key = paymentHandler.StripeConnection.Key
	params := &stripe.SubscriptionListParams{
		Customer: stripe.String(customerID),
	}
	iter := subscription.List(params)
	for iter.Next() {
		subscription := iter.Subscription()
		if !subscriptionVisibleInDashboard(subscription.Status) {
			continue
		}
		paymentHandler.Log.Debug("Subscription", zap.Any("subscription", subscription.Customer.ID))
		subscriptionOverview, err := paymentHandler.StripeConnection.mapSubscriptionToSubscriptionOverview(c, subscription)
		if err != nil {
			return []SubscriptionOverviewReply{}, errors.New("subscription not found")
		}
		if subscriptionOverview.ProductType == string(ProductOpenCloud) {
			members, err := paymentHandler.MongoDBConnection.GetOpenCloudMembers(c, subscriptionOverview.ID)
			if err != nil {
				return []SubscriptionOverviewReply{}, err
			}
			resources, err := paymentHandler.MongoDBConnection.GetOpenCloudResourcesBySubscription(c, subscriptionOverview.ID)
			if err != nil {
				return []SubscriptionOverviewReply{}, err
			}
			subscriptionOverview.UserCount, subscriptionOverview.SpaceCount = openCloudDashboardCounts(members, resources)
		}
		subscriptionOverview.CustomName, err = paymentHandler.MongoDBConnection.GetSubscriptionCustomName(c, subscriptionOverview.ID)
		if err != nil {
			return []SubscriptionOverviewReply{}, err
		}
		subscriptionOverview.CanEditCustomName, err = paymentHandler.canManageSubscriptionCustomName(c, tokenDetails.UID, subscriptionOverview.ID)
		if err != nil {
			return []SubscriptionOverviewReply{}, err
		}
		subscriptions = append(subscriptions, subscriptionOverview)
	}
	if len(subscriptions) == 0 {
		paymentHandler.Log.Info("customer with no visible subscriptions found", zap.String("customerID", customerID))
	}
	return subscriptions, nil
}

func subscriptionVisibleInDashboard(status stripe.SubscriptionStatus) bool {
	switch status {
	case stripe.SubscriptionStatusIncomplete,
		stripe.SubscriptionStatusIncompleteExpired,
		stripe.SubscriptionStatusCanceled:
		return false
	default:
		return true
	}
}

func openCloudDashboardCounts(members []mongodbmanager.OpenCloudMember, resources []mongodbmanager.OpenCloudResourceRegistry) (int64, int64) {
	var userCount int64
	for _, member := range members {
		switch member.Status {
		case mongodbmanager.OpenCloudMemberActive, mongodbmanager.OpenCloudMemberPending, mongodbmanager.OpenCloudMemberClaiming:
			userCount++
		}
	}

	var spaceCount int64
	for _, resource := range resources {
		if resource.ResourceType == "space" && resource.Scope == openCloudAllocatedSpaceScope {
			spaceCount++
		}
	}
	return userCount, spaceCount
}

func (paymentHandler *PaymentHandler) canManageSubscriptionCustomName(ctx context.Context, uid, subscriptionID string) (bool, error) {
	member, err := paymentHandler.MongoDBConnection.GetOpenCloudMember(ctx, subscriptionID, uid)
	if err != nil {
		return false, err
	}
	if member.SubscriptionID != "" {
		if member.Status != mongodbmanager.OpenCloudMemberActive {
			return false, nil
		}
		return mongodbmanager.ContainsOpenCloudRole(member, []mongodbmanager.OpenCloudRole{mongodbmanager.OpenCloudRoleAdministrator}), nil
	}
	seat, err := paymentHandler.MongoDBConnection.GetSeat(ctx, subscriptionID, uid)
	if err != nil {
		return false, err
	}
	return mongodbmanager.ContainsRole(seat, []mongodbmanager.Role{mongodbmanager.RoleAdministrator}), nil
}

func (paymentHandler *PaymentHandler) GetOpenCloudSubscriptionChoices(ctx context.Context, tokenDetails authmanager.TokenDetails) ([]OpenCloudSubscriptionChoice, error) {
	subscriptionIDs, err := paymentHandler.MongoDBConnection.GetOpenCloudAdminSubscriptionIDsByUID(ctx, tokenDetails.UID)
	if err != nil {
		return nil, err
	}
	choices := make([]OpenCloudSubscriptionChoice, 0, len(subscriptionIDs))
	for _, subscriptionID := range subscriptionIDs {
		sub, err := paymentHandler.StripeConnection.GetSubscriptionByID(ctx, subscriptionID)
		if err != nil {
			return nil, err
		}
		if sub == nil || (sub.Status != stripe.SubscriptionStatusActive && sub.Status != stripe.SubscriptionStatusTrialing) {
			continue
		}
		if sub.Items == nil || len(sub.Items.Data) == 0 || sub.Items.Data[0].Price == nil || sub.Items.Data[0].Price.Product == nil {
			return nil, errors.New("OpenCloud subscription product is missing")
		}
		product, err := paymentHandler.StripeConnection.GetProduct(ctx, sub.Items.Data[0].Price.Product.ID)
		if err != nil {
			return nil, err
		}
		if product.Metadata["productType"] != string(ProductOpenCloud) {
			return nil, errors.New("OpenCloud member is linked to a non-OpenCloud subscription")
		}
		customName, err := paymentHandler.MongoDBConnection.GetSubscriptionCustomName(ctx, subscriptionID)
		if err != nil {
			return nil, err
		}
		choices = append(choices, OpenCloudSubscriptionChoice{ID: subscriptionID, CustomName: customName})
	}
	return choices, nil
}

func (paymentHandler *PaymentHandler) UpdateSubscriptionCustomName(ctx context.Context, tokenDetails authmanager.TokenDetails, request UpdateSubscriptionCustomNameRequest) error {
	member, err := paymentHandler.MongoDBConnection.GetOpenCloudMember(ctx, request.SubscriptionID, tokenDetails.UID)
	if err != nil {
		return err
	}
	if member.SubscriptionID != "" {
		if member.Status != mongodbmanager.OpenCloudMemberActive {
			return errors.New("Forbidden")
		}
		if err := paymentHandler.MongoDBConnection.HasOpenCloudPermission(ctx, tokenDetails, request.SubscriptionID, []mongodbmanager.OpenCloudRole{mongodbmanager.OpenCloudRoleAdministrator}); err != nil {
			return err
		}
	} else if err := paymentHandler.MongoDBConnection.HasPermission(ctx, tokenDetails, request.SubscriptionID, []mongodbmanager.Role{mongodbmanager.RoleAdministrator}); err != nil {
		return err
	}
	return paymentHandler.MongoDBConnection.SetSubscriptionCustomName(ctx, request.SubscriptionID, request.CustomName)
}

func (stripeConnection *StripeConnection) mapSubscriptionToSubscriptionOverview(c context.Context, subscription *stripe.Subscription) (reply SubscriptionOverviewReply, err error) {
	reply.ID = subscription.ID
	productID := subscription.Items.Data[0].Price.Product.ID
	stripeConnection.Log.Debug("Product ID", zap.String("productID", productID))

	product, err := stripeConnection.GetProduct(c, productID)
	if err != nil {
		return SubscriptionOverviewReply{}, errors.New("product not found")
	}
	reply.ProductName = product.Name

	reply.Acive = &product.Active

	metaData := product.Metadata
	if metaData == nil {
		return SubscriptionOverviewReply{}, errors.New("product metadata not found")
	}
	storageAmount, ok := metaData["storageAmount"]
	if !ok {
		return SubscriptionOverviewReply{}, errors.New("storage amount not found")
	}
	iStorageAmount, err := strconv.Atoi(storageAmount)
	if err != nil {
		stripeConnection.Log.Warn("Error converting storage amount to int", zap.Error(err))
		return SubscriptionOverviewReply{}, errors.New("error converting storage amount")
	}
	reply.StorageAmount = iStorageAmount
	productType, ok := metaData["productType"]
	if !ok {
		return SubscriptionOverviewReply{}, errors.New("productType not found")
	}
	reply.ProductType = productType

	reply.UserCount = subscription.Items.Data[0].Quantity
	reply.SubscriptionQuantity = subscription.Items.Data[0].Quantity
	reply.SubscriptionStatus = string(subscription.Status)
	reply.CancelAtPeriodEnd = subscription.CancelAtPeriodEnd
	return reply, nil
}
