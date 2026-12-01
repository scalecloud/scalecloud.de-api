package mongodbmanager

import (
	"context"
	"errors"
	"sort"
	"strings"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const MaxSubscriptionCustomNameLength = 80

func (mongoDBConnection *MongoDBConnection) ensureSubscriptionDetailsIndex(ctx context.Context) error {
	collection, err := mongoDBConnection.getCollection(ctx, databaseSubscription, collectionSubDetails)
	if err != nil {
		return err
	}
	_, err = collection.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "subscriptionID", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("UniqueSubscriptionDetailsID"),
	})
	return err
}

func (mongoDBConnection *MongoDBConnection) GetSubscriptionCustomName(ctx context.Context, subscriptionID string) (string, error) {
	if subscriptionID == "" {
		return "", errors.New("subscription ID is required")
	}
	result, err := mongoDBConnection.findOneDocument(ctx, databaseSubscription, collectionSubDetails, bson.M{
		"subscriptionID": subscriptionID,
	})
	if err != nil || result == nil {
		return "", err
	}
	var details SubscriptionDetails
	if err := result.Decode(&details); err != nil {
		return "", err
	}
	return details.CustomName, nil
}

func (mongoDBConnection *MongoDBConnection) SetSubscriptionCustomName(ctx context.Context, subscriptionID, customName string) error {
	customName = strings.TrimSpace(customName)
	if subscriptionID == "" {
		return errors.New("subscription ID is required")
	}
	if !utf8.ValidString(customName) || utf8.RuneCountInString(customName) > MaxSubscriptionCustomNameLength {
		return errors.New("subscription custom name must be 80 characters or fewer")
	}
	collection, err := mongoDBConnection.getCollection(ctx, databaseSubscription, collectionSubDetails)
	if err != nil {
		return err
	}
	_, err = collection.UpdateOne(ctx, bson.M{"subscriptionID": subscriptionID},
		bson.M{"$set": bson.M{"customName": customName}},
		options.UpdateOne().SetUpsert(true))
	return err
}

func (mongoDBConnection *MongoDBConnection) SetSubscriptionAllocationPlan(ctx context.Context, subscriptionID, allocationPlan string) error {
	if subscriptionID == "" || allocationPlan == "" {
		return errors.New("subscription ID and allocation plan are required")
	}
	if len(allocationPlan) > 4096 {
		return errors.New("subscription allocation plan is too long")
	}
	collection, err := mongoDBConnection.getCollection(ctx, databaseSubscription, collectionSubDetails)
	if err != nil {
		return err
	}
	_, err = collection.UpdateOne(ctx, bson.M{"subscriptionID": subscriptionID},
		bson.M{"$set": bson.M{"allocationPlan": allocationPlan}},
		options.UpdateOne().SetUpsert(true))
	return err
}

func (mongoDBConnection *MongoDBConnection) GetOpenCloudAdminSubscriptionIDsByUID(ctx context.Context, uid string) ([]string, error) {
	if uid == "" {
		return nil, errors.New("user UID is required")
	}
	var members []OpenCloudMember
	err := mongoDBConnection.findDocuments(ctx, databaseOpenCloud, collectionOpenCloudMembers, bson.M{
		"uid": uid,
		"roles": bson.M{"$in": []string{
			string(OpenCloudRoleOwner),
			string(OpenCloudRoleAdministrator),
		}},
		"$or": []bson.M{
			{"status": OpenCloudMemberActive},
			{"status": bson.M{"$exists": false}},
		},
	}, &members, options.Find())
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(members))
	subscriptionIDs := make([]string, 0, len(members))
	for _, member := range members {
		if member.SubscriptionID == "" {
			continue
		}
		if _, exists := seen[member.SubscriptionID]; exists {
			continue
		}
		seen[member.SubscriptionID] = struct{}{}
		subscriptionIDs = append(subscriptionIDs, member.SubscriptionID)
	}
	sort.Strings(subscriptionIDs)
	return subscriptionIDs, nil
}
