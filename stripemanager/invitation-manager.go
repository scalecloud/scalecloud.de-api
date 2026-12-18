package stripemanager

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/scalecloud/scalecloud.de-api/authentikmanager"
	"github.com/scalecloud/scalecloud.de-api/authmanager"
	"github.com/scalecloud/scalecloud.de-api/emailmanager"
	"github.com/scalecloud/scalecloud.de-api/mongodbmanager"
	"github.com/stripe/stripe-go/v87"
	"go.uber.org/zap"
)

var (
	ErrInvitationUnavailable     = errors.New("invitation is invalid, expired, or already claimed")
	ErrInvitationEmailMismatch   = errors.New("signed-in email does not match the invitation")
	ErrInvitationEmailUnverified = errors.New("signed-in email is not verified")
	ErrInvitationSubscription    = errors.New("invitation subscription is unavailable")
)

const seatInvitationLifetime = 7 * 24 * time.Hour

type invitationClaimStore interface {
	GetSeatByInvitationTokenHash(context.Context, string) (mongodbmanager.Seat, error)
	BeginSeatClaim(context.Context, string, string, string, int64, time.Time) (mongodbmanager.Seat, error)
	CompleteSeatClaim(context.Context, string, string) error
	GetSeat(context.Context, string, string) (mongodbmanager.Seat, error)
}

type invitationClaimAuthentik interface {
	FindUserByEmail(context.Context, string) (authentikmanager.User, error)
	AddUserPKToSubscription(context.Context, string, int64) error
	RemoveUserFromSubscription(context.Context, string, int64) error
}

type invitationClaimStripe interface {
	GetSubscriptionByID(context.Context, string) (*stripe.Subscription, error)
	GetProduct(context.Context, string) (*stripe.Product, error)
}

type invitationClaimDependencies struct {
	store     invitationClaimStore
	authentik invitationClaimAuthentik
	stripe    invitationClaimStripe
	logger    *zap.Logger
}

type invitationCreateStore interface {
	CreatePendingSeatWithinCapacity(context.Context, mongodbmanager.Seat, int64) error
	DeletePendingSeatByInvitationTokenHash(context.Context, string) error
}

type invitationCreateOpenCloudStore interface {
	CreatePendingOpenCloudMemberWithinCapacity(context.Context, mongodbmanager.OpenCloudMember, func() (int64, int64, error)) error
	DeletePendingOpenCloudMemberByInvitationTokenHash(context.Context, string) error
}

type invitationCreateStripe interface {
	GetSubscriptionByID(context.Context, string) (*stripe.Subscription, error)
	GetProduct(context.Context, string) (*stripe.Product, error)
}

type invitationCreateMailer interface {
	SendEMail(emailmanager.EMail) error
}

type invitationCreateDependencies struct {
	store        invitationCreateStore
	stripe       invitationCreateStripe
	mailer       invitationCreateMailer
	claimURL     string
	inviterEmail string
	logger       *zap.Logger
}

func (paymentHandler *PaymentHandler) CreateSeatInvitation(ctx context.Context, subscriptionID, email, inviterEmail string, roles []mongodbmanager.Role, maxSeats int64) (AddSeatReply, error) {
	return createSeatInvitation(ctx, invitationCreateDependencies{
		store:        paymentHandler.MongoDBConnection,
		stripe:       paymentHandler.StripeConnection,
		mailer:       paymentHandler.EMailConnection,
		claimURL:     paymentHandler.InvitationClaimURL,
		inviterEmail: inviterEmail,
		logger:       paymentHandler.Log,
	}, subscriptionID, email, roles, maxSeats)
}

