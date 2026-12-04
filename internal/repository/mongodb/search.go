package mongodb

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/ruslan/memoria/internal/domain"
)

const (
	metaCollection = "meta"
	titleRulesID   = "title_rules"
)

// Search returns up to q.Limit versions of the period, newest first, ordered
// by (written_at, version_id) descending so that the cursor is stable.
func (r *VersionRepository) Search(ctx context.Context, q domain.SearchQuery) ([]domain.SearchRow, error) {
	period := bson.D{{Key: "$gte", Value: q.From}, {Key: "$lt", Value: q.To}}
	if q.After != nil {
		period = append(period, bson.E{Key: "$lte", Value: q.After.WrittenAt})
	}
	filter := bson.D{{Key: "written_at", Value: period}}
	if q.After != nil {
		filter = append(filter, bson.E{Key: "$or", Value: bson.A{
			bson.D{{Key: "written_at", Value: bson.D{{Key: "$lt", Value: q.After.WrittenAt}}}},
			bson.D{{Key: "written_at", Value: q.After.WrittenAt}, {Key: "version_id", Value: bson.D{{Key: "$lt", Value: q.After.VersionID}}}},
		}})
	}
	if q.ObjectType != "" {
		filter = append(filter, bson.E{Key: "object_type", Value: q.ObjectType})
	}
	if q.UserUUID != "" {
		filter = append(filter, bson.E{Key: "user.uuid", Value: q.UserUUID})
	}
	if q.WriteMode != "" {
		filter = append(filter, bson.E{Key: "write_mode", Value: q.WriteMode})
	}
	if q.Source != "" {
		filter = append(filter, bson.E{Key: "source", Value: q.Source})
	}
	if q.Subject != "" {
		filter = append(filter, bson.E{Key: "subjects", Value: q.Subject})
	}
	if q.DeletedOnly {
		filter = append(filter, bson.E{Key: "deleted", Value: true})
	}
	if q.Title != "" {
		filter = append(filter, bson.E{Key: "title", Value: bson.D{
			{Key: "$regex", Value: regexp.QuoteMeta(q.Title)},
			{Key: "$options", Value: "i"},
		}})
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "written_at", Value: -1}, {Key: "version_id", Value: -1}}).
		SetLimit(int64(q.Limit)).
		SetProjection(bson.D{
			{Key: "version_id", Value: 1}, {Key: "object_type", Value: 1}, {Key: "object_uuid", Value: 1},
			{Key: "title", Value: 1}, {Key: "written_at", Value: 1}, {Key: "user", Value: 1},
			{Key: "source", Value: 1}, {Key: "write_mode", Value: 1}, {Key: "created", Value: 1},
			{Key: "deleted", Value: 1},
		})

	cursor, err := r.coll.Find(ctx, filter, opts)
	if err != nil {
		return nil, fmt.Errorf("search versions: %w", err)
	}
	defer cursor.Close(ctx)

	rows := []domain.SearchRow{}
	for cursor.Next(ctx) {
		var doc versionDoc
		if err := cursor.Decode(&doc); err != nil {
			return nil, fmt.Errorf("decode version: %w", err)
		}
		rows = append(rows, domain.SearchRow{
			VersionID:  doc.VersionID,
			ObjectType: doc.ObjectType,
			ObjectUUID: doc.ObjectUUID,
			Title:      doc.Title,
			WrittenAt:  doc.WrittenAt,
			User:       domain.User{UUID: doc.User.UUID, Name: doc.User.Name},
			Source:     doc.Source,
			WriteMode:  doc.WriteMode,
			Created:    doc.Created,
			Deleted:    doc.Deleted,
		})
	}

	return rows, cursor.Err()
}

// PreviousTitled returns the latest version of the object with a write_seq
// below seq that has a title, without the body, or nil when there is none.
func (r *VersionRepository) PreviousTitled(ctx context.Context, objectType, objectUUID string, seq int64) (*domain.Version, error) {
	filter := bson.D{
		{Key: "object_type", Value: objectType},
		{Key: "object_uuid", Value: objectUUID},
		{Key: "write_seq", Value: bson.D{{Key: "$lt", Value: seq}}},
		{Key: "title", Value: bson.D{{Key: "$gt", Value: ""}}},
	}
	opts := options.FindOne().
		SetSort(bson.D{{Key: "write_seq", Value: -1}}).
		SetProjection(bson.D{{Key: "header", Value: 0}, {Key: "tables", Value: 0}})

	var doc versionDoc
	err := r.coll.FindOne(ctx, filter, opts).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find previous title: %w", err)
	}
	return fromDoc(&doc), nil
}

