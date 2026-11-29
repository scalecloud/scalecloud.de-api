package mongodbmanager

import (
	"context"
	"fmt"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestSubscriptionCustomNameRoundTripsAndCanBeReset(t *testing.T) {
	connection, ctx := newTestMongoDBConnection(t)
	subscriptionID := fmt.Sprintf("subscription-name-%d", time.Now().UnixNano())
	collection := connection.Client.Database(databaseSubscription).Collection(collectionSubDetails)
	t.Cleanup(func() {
		cleanupContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = collection.DeleteMany(cleanupContext, bson.M{"subscriptionID": subscriptionID})
	})

	if got, err := connection.GetSubscriptionCustomName(ctx, subscriptionID); err != nil || got != "" {
		t.Fatalf("unset custom name = %q, %v; want empty", got, err)
	}
	if err := connection.SetSubscriptionCustomName(ctx, subscriptionID, "  Finance team  "); err != nil {
		t.Fatalf("set custom name: %v", err)
	}
	if got, err := connection.GetSubscriptionCustomName(ctx, subscriptionID); err != nil || got != "Finance team" {
		t.Fatalf("custom name = %q, %v; want trimmed value", got, err)
	}
	if err := connection.SetSubscriptionCustomName(ctx, subscriptionID, " "); err != nil {
		t.Fatalf("reset custom name: %v", err)
	}
	if got, err := connection.GetSubscriptionCustomName(ctx, subscriptionID); err != nil || got != "" {
		t.Fatalf("reset custom name = %q, %v; want empty", got, err)
	}
}

func TestSetSubscriptionCustomNameRejectsLongValues(t *testing.T) {
	connection := &MongoDBConnection{}
	longName := make([]rune, MaxSubscriptionCustomNameLength+1)
	for i := range longName {
		longName[i] = 'a'
	}
	if err := connection.SetSubscriptionCustomName(context.Background(), "sub-1", string(longName)); err == nil {
		t.Fatal("SetSubscriptionCustomName() accepted a name longer than the limit")
	}
}