func (paymentHandler *PaymentHandler) CreateOpenCloudMemberInvitation(ctx context.Context, subscriptionID, email, inviterEmail string, roles []mongodbmanager.OpenCloudRole, storageQuantity int64) (AddSeatReply, error) {
	genericRoles := make([]mongodbmanager.Role, len(roles))
	for i, role := range roles {
		genericRoles[i] = mongodbmanager.Role(role)
	}
	return createSeatInvitationWithStorageCapacity(ctx, invitationCreateDependencies{
		store:        paymentHandler.MongoDBConnection,
		stripe:       paymentHandler.StripeConnection,
		mailer:       paymentHandler.EMailConnection,
		claimURL:     paymentHandler.InvitationClaimURL,
		inviterEmail: inviterEmail,
		logger:       paymentHandler.Log,
	}, subscriptionID, email, genericRoles, func() (int64, int64, error) {
		capacity, err := paymentHandler.openCloudSubscriptionCapacity(ctx, subscriptionID)
		if err != nil {
			return 0, 0, err
		}
		storageBytes, err := openCloudQuantityBytes(storageQuantity, capacity.unitBytes)
		if err != nil {
			return 0, 0, err
		}
		return storageBytes, capacity.totalBytes, nil
	})
}

func createSeatInvitation(ctx context.Context, dependencies invitationCreateDependencies, subscriptionID, email string, roles []mongodbmanager.Role, maxSeats int64) (AddSeatReply, error) {
	return createSeatInvitationWithCapacity(ctx, dependencies, subscriptionID, email, roles, maxSeats, 0, 0, false)
}

func createSeatInvitationWithStorage(ctx context.Context, dependencies invitationCreateDependencies, subscriptionID, email string, roles []mongodbmanager.Role, storageBytes, maxStorageBytes int64) (AddSeatReply, error) {
	return createSeatInvitationWithCapacity(ctx, dependencies, subscriptionID, email, roles, 0, storageBytes, maxStorageBytes, true)
}

func createSeatInvitationWithCapacity(ctx context.Context, dependencies invitationCreateDependencies, subscriptionID, email string, roles []mongodbmanager.Role, maxSeats, storageBytes, maxStorageBytes int64, openCloud bool) (AddSeatReply, error) {
	if storageBytes < 0 || (openCloud && (maxStorageBytes < 1 || maxStorageBytes < storageBytes)) || (!openCloud && storageBytes != 0) {
		return AddSeatReply{}, mongodbmanager.ErrOpenCloudStorageCapacityReached
	}
	return createSeatInvitationWithCapacityProvider(
		ctx, dependencies, subscriptionID, email, roles, maxSeats, storageBytes, openCloud,
		func() (int64, int64, error) { return storageBytes, maxStorageBytes, nil },
	)
}

func createSeatInvitationWithStorageCapacity(
	ctx context.Context,
	dependencies invitationCreateDependencies,
	subscriptionID, email string,
	roles []mongodbmanager.Role,
	getCapacity func() (int64, int64, error),
) (AddSeatReply, error) {
	return createSeatInvitationWithCapacityProvider(ctx, dependencies, subscriptionID, email, roles, 0, 0, true, getCapacity)
}

