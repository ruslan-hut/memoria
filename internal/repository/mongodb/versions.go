package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/ruslan/memoria/internal/domain"
)

const (
	versionsCollection = "versions"
	ttlIndexName       = "written_at_ttl"
	duplicateKeyCode   = 11000
)

type versionDoc struct {
	VersionID     string     `bson:"version_id"`
	DocType       string     `bson:"doc_type"`
	DocUUID       string     `bson:"doc_uuid"`
	WrittenAt     time.Time  `bson:"written_at"`
	WriteSeq      int64      `bson:"write_seq"`
	User          userDoc    `bson:"user"`
	Source        string     `bson:"source"`
	WriteMode     string     `bson:"write_mode"`
	ConfigVersion string     `bson:"config_version,omitempty"`
	Hash          string     `bson:"hash"`
	Deleted       bool       `bson:"deleted"`
	Subjects      []string   `bson:"subjects,omitempty"`
	Metrics       metricsDoc `bson:"metrics"`
	Header        bson.D     `bson:"header,omitempty"`
	Tables        bson.D     `bson:"tables,omitempty"`
	ReceivedAt    time.Time  `bson:"received_at"`
}

type userDoc struct {
	UUID string `bson:"uuid"`
	Name string `bson:"name"`
}

type metricsDoc struct {
	CaptureMs int64 `bson:"capture_ms"`
	SizeBytes int64 `bson:"size_bytes"`
	JSONBytes int64 `bson:"json_bytes"`
}

type VersionRepository struct {
	coll *mongo.Collection
}

func NewVersionRepository(db *mongo.Database) *VersionRepository {
	return &VersionRepository{coll: db.Collection(versionsCollection)}
}

// EnsureIndexes creates the indexes and brings the TTL in line with the
// configured retention. collMod changes expireAfterSeconds in place, without
// rebuilding the index, so a retention change costs only a restart.
func (r *VersionRepository) EnsureIndexes(ctx context.Context, retention time.Duration) error {
	models := []mongo.IndexModel{
		{Keys: bson.D{{Key: "version_id", Value: 1}}, Options: options.Index().SetName("version_id_unique").SetUnique(true)},
		{Keys: bson.D{{Key: "doc_type", Value: 1}, {Key: "doc_uuid", Value: 1}, {Key: "write_seq", Value: 1}}, Options: options.Index().SetName("document_order")},
		{Keys: bson.D{{Key: "subjects", Value: 1}}, Options: options.Index().SetName("subjects").SetSparse(true)},
	}
	if _, err := r.coll.Indexes().CreateMany(ctx, models); err != nil {
		return fmt.Errorf("create indexes: %w", err)
	}

	seconds := int32(retention / time.Second)

	current, found, err := r.ttlSeconds(ctx)
	if err != nil {
		return err
	}

	if !found {
		_, err := r.coll.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys:    bson.D{{Key: "written_at", Value: 1}},
			Options: options.Index().SetName(ttlIndexName).SetExpireAfterSeconds(seconds),
		})
		if err != nil {
			return fmt.Errorf("create TTL index: %w", err)
		}
		return nil
	}

	if current == seconds {
		return nil
	}

	cmd := bson.D{
		{Key: "collMod", Value: versionsCollection},
		{Key: "index", Value: bson.D{{Key: "name", Value: ttlIndexName}, {Key: "expireAfterSeconds", Value: seconds}}},
	}
	if err := r.coll.Database().RunCommand(ctx, cmd).Err(); err != nil {
		return fmt.Errorf("update TTL index: %w", err)
	}

	return nil
}

func (r *VersionRepository) ttlSeconds(ctx context.Context) (int32, bool, error) {
	cursor, err := r.coll.Indexes().List(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("list indexes: %w", err)
	}
	defer cursor.Close(ctx)

	for cursor.Next(ctx) {
		var idx struct {
			Name               string `bson:"name"`
			ExpireAfterSeconds *int32 `bson:"expireAfterSeconds"`
		}
		if err := cursor.Decode(&idx); err != nil {
			return 0, false, fmt.Errorf("decode index: %w", err)
		}
		if idx.Name == ttlIndexName && idx.ExpireAfterSeconds != nil {
			return *idx.ExpireAfterSeconds, true, nil
		}
	}

	return 0, false, cursor.Err()
}

// InsertMany stores a batch and returns the ids that are now stored, including
// ones that already existed (a resent batch). Any other write error fails the
// call: 1C keeps the whole batch queued and resends it.
func (r *VersionRepository) InsertMany(ctx context.Context, versions []domain.Version) ([]string, error) {
	if len(versions) == 0 {
		return nil, nil
	}

	docs := make([]any, 0, len(versions))
	for i := range versions {
		doc, err := toDoc(&versions[i])
		if err != nil {
			return nil, fmt.Errorf("version %s: %w", versions[i].VersionID, err)
		}
		docs = append(docs, doc)
	}

	_, err := r.coll.InsertMany(ctx, docs, options.InsertMany().SetOrdered(false))

	var bulkErr mongo.BulkWriteException
	if err != nil && !errors.As(err, &bulkErr) {
		return nil, fmt.Errorf("insert versions: %w", err)
	}

	for _, we := range bulkErr.WriteErrors {
		if we.Code != duplicateKeyCode {
			return nil, fmt.Errorf("insert version %s: %w", versions[we.Index].VersionID, we)
		}
	}
	if bulkErr.WriteConcernError != nil {
		return nil, fmt.Errorf("insert versions: %w", bulkErr)
	}

	stored := make([]string, 0, len(versions))
	for i := range versions {
		stored = append(stored, versions[i].VersionID)
	}

	return stored, nil
}

