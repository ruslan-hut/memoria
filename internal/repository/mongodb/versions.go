package mongodb

import (
	"context"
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
	ObjectType    string     `bson:"object_type"`
	ObjectUUID    string     `bson:"object_uuid"`
	WrittenAt     time.Time  `bson:"written_at"`
	WriteSeq      int64      `bson:"write_seq"`
	User          userDoc    `bson:"user"`
	Source        string     `bson:"source"`
	WriteMode     string     `bson:"write_mode"`
	Created       *bool      `bson:"created,omitempty"`
	ConfigVersion string     `bson:"config_version,omitempty"`
	Hash          string     `bson:"hash"`
	Deleted       bool       `bson:"deleted"`
	Subjects      []string   `bson:"subjects,omitempty"`
	Metrics       metricsDoc `bson:"metrics"`
	Header        *bson.D    `bson:"header,omitempty"`
	Tables        *bson.D    `bson:"tables,omitempty"`
	Title         string     `bson:"title,omitempty"`
	Obfuscated    bool       `bson:"obfuscated,omitempty"`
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

// VersionRepository stores versions in the versions collection.
type VersionRepository struct {
	coll *mongo.Collection
}

// NewVersionRepository returns the repository of the versions collection.
func NewVersionRepository(db *mongo.Database) *VersionRepository {
	return &VersionRepository{coll: db.Collection(versionsCollection)}
}

// EnsureIndexes creates the indexes and brings the TTL in line with the
// configured retention. collMod changes expireAfterSeconds in place, without
// rebuilding the index, so a retention change costs only a restart.
func (r *VersionRepository) EnsureIndexes(ctx context.Context, retention time.Duration) error {
	models := []mongo.IndexModel{
		{Keys: bson.D{{Key: "version_id", Value: 1}}, Options: options.Index().SetName("version_id_unique").SetUnique(true)},
		{Keys: bson.D{{Key: "object_type", Value: 1}, {Key: "object_uuid", Value: 1}, {Key: "write_seq", Value: 1}}, Options: options.Index().SetName("object_order")},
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

// EnsureSearchIndexes creates the indexes of the search: newest first over a
// period, by type or by user. Ingest does not need them, so the app builds
// them in the background: on a large collection a build takes longer than
// the deploy waits for /health.
func (r *VersionRepository) EnsureSearchIndexes(ctx context.Context) error {
	models := []mongo.IndexModel{
		{Keys: bson.D{{Key: "written_at", Value: -1}, {Key: "version_id", Value: -1}}, Options: options.Index().SetName("period")},
		{Keys: bson.D{{Key: "object_type", Value: 1}, {Key: "written_at", Value: -1}, {Key: "version_id", Value: -1}}, Options: options.Index().SetName("type_period")},
		{Keys: bson.D{{Key: "user.uuid", Value: 1}, {Key: "written_at", Value: -1}, {Key: "version_id", Value: -1}}, Options: options.Index().SetName("user_period")},
	}
	if _, err := r.coll.Indexes().CreateMany(ctx, models); err != nil {
		return fmt.Errorf("create search indexes: %w", err)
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
		docs = append(docs, toDoc(&versions[i]))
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

// ListByObject returns version summaries ordered by write_seq. N is the
// position in the current list; it shifts when the oldest versions expire, so
// clients address a version by version_id.
func (r *VersionRepository) ListByObject(ctx context.Context, objectType, objectUUID string) ([]domain.VersionSummary, error) {
	opts := options.Find().
		SetSort(bson.D{{Key: "write_seq", Value: 1}}).
		SetProjection(bson.D{{Key: "header", Value: 0}, {Key: "tables", Value: 0}})

	cursor, err := r.coll.Find(ctx, bson.D{{Key: "object_type", Value: objectType}, {Key: "object_uuid", Value: objectUUID}}, opts)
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
			N:          len(summaries) + 1,
			VersionID:  doc.VersionID,
			WrittenAt:  doc.WrittenAt,
			WriteSeq:   doc.WriteSeq,
			User:       domain.User{UUID: doc.User.UUID, Name: doc.User.Name},
			Source:     doc.Source,
			WriteMode:  doc.WriteMode,
			Created:    doc.Created,
			Hash:       doc.Hash,
			Deleted:    doc.Deleted,
			Obfuscated: doc.Obfuscated,
		})
	}

	return summaries, cursor.Err()
}

// Get returns one version of an object or domain.ErrVersionNotFound.
func (r *VersionRepository) Get(ctx context.Context, objectType, objectUUID, versionID string) (*domain.Version, error) {
	filter := bson.D{
		{Key: "object_type", Value: objectType},
		{Key: "object_uuid", Value: objectUUID},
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

	return fromDoc(&doc), nil
}

func toDoc(v *domain.Version) *versionDoc {
	return &versionDoc{
		VersionID:     v.VersionID,
		ObjectType:    v.ObjectType,
		ObjectUUID:    v.ObjectUUID,
		WrittenAt:     v.WrittenAt.UTC(),
		WriteSeq:      v.WriteSeq,
		User:          userDoc{UUID: v.User.UUID, Name: v.User.Name},
		Source:        v.Source,
		WriteMode:     v.WriteMode,
		Created:       v.Created,
		ConfigVersion: v.ConfigVersion,
		Hash:          v.Hash,
		Deleted:       v.Deleted,
		Subjects:      v.Subjects,
		Metrics:       metricsDoc(v.Metrics),
		Header:        bodyToBSON(v.Header),
		Tables:        bodyToBSON(v.Tables),
		Title:         v.Title,
		Obfuscated:    v.Obfuscated,
		ReceivedAt:    v.ReceivedAt.UTC(),
	}
}

func fromDoc(doc *versionDoc) *domain.Version {
	return &domain.Version{
		VersionID:     doc.VersionID,
		ObjectType:    doc.ObjectType,
		ObjectUUID:    doc.ObjectUUID,
		WrittenAt:     doc.WrittenAt,
		WriteSeq:      doc.WriteSeq,
		User:          domain.User{UUID: doc.User.UUID, Name: doc.User.Name},
		Source:        doc.Source,
		WriteMode:     doc.WriteMode,
		Created:       doc.Created,
		ConfigVersion: doc.ConfigVersion,
		Hash:          doc.Hash,
		Deleted:       doc.Deleted,
		Subjects:      doc.Subjects,
		Metrics:       domain.Metrics(doc.Metrics),
		Header:        bsonToBody(doc.Header),
		Tables:        bsonToBody(doc.Tables),
		Title:         doc.Title,
		Obfuscated:    doc.Obfuscated,
		ReceivedAt:    doc.ReceivedAt,
	}
}

// bodyToBSON keeps attribute order: domain.Body is a bson.D.
func bodyToBSON(b *domain.Body) *bson.D {
	if b == nil {
		return nil
	}
	d := bson.D(*b)
	return &d
}

func bsonToBody(d *bson.D) *domain.Body {
	if d == nil {
		return nil
	}
	b := domain.Body(*d)
	return &b
}

const maskWriteBatch = 500

// Mask runs apply over the versions selected by q and writes back the bodies
// of those apply masked. apply reports false when the object type has no
// rule; such versions are counted and left as they are.
func (r *VersionRepository) Mask(ctx context.Context, q domain.MaskQuery, apply func(*domain.Version) bool) (domain.MaskResult, error) {
	var res domain.MaskResult
	if len(q.Subjects) == 0 {
		return res, errors.New("mask: subjects required")
	}

	filter := bson.D{{Key: "subjects", Value: bson.D{{Key: "$in", Value: q.Subjects}}}}
	if len(q.VersionIDs) > 0 {
		filter = append(filter, bson.E{Key: "version_id", Value: bson.D{{Key: "$in", Value: q.VersionIDs}}})
	}
	if q.OnlyUnmasked {
		filter = append(filter, bson.E{Key: "obfuscated", Value: bson.D{{Key: "$ne", Value: true}}})
	}

	cursor, err := r.coll.Find(ctx, filter)
	if err != nil {
		return res, fmt.Errorf("find versions to mask: %w", err)
	}
	defer cursor.Close(ctx)

	var models []mongo.WriteModel
	flush := func() error {
		if len(models) == 0 {
			return nil
		}
		if _, err := r.coll.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false)); err != nil {
			return fmt.Errorf("write masked versions: %w", err)
		}
		models = models[:0]
		return nil
	}

	for cursor.Next(ctx) {
		var doc versionDoc
		if err := cursor.Decode(&doc); err != nil {
			return res, fmt.Errorf("decode version: %w", err)
		}
		res.Found++

		v := fromDoc(&doc)
		if !apply(v) {
			res.WithoutRule++
			continue
		}
		res.Masked++

		masked := toDoc(v)
		set := bson.D{{Key: "obfuscated", Value: true}}
		if masked.Header != nil {
			set = append(set, bson.E{Key: "header", Value: masked.Header})
		}
		if masked.Tables != nil {
			set = append(set, bson.E{Key: "tables", Value: masked.Tables})
		}
		update := bson.D{}
		if masked.Title != "" {
			set = append(set, bson.E{Key: "title", Value: masked.Title})
		} else {
			// the title rule was removed: a stored title may hold what is masked now
			update = append(update, bson.E{Key: "$unset", Value: bson.D{{Key: "title", Value: ""}}})
		}
		update = append(update, bson.E{Key: "$set", Value: set})
		models = append(models, mongo.NewUpdateOneModel().
			SetFilter(bson.D{{Key: "version_id", Value: doc.VersionID}}).
			SetUpdate(update))

		if len(models) >= maskWriteBatch {
			if err := flush(); err != nil {
				return res, err
			}
		}
	}
	if err := cursor.Err(); err != nil {
		return res, fmt.Errorf("read versions to mask: %w", err)
	}

	return res, flush()
}