func createSeatInvitationWithCapacityProvider(
	ctx context.Context,
	dependencies invitationCreateDependencies,
	subscriptionID, email string,
	roles []mongodbmanager.Role,
	maxSeats, storageBytes int64,
	openCloud bool,
	getCapacity func() (int64, int64, error),
) (AddSeatReply, error) {
	if storageBytes < 0 || (!openCloud && storageBytes != 0) || (openCloud && getCapacity == nil) {
		return AddSeatReply{}, mongodbmanager.ErrOpenCloudStorageCapacityReached
	}
	token, tokenHash, err := createSeatInvitationToken()
	if err != nil {
		return AddSeatReply{}, err
	}
	expiresAt := time.Now().UTC().Add(seatInvitationLifetime)
	seat := mongodbmanager.Seat{
		SubscriptionID:      subscriptionID,
		EMail:               normalizeInvitationEmail(email),
		Roles:               roles,
		Status:              mongodbmanager.SeatStatusPending,
		InvitationTokenHash: tokenHash,
		InvitationExpiresAt: &expiresAt,
	}
	var reservationErr error
	if openCloud {
		storageStore, ok := dependencies.store.(invitationCreateOpenCloudStore)
		if !ok {
			return AddSeatReply{}, errors.New("OpenCloud storage reservation is unavailable")
		}
		reservedStorageBytes := storageBytes
		reservationErr = storageStore.CreatePendingOpenCloudMemberWithinCapacity(ctx, mongodbmanager.OpenCloudMember{
			SubscriptionID:        seat.SubscriptionID,
			EMail:                 seat.EMail,
			Roles:                 openCloudRoles(roles),
			Status:                mongodbmanager.OpenCloudMemberPending,
			InvitationTokenHash:   tokenHash,
			InvitationExpiresAt:   seat.InvitationExpiresAt,
			OpenCloudStorageBytes: storageBytes,
		}, func() (int64, int64, error) {
			storageBytes, maxStorageBytes, err := getCapacity()
			if err == nil {
				reservedStorageBytes = storageBytes
			}
			return storageBytes, maxStorageBytes, err
		})
		storageBytes = reservedStorageBytes
	} else {
		reservationErr = dependencies.store.CreatePendingSeatWithinCapacity(ctx, seat, maxSeats)
	}
	if reservationErr != nil {
		return AddSeatReply{}, reservationErr
	}

	claimURL := dependencies.claimURL + "?token=" + url.QueryEscape(token)
	productName := "your subscription"
	productType := ""
	storageQuota := ""
	if subscription, err := dependencies.stripe.GetSubscriptionByID(ctx, subscriptionID); err == nil && len(subscription.Items.Data) > 0 && subscription.Items.Data[0].Price != nil && subscription.Items.Data[0].Price.Product != nil {
		if product, err := dependencies.stripe.GetProduct(ctx, subscription.Items.Data[0].Price.Product.ID); err == nil {
			if product.Name != "" {
				productName = product.Name
			}
			productType = product.Metadata["productType"]
			storageAmount, amountErr := strconv.ParseInt(product.Metadata["storageAmount"], 10, 64)
			storageUnit := product.Metadata["storageUnit"]
			if amountErr == nil && storageAmount > 0 && storageUnit != "" {
				allocatedAmount := storageAmount
				if storageBytes > 0 {
					unitBytes, unitErr := storageQuotaBytes(storageAmount, storageUnit)
					if unitErr == nil && unitBytes > 0 && storageBytes%unitBytes == 0 {
						allocatedUnits := storageBytes / unitBytes
						if allocatedUnits <= math.MaxInt64/storageAmount {
							allocatedAmount = storageAmount * allocatedUnits
						}
					}
				}
				storageQuota = strconv.FormatInt(allocatedAmount, 10) + " " + storageUnit
			}
		}
	}
	body, err := emailmanager.RenderTemplate(emailmanager.TemplateSeatInvitation, emailmanager.SeatInvitationTemplateData{
		ProductName:  productName,
		ProductType:  productType,
		InviterEmail: dependencies.inviterEmail,
		StorageQuota: storageQuota,
		ClaimURL:     claimURL,
	})
	if err == nil {
		err = dependencies.mailer.SendEMail(emailmanager.EMail{
			To:      []string{email},
			Subject: "You have been invited to Scalecloud",
			Body:    body,
		})
	}
	if err != nil {
		var cleanupErr error
		if openCloud {
			storageStore := dependencies.store.(invitationCreateOpenCloudStore)
			cleanupErr = storageStore.DeletePendingOpenCloudMemberByInvitationTokenHash(ctx, tokenHash)
		} else {
			cleanupErr = dependencies.store.DeletePendingSeatByInvitationTokenHash(ctx, tokenHash)
		}
		if cleanupErr != nil {
			dependencies.logger.Error("Could not remove pending seat after invitation email failed", zap.Error(cleanupErr))
		}
		return AddSeatReply{}, err
	}

	return AddSeatReply{SubscriptionID: subscriptionID, Success: true, EMail: email}, nil
}