// ListByDocument returns version summaries ordered by write_seq. N is the
// position in the current list; it shifts when the oldest versions expire, so
// clients address a version by version_id.
func (r *VersionRepository) ListByDocument(ctx context.Context, docType, docUUID string) ([]domain.VersionSummary, error) {
	opts := options.Find().
		SetSort(bson.D{{Key: "write_seq", Value: 1}}).
		SetProjection(bson.D{{Key: "header", Value: 0}, {Key: "tables", Value: 0}})

	cursor, err := r.coll.Find(ctx, bson.D{{Key: "doc_type", Value: docType}, {Key: "doc_uuid", Value: docUUID}}, opts)
	if err != nil {
		return nil, fmt.Errorf("find versions: %w", err)
	}
	defer cursor.Close(ctx)

	summaries := []domain.VersionSummary{}
	for cursor.Next(ctx) {
		var doc versionDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("decode version: %w", err)
		}
		summaries = append(summaries, domain.VersionSummary{
			N:         len(summaries) + 1,
			VersionID: doc.VersionID,
			WrittenAt: doc.WrittenAt,
			WriteSeq:  doc.WriteSeq,
			User:      domain.User{UUID: doc.User.UUID, Name: doc.User.Name},
			Source:    doc.Source,
			WriteMode: doc.WriteMode,
			Hash:      doc.Hash,
			Deleted:   doc.Deleted,
		})
	}

	return summaries, cursor.Err()
}

func (r *VersionRepository) Get(ctx context.Context, docType, docUUID, versionID string) (*domain.Version, error) {
	filter := bson.D{
		{Key: "doc_type", Value: docType},
		{Key: "doc_uuid", Value: docUUID},
		{Key: "version_id", Value: versionID},
	}

	var doc versionDoc
	err := r.coll.FindOne(ctx, filter).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, domain.ErrVersionNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("find version: %w", err)
	}

	return fromDoc(&doc)
}

func toDoc(v *domain.Version) (*versionDoc, error) {
	header, err := objectToBSON(v.Header)
	if err != nil {
		return nil, fmt.Errorf("header: %w", err)
	}
	tables, err := objectToBSON(v.Tables)
	if err != nil {
		return nil, fmt.Errorf("tables: %w", err)
	}

	return &versionDoc{
		VersionID:     v.VersionID,
		DocType:       v.DocType,
		DocUUID:       v.DocUUID,
		WrittenAt:     v.WrittenAt.UTC(),
		WriteSeq:      v.WriteSeq,
		User:          userDoc{UUID: v.User.UUID, Name: v.User.Name},
		Source:        v.Source,
		WriteMode:     v.WriteMode,
		ConfigVersion: v.ConfigVersion,
		Hash:          v.Hash,
		Deleted:       v.Deleted,
		Subjects:      v.Subjects,
		Metrics:       metricsDoc(v.Metrics),
		Header:        header,
		Tables:        tables,
		ReceivedAt:    v.ReceivedAt.UTC(),
	}, nil
}

func fromDoc(doc *versionDoc) (*domain.Version, error) {
	header, err := bsonToObject(doc.Header)
	if err != nil {
		return nil, fmt.Errorf("header: %w", err)
	}
	tables, err := bsonToObject(doc.Tables)
	if err != nil {
		return nil, fmt.Errorf("tables: %w", err)
	}

	return &domain.Version{
		VersionID:     doc.VersionID,
		DocType:       doc.DocType,
		DocUUID:       doc.DocUUID,
		WrittenAt:     doc.WrittenAt,
		WriteSeq:      doc.WriteSeq,
		User:          domain.User{UUID: doc.User.UUID, Name: doc.User.Name},
		Source:        doc.Source,
		WriteMode:     doc.WriteMode,
		ConfigVersion: doc.ConfigVersion,
		Hash:          doc.Hash,
		Deleted:       doc.Deleted,
		Subjects:      doc.Subjects,
		Metrics:       domain.Metrics(doc.Metrics),
		Header:        header,
		Tables:        tables,
		ReceivedAt:    doc.ReceivedAt,
	}, nil
}

// objectToBSON keeps attribute order: bson.D preserves the key order of the
// JSON object, a map would not.
func objectToBSON(raw json.RawMessage) (bson.D, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var d bson.D
	if err := bson.UnmarshalExtJSON(raw, false, &d); err != nil {
		return nil, err
	}
	return d, nil
}

func bsonToObject(d bson.D) (json.RawMessage, error) {
	if d == nil {
		return nil, nil
	}
	out, err := bson.MarshalExtJSON(d, false, false)
	if err != nil {
		return nil, err
	}
	return out, nil
}
