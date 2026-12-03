package mongodb

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

const subjectsCollection = "subjects"

type subjectDoc struct {
	UUID         string    `bson:"_id"`
	ObfuscatedAt time.Time `bson:"obfuscated_at"`
}

// SubjectRepository is the registry of obfuscated subjects. It has no TTL:
// versions that arrive later must be masked for as long as the service runs.
type SubjectRepository struct {
	coll *mongo.Collection
}

// NewSubjectRepository returns the registry stored in the subjects collection.
func NewSubjectRepository(db *mongo.Database) *SubjectRepository {
	return &SubjectRepository{coll: db.Collection(subjectsCollection)}
}

// Register adds the subject to the registry. It returns the time the subject
// was first registered and whether this call registered it.
func (r *SubjectRepository) Register(ctx context.Context, uuid string, at time.Time) (time.Time, bool, error) {
	res, err := r.coll.UpdateOne(ctx,
		bson.D{{Key: "_id", Value: uuid}},
		bson.D{{Key: "$setOnInsert", Value: bson.D{{Key: "obfuscated_at", Value: at.UTC()}}}},
		options.Update().SetUpsert(true))
	// two concurrent upserts of a new _id: the loser gets E11000, the subject is registered
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return time.Time{}, false, fmt.Errorf("register subject: %w", err)
	}
	created := err == nil && res.UpsertedCount == 1

	var doc subjectDoc
	if err := r.coll.FindOne(ctx, bson.D{{Key: "_id", Value: uuid}}).Decode(&doc); err != nil {
		return time.Time{}, false, fmt.Errorf("read subject: %w", err)
	}
	return doc.ObfuscatedAt, created, nil
}

// Registered returns the subset of uuids that are in the registry.
func (r *SubjectRepository) Registered(ctx context.Context, uuids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(uuids) == 0 {
		return out, nil
	}

	cursor, err := r.coll.Find(ctx,
		bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: uuids}}}},
		options.Find().SetProjection(bson.D{{Key: "_id", Value: 1}}))
	if err != nil {
		return nil, fmt.Errorf("find subjects: %w", err)
	}
	defer cursor.Close(ctx)

	for cursor.Next(ctx) {
		var doc subjectDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("decode subject: %w", err)
		}
		out[doc.UUID] = true
	}
	return out, cursor.Err()
}

// Count returns the number of registered subjects.
func (r *SubjectRepository) Count(ctx context.Context) (int64, error) {
	n, err := r.coll.CountDocuments(ctx, bson.D{})
	if err != nil {
		return 0, fmt.Errorf("count subjects: %w", err)
	}
	return n, nil
}