func (paymentHandler *PaymentHandler) PreviewSeatInvitation(ctx context.Context, token string) (SeatInvitationPreviewReply, error) {
	if len(token) < 40 || len(token) > 128 {
		return SeatInvitationPreviewReply{}, ErrInvitationUnavailable
	}
	seat, err := paymentHandler.MongoDBConnection.GetPendingSeatByInvitationTokenHash(ctx, hashSeatInvitationToken(token), time.Now().UTC())
	if err != nil {
		return SeatInvitationPreviewReply{}, ErrInvitationUnavailable
	}
	if seat.SubscriptionID == "" {
		member, err := paymentHandler.MongoDBConnection.GetPendingOpenCloudMemberByInvitationTokenHash(ctx, hashSeatInvitationToken(token), time.Now().UTC())
		if err != nil || member.SubscriptionID == "" {
			return SeatInvitationPreviewReply{}, ErrInvitationUnavailable
		}
		productName, storageAmount, storageUnit, err := getSeatProductDetails(ctx, paymentHandler.StripeConnection, member.SubscriptionID)
		if err != nil {
			if errors.Is(err, ErrInvitationSubscription) {
				return SeatInvitationPreviewReply{}, ErrInvitationUnavailable
			}
			return SeatInvitationPreviewReply{}, err
		}
		return SeatInvitationPreviewReply{
			ProductName:   productName,
			StorageAmount: storageAmount,
			StorageUnit:   storageUnit,
			EMail:         member.EMail,
			Roles:         genericRoles(member.Roles),
			ExpiresAt:     member.InvitationExpiresAt.Unix(),
		}, nil
	}
	productName, storageAmount, storageUnit, err := getSeatProductDetails(ctx, paymentHandler.StripeConnection, seat.SubscriptionID)
	if err != nil {
		if errors.Is(err, ErrInvitationSubscription) {
			return SeatInvitationPreviewReply{}, ErrInvitationUnavailable
		}
		return SeatInvitationPreviewReply{}, err
	}
	return SeatInvitationPreviewReply{
		ProductName:   productName,
		StorageAmount: storageAmount,
		StorageUnit:   storageUnit,
		EMail:         seat.EMail,
		Roles:         append([]mongodbmanager.Role{}, seat.Roles...),
		ExpiresAt:     seat.InvitationExpiresAt.Unix(),
	}, nil
}

func (paymentHandler *PaymentHandler) ClaimSeatInvitation(ctx context.Context, token string, tokenDetails authmanager.TokenDetails) (SeatInvitationClaimReply, error) {
	if !tokenDetails.EmailVerified {
		return SeatInvitationClaimReply{}, ErrInvitationEmailUnverified
	}
	if len(token) < 40 || len(token) > 128 {
		return SeatInvitationClaimReply{}, ErrInvitationUnavailable
	}
	if tokenDetails.UID == "" || tokenDetails.EMail == "" {
		return SeatInvitationClaimReply{}, ErrInvitationUnavailable
	}
	member, err := paymentHandler.MongoDBConnection.GetOpenCloudMemberByInvitationTokenHash(ctx, hashSeatInvitationToken(token))
	if err != nil {
		return SeatInvitationClaimReply{}, err
	}
	if member.SubscriptionID != "" {
		return claimOpenCloudMemberInvitation(ctx, token, tokenDetails, invitationClaimDependencies{
			authentik: paymentHandler.AuthentikConnection,
			stripe:    paymentHandler.StripeConnection,
			logger:    paymentHandler.Log,
		}, paymentHandler.MongoDBConnection)
	}
	return claimSeatInvitation(ctx, token, tokenDetails, invitationClaimDependencies{
		store:     paymentHandler.MongoDBConnection,
		authentik: paymentHandler.AuthentikConnection,
		stripe:    paymentHandler.StripeConnection,
		logger:    paymentHandler.Log,
	})
}

