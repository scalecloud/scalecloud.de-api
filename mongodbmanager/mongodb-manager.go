package mongodbmanager

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.uber.org/zap"
)

type MongoDBConnection struct {
	Client                  *mongo.Client
	Log                     *zap.Logger
	indexesMu               sync.Mutex
	indexesReady            bool
	stripeUserUIDIndexReady atomic.Bool
}

func InitMongoDBConnection(ctx context.Context, log *zap.Logger) (*MongoDBConnection, error) {
	log.Info("Initialize MongoDB connection")
	client, err := getClient(ctx)
	if err != nil {
		return nil, err
	}
	mongoDBConnection := &MongoDBConnection{
		Log:    log.Named("mongodbmanager"),
		Client: client,
	}
	return mongoDBConnection, nil
}

func CheckMongoDBConfig(log *zap.Logger) error {
	log.Info("Checking MongoDB configuration")
	if _, err := getConnectionString(); err != nil {
		return err
	}
	if _, err := loadClientCertificate(); err != nil {
		return err
	}
	log.Info("MongoDB configuration is present")
	return nil
}

func (mongoDBConnection *MongoDBConnection) CheckMongoDBConnectability(ctx context.Context) error {
	users, err := mongoDBConnection.getCollection(ctx, databaseStripe, collectionUsers)
	if err != nil {
		return err
	}
	usersCount, err := users.CountDocuments(ctx, bson.D{})
	if err != nil {
		return errors.New("Error counting documents: " + err.Error())
	} else if usersCount == 0 {
		mongoDBConnection.Log.Warn("Users collection is empty.")
	} else {
		mongoDBConnection.Log.Info("Users count: ", zap.Any("count", usersCount))
	}
	return nil
}

func (mongoDBConnection *MongoDBConnection) CheckHealth(ctx context.Context) error {
	if err := mongoDBConnection.CheckDatabaseAndCollectionExists(ctx); err != nil {
		return err
	}

	mongoDBConnection.indexesMu.Lock()
	defer mongoDBConnection.indexesMu.Unlock()
	if !mongoDBConnection.indexesReady {
		if err := mongoDBConnection.EnsureIndexes(ctx); err != nil {
			return err
		}
		mongoDBConnection.indexesReady = true
	}
	return nil
}

func (mongoDBConnection *MongoDBConnection) CheckDatabaseAndCollectionExists(ctx context.Context) error {
	if err := mongoDBConnection.ensureSubscriptionDetailsCollection(ctx); err != nil {
		return err
	}
	if err := mongoDBConnection.ensureOpenCloudUsageCollections(ctx); err != nil {
		return err
	}
	for dbName, collections := range databases {
		err := mongoDBConnection.ensureCollectionsExist(ctx, dbName, collections)
		if err != nil {
			return err
		}
	}
	return nil
}

func (mongoDBConnection *MongoDBConnection) ensureSubscriptionDetailsCollection(ctx context.Context) error {
	database := mongoDBConnection.Client.Database(databaseSubscription)
	existing, err := database.ListCollectionNames(ctx, bson.M{})
	if err != nil {
		return err
	}
	for _, name := range existing {
		if name == collectionSubDetails {
			return nil
		}
	}
	if err := database.CreateCollection(ctx, collectionSubDetails); err != nil {
		createdSinceList, listErr := database.ListCollectionNames(ctx, bson.M{"name": collectionSubDetails})
		if listErr != nil || len(createdSinceList) == 0 {
			return err
		}
	}
	return nil
}

func (mongoDBConnection *MongoDBConnection) ensureOpenCloudUsageCollections(ctx context.Context) error {
	database := mongoDBConnection.Client.Database(databaseOpenCloud)
	existing, err := database.ListCollectionNames(ctx, bson.M{})
	if err != nil {
		return err
	}
	existingCollections := make(map[string]struct{}, len(existing))
	for _, name := range existing {
		existingCollections[name] = struct{}{}
	}
	for _, name := range []string{collectionOpenCloudHistory, collectionOpenCloudRegistry, collectionOpenCloudMembers} {
		if _, ok := existingCollections[name]; ok {
			continue
		}
		if err := database.CreateCollection(ctx, name); err != nil {
			createdSinceList, listErr := database.ListCollectionNames(ctx, bson.M{"name": name})
			if listErr != nil || len(createdSinceList) == 0 {
				return err
			}
		}
	}
	return nil
}

func (mongoDBConnection *MongoDBConnection) ensureCollectionsExist(ctx context.Context, dbName string, collectionNames []string) error {
	database := mongoDBConnection.Client.Database(dbName)
	existingCollections, err := database.ListCollectionNames(ctx, bson.M{})
	if err != nil {
		return errors.New("Failed to get collection names: " + err.Error())
	}

	existingCollectionsMap := make(map[string]bool)
	for _, name := range existingCollections {
		existingCollectionsMap[name] = true
	}

	for _, name := range collectionNames {
		if !existingCollectionsMap[name] {
			return errors.New("Collection " + name + " does not exist in database " + dbName)
		}
	}

	return nil
}