// Retitle runs retitle over every version of the object type that is (or is
// not) a tombstone and stores the title and subjects it leaves in the version;
// an empty title removes the field. Tables are not read.
func (r *VersionRepository) Retitle(ctx context.Context, objectType string, deleted bool, retitle func(*domain.Version) error) (int, error) {
	filter := bson.D{{Key: "object_type", Value: objectType}, {Key: "deleted", Value: deleted}}
	cursor, err := r.coll.Find(ctx, filter, options.Find().SetProjection(bson.D{{Key: "tables", Value: 0}}))
	if err != nil {
		return 0, fmt.Errorf("find versions to retitle: %w", err)
	}
	defer cursor.Close(ctx)

	var (
		models  []mongo.WriteModel
		changed int
	)
	flush := func() error {
		if len(models) == 0 {
			return nil
		}
		if _, err := r.coll.BulkWrite(ctx, models, options.BulkWrite().SetOrdered(false)); err != nil {
			return fmt.Errorf("write titles: %w", err)
		}
		models = models[:0]
		return nil
	}

	for cursor.Next(ctx) {
		var doc versionDoc
		if err := cursor.Decode(&doc); err != nil {
			return changed, fmt.Errorf("decode version: %w", err)
		}
		v := fromDoc(&doc)
		if err := retitle(v); err != nil {
			return changed, err
		}
		if v.Title == doc.Title && slices.Equal(v.Subjects, doc.Subjects) {
			continue
		}
		set := bson.D{{Key: "subjects", Value: v.Subjects}}
		if len(v.Subjects) == 0 {
			set = bson.D{}
		}
		update := bson.D{}
		if v.Title != "" {
			set = append(set, bson.E{Key: "title", Value: v.Title})
		} else {
			update = append(update, bson.E{Key: "$unset", Value: bson.D{{Key: "title", Value: ""}}})
		}
		if len(set) > 0 {
			update = append(update, bson.E{Key: "$set", Value: set})
		}
		// a version masked after it was read keeps its masked title
		filter := bson.D{{Key: "version_id", Value: doc.VersionID}}
		if !doc.Obfuscated {
			filter = append(filter, bson.E{Key: "obfuscated", Value: bson.D{{Key: "$ne", Value: true}}})
		}
		models = append(models, mongo.NewUpdateOneModel().SetFilter(filter).SetUpdate(update))
		changed++

		if len(models) >= maskWriteBatch {
			if err := flush(); err != nil {
				return changed, err
			}
		}
	}
	if err := cursor.Err(); err != nil {
		return changed, fmt.Errorf("read versions to retitle: %w", err)
	}

	return changed, flush()
}

type titleRule struct {
	ObjectType string   `bson:"object_type"`
	Attrs      []string `bson:"attrs"`
}

// AppliedTitleRules returns the title rules stored versions were last titled
// by, keyed by object_type.
func (r *VersionRepository) AppliedTitleRules(ctx context.Context) (map[string][]string, error) {
	var doc struct {
		Rules []titleRule `bson:"rules"`
	}
	err := r.coll.Database().Collection(metaCollection).FindOne(ctx, bson.D{{Key: "_id", Value: titleRulesID}}).Decode(&doc)
	if err != nil && !errors.Is(err, mongo.ErrNoDocuments) {
		return nil, fmt.Errorf("read applied title rules: %w", err)
	}
	out := make(map[string][]string, len(doc.Rules))
	for _, rule := range doc.Rules {
		out[rule.ObjectType] = rule.Attrs
	}
	return out, nil
}

// SaveAppliedTitleRules replaces the stored title rules. Object types are
// stored as values: they contain a dot and cannot be field names in updates.
func (r *VersionRepository) SaveAppliedTitleRules(ctx context.Context, rules map[string][]string) error {
	list := make([]titleRule, 0, len(rules))
	for objectType, attrs := range rules {
		list = append(list, titleRule{ObjectType: objectType, Attrs: attrs})
	}
	_, err := r.coll.Database().Collection(metaCollection).ReplaceOne(ctx,
		bson.D{{Key: "_id", Value: titleRulesID}},
		bson.D{{Key: "_id", Value: titleRulesID}, {Key: "rules", Value: list}},
		options.Replace().SetUpsert(true))
	if err != nil {
		return fmt.Errorf("save applied title rules: %w", err)
	}
	return nil
}