func claimSeatInvitation(ctx context.Context, token string, tokenDetails authmanager.TokenDetails, dependencies invitationClaimDependencies) (SeatInvitationClaimReply, error) {
	if !tokenDetails.EmailVerified {
		return SeatInvitationClaimReply{}, ErrInvitationEmailUnverified
	}
	if tokenDetails.UID == "" || tokenDetails.EMail == "" || len(token) < 40 || len(token) > 128 {
		return SeatInvitationClaimReply{}, ErrInvitationUnavailable
	}
	email := normalizeInvitationEmail(tokenDetails.EMail)
	tokenHash := hashSeatInvitationToken(token)
	seat, err := dependencies.store.GetSeatByInvitationTokenHash(ctx, tokenHash)
	if err != nil || seat.SubscriptionID == "" {
		return SeatInvitationClaimReply{}, ErrInvitationUnavailable
	}
	if normalizeInvitationEmail(seat.EMail) != email {
		return SeatInvitationClaimReply{}, ErrInvitationEmailMismatch
	}
	productName, storageAmount, storageUnit, err := getSeatProductDetails(ctx, dependencies.stripe, seat.SubscriptionID)
	if err != nil {
		if errors.Is(err, ErrInvitationSubscription) {
			return SeatInvitationClaimReply{}, ErrInvitationUnavailable
		}
		return SeatInvitationClaimReply{}, err
	}
	switch seat.Status {
	case mongodbmanager.SeatStatusPending:
		if seat.InvitationExpiresAt == nil || !seat.InvitationExpiresAt.After(time.Now().UTC()) {
			return SeatInvitationClaimReply{}, ErrInvitationUnavailable
		}
		user, err := dependencies.authentik.FindUserByEmail(ctx, email)
		if err != nil {
			return SeatInvitationClaimReply{}, err
		}
		if user.PK == 0 {
			return SeatInvitationClaimReply{}, ErrInvitationUnavailable
		}
		if !user.IsActive {
			return SeatInvitationClaimReply{}, errors.New("authentik user is inactive")
		}
		seat, err = dependencies.store.BeginSeatClaim(ctx, tokenHash, email, tokenDetails.UID, user.PK, time.Now().UTC())
		if err != nil {
			claimingSeat, lookupErr := dependencies.store.GetSeatByInvitationTokenHash(ctx, tokenHash)
			if lookupErr != nil || claimingSeat.Status != mongodbmanager.SeatStatusClaiming || claimingSeat.UID != tokenDetails.UID {
				return SeatInvitationClaimReply{}, ErrInvitationUnavailable
			}
			seat = claimingSeat
		}
	case mongodbmanager.SeatStatusClaiming:
		if seat.UID != tokenDetails.UID || seat.AuthentikUserPK == 0 {
			return SeatInvitationClaimReply{}, ErrInvitationUnavailable
		}
	default:
		return SeatInvitationClaimReply{}, ErrInvitationUnavailable
	}

	if err := dependencies.authentik.AddUserPKToSubscription(ctx, seat.SubscriptionID, seat.AuthentikUserPK); err != nil {
		if rollbackErr := dependencies.authentik.RemoveUserFromSubscription(ctx, seat.SubscriptionID, seat.AuthentikUserPK); rollbackErr != nil {
			dependencies.logger.Error("Could not roll back Authentik group membership after invite claim failed", zap.Error(rollbackErr))
		}
		return SeatInvitationClaimReply{}, err
	}
	if err := dependencies.store.CompleteSeatClaim(ctx, tokenHash, seat.UID); err != nil {
		claimedSeat, lookupErr := dependencies.store.GetSeat(ctx, seat.SubscriptionID, seat.UID)
		if lookupErr == nil && claimedSeat.Status == mongodbmanager.SeatStatusActive && claimedSeat.AuthentikUserPK == seat.AuthentikUserPK {
			seat = claimedSeat
		} else {
			if rollbackErr := dependencies.authentik.RemoveUserFromSubscription(ctx, seat.SubscriptionID, seat.AuthentikUserPK); rollbackErr != nil {
				dependencies.logger.Error("Could not roll back Authentik group membership after seat activation failed", zap.Error(rollbackErr))
			}
			return SeatInvitationClaimReply{}, err
		}
	} else {
		seat.Status = mongodbmanager.SeatStatusActive
	}

	return SeatInvitationClaimReply{
		SubscriptionID: seat.SubscriptionID,
		ProductName:    productName,
		StorageAmount:  storageAmount,
		StorageUnit:    storageUnit,
		Roles:          append([]mongodbmanager.Role{}, seat.Roles...),
		Success:        true,
	}, nil
}

