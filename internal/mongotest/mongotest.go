// Package mongotest gives integration tests a fresh database on a real
// MongoDB. go test -short skips them.
package mongotest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
)

// DefaultURI is the mongodb-test service of docker-compose (make test-mongo-up).
const DefaultURI = "mongodb://localhost:27018"

// Database connects to MEMORIA_TEST_MONGODB_URI (DefaultURI when unset) and
// returns a database with a random name, dropped when the test ends.
func Database(t *testing.T) *mongo.Database {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: needs MongoDB")
	}

	uri := os.Getenv("MEMORIA_TEST_MONGODB_URI")
	if uri == "" {
		uri = DefaultURI
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri).SetServerSelectionTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect %s: %v", uri, err)
	}
	if err := client.Ping(ctx, readpref.Primary()); err != nil {
		_ = client.Disconnect(context.Background())
		t.Fatalf("MongoDB at %s is not reachable (make test-mongo-up, or go test -short): %v", uri, err)
	}

	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	db := client.Database("memoria_test_" + hex.EncodeToString(suffix))

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})

	return db
}
