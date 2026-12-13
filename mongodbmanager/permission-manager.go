package mongodbmanager

import (
	"context"
	"errors"
	"net/http"

	"github.com/scalecloud/scalecloud.de-api/authmanager"
)

func (mongoDBConnection *MongoDBConnection) HasPermission(ctx context.Context, tokenDetails authmanager.TokenDetails, subscriptionID string, requiredRoles []Role) error {
	seat, err := mongoDBConnection.GetSeat(ctx, subscriptionID, tokenDetails.UID)
	if err != nil {
		mongoDBConnection.Log.Warn("user with UID " + tokenDetails.UID + " tried to access subscriptionID " + subscriptionID + " error: " + err.Error())
		return errors.New(http.StatusText(http.StatusForbidden))
	}
	if seat.Status != SeatStatusActive || !ContainsRole(seat, requiredRoles) {
		mongoDBConnection.Log.Warn("user with UID " + tokenDetails.UID + " is missing role " + " on subscriptionID " + subscriptionID)
		return errors.New(http.StatusText(http.StatusForbidden))
	}

	return nil
}

func ContainsRole(seat Seat, requiredRoles []Role) bool {
	// Convert requiredRoles slice to a map for constant-time lookups
	roleMap := make(map[Role]bool)
	for _, role := range requiredRoles {
		roleMap[role] = true
	}

	// Check if seat has any of the required roles or is a RoleOwner
	for _, seatRole := range seat.Roles {
		if roleMap[seatRole] || seatRole == RoleOwner {
			return true
		}
	}

	return false
}