func claimOpenCloudMemberInvitation(ctx context.Context, token string, tokenDetails authmanager.TokenDetails, dependencies invitationClaimDependencies, store *mongodbmanager.MongoDBConnection) (SeatInvitationClaimReply, error) {
	if !tokenDetails.EmailVerified {
		return SeatInvitationClaimReply{}, ErrInvitationEmailUnverified
	}
	if tokenDetails.UID == "" || tokenDetails.EMail == "" {
		return SeatInvitationClaimReply{}, ErrInvitationUnavailable
	}
	email := normalizeInvitationEmail(tokenDetails.EMail)
	tokenHash := hashSeatInvitationToken(token)
	member, err := store.GetOpenCloudMemberByInvitationTokenHash(ctx, tokenHash)
	if err != nil || member.SubscriptionID == "" {
		return SeatInvitationClaimReply{}, ErrInvitationUnavailable
	}
	if normalizeInvitationEmail(member.EMail) != email {
		return SeatInvitationClaimReply{}, ErrInvitationEmailMismatch
	}
	productName, storageAmount, storageUnit, err := getSeatProductDetails(ctx, dependencies.stripe, member.SubscriptionID)
	if err != nil {
		if errors.Is(err, ErrInvitationSubscription) {
			return SeatInvitationClaimReply{}, ErrInvitationUnavailable
		}
		return SeatInvitationClaimReply{}, err
	}
	switch member.Status {
	case mongodbmanager.OpenCloudMemberPending:
		if member.InvitationExpiresAt == nil || !member.InvitationExpiresAt.After(time.Now().UTC()) {
			return SeatInvitationClaimReply{}, ErrInvitationUnavailable
		}
		user, err := dependencies.authentik.FindUserByEmail(ctx, email)
		if err != nil {
			return SeatInvitationClaimReply{}, err
		}
		if user.PK == 0 {
			return SeatInvitationClaimReply{}, ErrInvitationUnavailable
		}
		if !user.IsActive {
			return SeatInvitationClaimReply{}, errors.New("authentik user is inactive")
		}
		member, err = store.BeginOpenCloudMemberClaim(ctx, tokenHash, email, tokenDetails.UID, user.PK, time.Now().UTC())
		if err != nil {
			claimingMember, lookupErr := store.GetOpenCloudMemberByInvitationTokenHash(ctx, tokenHash)
			if lookupErr != nil || claimingMember.Status != mongodbmanager.OpenCloudMemberClaiming || claimingMember.UID != tokenDetails.UID {
				return SeatInvitationClaimReply{}, ErrInvitationUnavailable
			}
			member = claimingMember
		}
	case mongodbmanager.OpenCloudMemberClaiming:
		if member.UID != tokenDetails.UID || member.AuthentikUserPK == 0 {
			return SeatInvitationClaimReply{}, ErrInvitationUnavailable
		}
	default:
		return SeatInvitationClaimReply{}, ErrInvitationUnavailable
	}

	if err := dependencies.authentik.AddUserPKToSubscription(ctx, member.SubscriptionID, member.AuthentikUserPK); err != nil {
		if rollbackErr := dependencies.authentik.RemoveUserFromSubscription(ctx, member.SubscriptionID, member.AuthentikUserPK); rollbackErr != nil {
			dependencies.logger.Error("Could not roll back Authentik membership after OpenCloud invite claim failed", zap.Error(rollbackErr))
		}
		return SeatInvitationClaimReply{}, err
	}
	if err := store.CompleteOpenCloudMemberClaim(ctx, tokenHash, member.UID); err != nil {
		claimedMember, lookupErr := store.GetOpenCloudMember(ctx, member.SubscriptionID, member.UID)
		if lookupErr == nil && claimedMember.Status == mongodbmanager.OpenCloudMemberActive && claimedMember.AuthentikUserPK == member.AuthentikUserPK {
			member = claimedMember
		} else {
			if rollbackErr := dependencies.authentik.RemoveUserFromSubscription(ctx, member.SubscriptionID, member.AuthentikUserPK); rollbackErr != nil {
				dependencies.logger.Error("Could not roll back Authentik membership after OpenCloud member activation failed", zap.Error(rollbackErr))
			}
			return SeatInvitationClaimReply{}, err
		}
	} else {
		member.Status = mongodbmanager.OpenCloudMemberActive
	}
	return SeatInvitationClaimReply{
		SubscriptionID: member.SubscriptionID,
		ProductName:    productName,
		StorageAmount:  storageAmount,
		StorageUnit:    storageUnit,
		Roles:          genericRoles(member.Roles),
		Success:        true,
	}, nil
}

func genericRoles(roles []mongodbmanager.OpenCloudRole) []mongodbmanager.Role {
	converted := make([]mongodbmanager.Role, len(roles))
	for i, role := range roles {
		converted[i] = mongodbmanager.Role(role)
	}
	return converted
}

func openCloudRoles(roles []mongodbmanager.Role) []mongodbmanager.OpenCloudRole {
	converted := make([]mongodbmanager.OpenCloudRole, len(roles))
	for i, role := range roles {
		converted[i] = mongodbmanager.OpenCloudRole(role)
	}
	return converted
}

func (paymentHandler *PaymentHandler) RemoveSeatFromSubscriptionGroup(ctx context.Context, seat mongodbmanager.Seat) error {
	if seat.Status == mongodbmanager.SeatStatusPending {
		return nil
	}
	userPK, err := paymentHandler.getAuthentikUserPK(ctx, seat)
	if err != nil {
		return err
	}
	if userPK == 0 {
		return nil
	}
	if err := paymentHandler.AuthentikConnection.RemoveUserFromSubscription(ctx, seat.SubscriptionID, userPK); err != nil {
		return err
	}
	return nil
}

func (paymentHandler *PaymentHandler) RemoveOpenCloudMember(ctx context.Context, member mongodbmanager.OpenCloudMember) error {
	var oldQuota, newQuota int64
	if member.OpenCloudUserID != "" {
		var err error
		oldQuota, err = paymentHandler.MongoDBConnection.GetOpenCloudUserStorageBytes(ctx, member.OpenCloudUserID)
		if err != nil {
			return err
		}
		newQuota, err = openCloudQuotaAfterRemovingAllocation(oldQuota, member.OpenCloudStorageBytes)
		if err != nil {
			return err
		}
		if _, err := paymentHandler.OpenCloudConnection.SetUserDriveQuota(ctx, member.OpenCloudUserID, newQuota); err != nil {
			return err
		}
	}
	if member.AuthentikUserPK != 0 {
		if err := paymentHandler.AuthentikConnection.RemoveUserFromSubscription(ctx, member.SubscriptionID, member.AuthentikUserPK); err != nil {
			if restoreErr := paymentHandler.AuthentikConnection.AddUserPKToSubscription(ctx, member.SubscriptionID, member.AuthentikUserPK); restoreErr != nil {
				paymentHandler.Log.Error("Could not restore Authentik membership after OpenCloud member removal failed", zap.Error(restoreErr))
			}
			if member.OpenCloudUserID != "" {
				if _, rollbackErr := paymentHandler.OpenCloudConnection.SetUserDriveQuota(ctx, member.OpenCloudUserID, oldQuota); rollbackErr != nil {
					return errors.Join(err, fmt.Errorf("restore OpenCloud personal quota: %w", rollbackErr))
				}
			}
			return err
		}
	}
	if err := paymentHandler.MongoDBConnection.DeleteOpenCloudMember(ctx, member); err != nil {
		if member.AuthentikUserPK != 0 {
			if restoreErr := paymentHandler.AuthentikConnection.AddUserPKToSubscription(ctx, member.SubscriptionID, member.AuthentikUserPK); restoreErr != nil {
				paymentHandler.Log.Error("Could not restore Authentik membership after OpenCloud member deletion failed", zap.Error(restoreErr))
			}
		}
		if member.OpenCloudUserID != "" {
			if _, rollbackErr := paymentHandler.OpenCloudConnection.SetUserDriveQuota(ctx, member.OpenCloudUserID, oldQuota); rollbackErr != nil {
				return errors.Join(err, fmt.Errorf("restore OpenCloud personal quota: %w", rollbackErr))
			}
		}
		return err
	}
	return nil
}

func openCloudQuotaAfterRemovingAllocation(currentBytes, allocationBytes int64) (int64, error) {
	if currentBytes < 0 || allocationBytes < 0 || allocationBytes > currentBytes {
		return 0, errors.New("invalid aggregate OpenCloud user allocation")
	}
	return currentBytes - allocationBytes, nil
}

func (paymentHandler *PaymentHandler) AddSeatToSubscriptionGroup(ctx context.Context, seat mongodbmanager.Seat) error {
	userPK, err := paymentHandler.getAuthentikUserPK(ctx, seat)
	if err != nil {
		return err
	}
	if userPK == 0 {
		return nil
	}
	return paymentHandler.AuthentikConnection.AddUserPKToSubscription(ctx, seat.SubscriptionID, userPK)
}

func (paymentHandler *PaymentHandler) getAuthentikUserPK(ctx context.Context, seat mongodbmanager.Seat) (int64, error) {
	if seat.AuthentikUserPK != 0 {
		return seat.AuthentikUserPK, nil
	}
	user, err := paymentHandler.AuthentikConnection.FindUserByEmail(ctx, seat.EMail)
	if err != nil {
		return 0, err
	}
	return user.PK, nil
}

func getSeatProductDetails(ctx context.Context, stripeConnection invitationClaimStripe, subscriptionID string) (string, int64, string, error) {
	stripeSubscription, err := stripeConnection.GetSubscriptionByID(ctx, subscriptionID)
	if err != nil || len(stripeSubscription.Items.Data) == 0 || stripeSubscription.Items.Data[0].Price == nil || stripeSubscription.Items.Data[0].Price.Product == nil {
		return "", 0, "", errors.New("subscription product not found")
	}
	if stripeSubscription.Status != stripe.SubscriptionStatusActive && stripeSubscription.Status != stripe.SubscriptionStatusTrialing {
		return "", 0, "", ErrInvitationSubscription
	}
	product, err := stripeConnection.GetProduct(ctx, stripeSubscription.Items.Data[0].Price.Product.ID)
	if err != nil {
		return "", 0, "", err
	}
	storageAmount, err := strconv.ParseInt(product.Metadata["storageAmount"], 10, 64)
	if err != nil {
		return "", 0, "", errors.New("subscription storage amount not found")
	}
	storageUnit := product.Metadata["storageUnit"]
	if product.Name == "" || storageUnit == "" {
		return "", 0, "", errors.New("subscription product details are incomplete")
	}
	return product.Name, storageAmount, storageUnit, nil
}

func createSeatInvitationToken() (string, string, error) {
	bytes := make([]byte, 32)
	if _, err := rand.Read(bytes); err != nil {
		return "", "", err
	}
	token := base64.RawURLEncoding.EncodeToString(bytes)
	return token, hashSeatInvitationToken(token), nil
}

func hashSeatInvitationToken(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func normalizeInvitationEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}
