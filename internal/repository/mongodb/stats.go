package mongodb

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	"github.com/ruslan/memoria/internal/domain"
)

// Stats aggregates versions written since the given time: counts per UTC day
// and object type, capture time and size distributions per type, and the size
// of the collection. Percentiles are approximate ($percentile, MongoDB 7.0+).
func (r *VersionRepository) Stats(ctx context.Context, since time.Time) (*domain.Stats, error) {
	match := bson.D{{Key: "$match", Value: bson.D{{Key: "written_at", Value: bson.D{{Key: "$gte", Value: since}}}}}}

	daily, err := r.dailyCounts(ctx, match)
	if err != nil {
		return nil, err
	}
	byType, err := r.typeStats(ctx, match)
	if err != nil {
		return nil, err
	}
	storage, err := r.storageStats(ctx)
	if err != nil {
		return nil, err
	}

	return &domain.Stats{Since: since, Daily: daily, ByType: byType, Storage: storage}, nil
}

func (r *VersionRepository) dailyCounts(ctx context.Context, match bson.D) ([]domain.DailyCount, error) {
	pipeline := bson.A{
		match,
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: bson.D{
				{Key: "date", Value: bson.D{{Key: "$dateToString", Value: bson.D{{Key: "format", Value: "%Y-%m-%d"}, {Key: "date", Value: "$written_at"}}}}},
				{Key: "type", Value: "$object_type"},
			}},
			{Key: "versions", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		bson.D{{Key: "$sort", Value: bson.D{{Key: "_id.date", Value: 1}, {Key: "_id.type", Value: 1}}}},
	}

	cursor, err := r.coll.Aggregate(ctx, pipeline)
	if err != nil {
		return nil, fmt.Errorf("daily stats: %w", err)
	}
	defer cursor.Close(ctx)

	out := []domain.DailyCount{}
	for cursor.Next(ctx) {
		var row struct {
			ID struct {
				Date string `bson:"date"`
				Type string `bson:"type"`
			} `bson:"_id"`
			Versions int64 `bson:"versions"`
		}
		if err := cursor.Decode(&row); err != nil {
			return nil, fmt.Errorf("decode daily stats: %w", err)
		}
		out = append(out, domain.DailyCount{Date: row.ID.Date, ObjectType: row.ID.Type, Versions: row.Versions})
	}
	return out, cursor.Err()
}

// unlessDeleted yields the field for snapshots and null for tombstones;
// $percentile and $max ignore nulls.
func unlessDeleted(field string) bson.D {
	return bson.D{{Key: "$cond", Value: bson.A{"$deleted", nil, field}}}
}

func percentiles(field string) bson.D {
	return bson.D{{Key: "$percentile", Value: bson.D{
		{Key: "input", Value: unlessDeleted(field)},
		{Key: "p", Value: bson.A{0.5, 0.95}},
		{Key: "method", Value: "approximate"},
	}}}
}

func (r *VersionRepository) typeStats(ctx context.Context, match bson.D) ([]domain.TypeStats, error) {
	pipeline := bson.A{
		match,
		bson.D{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$object_type"},
			{Key: "versions", Value: bson.D{{Key: "$sum", Value: 1}}},
			{Key: "deleted", Value: bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{"$deleted", 1, 0}}}}}},
			{Key: "obfuscated", Value: bson.D{{Key: "$sum", Value: bson.D{{Key: "$cond", Value: bson.A{bson.D{{Key: "$eq", Value: bson.A{"$obfuscated", true}}}, 1, 0}}}}}},
			{Key: "capture_p", Value: percentiles("$metrics.capture_ms")},
			{Key: "capture_max", Value: bson.D{{Key: "$max", Value: unlessDeleted("$metrics.capture_ms")}}},
			{Key: "size_p", Value: percentiles("$metrics.size_bytes")},
			{Key: "size_max", Value: bson.D{{Key: "$max", Value: unlessDeleted("$metrics.size_bytes")}}},
			{Key: "json_p", Value: percentiles("$metrics.json_bytes")},
			{Key: "json_max", Value: bson.D{{Key: "$max", Value: unlessDeleted("$metrics.json_bytes")}}},
		}}},
		bson.D{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
	}

	cursor, err := r.coll.Aggregate(ctx, pipeline)
	if err != nil {
		return nil, fmt.Errorf("type stats: %w", err)
	}
	defer cursor.Close(ctx)

	out := []domain.TypeStats{}
	for cursor.Next(ctx) {
		var row struct {
			Type       string `bson:"_id"`
			Versions   int64  `bson:"versions"`
			Deleted    int64  `bson:"deleted"`
			Obfuscated int64  `bson:"obfuscated"`
			CaptureP   bson.A `bson:"capture_p"`
			CaptureMax any    `bson:"capture_max"`
			SizeP      bson.A `bson:"size_p"`
			SizeMax    any    `bson:"size_max"`
			JSONP      bson.A `bson:"json_p"`
			JSONMax    any    `bson:"json_max"`
		}
		if err := cursor.Decode(&row); err != nil {
			return nil, fmt.Errorf("decode type stats: %w", err)
		}
		out = append(out, domain.TypeStats{
			ObjectType: row.Type,
			Versions:   row.Versions,
			Deleted:    row.Deleted,
			Obfuscated: row.Obfuscated,
			CaptureMs:  distribution(row.CaptureP, row.CaptureMax),
			SizeBytes:  distribution(row.SizeP, row.SizeMax),
			JSONBytes:  distribution(row.JSONP, row.JSONMax),
		})
	}
	return out, cursor.Err()
}

func distribution(p bson.A, maxValue any) domain.Distribution {
	var d domain.Distribution
	if len(p) == 2 {
		d.P50, d.P95 = number(p[0]), number(p[1])
	}
	d.Max = number(maxValue)
	return d
}

func number(v any) float64 {
	switch n := v.(type) {
	case int32:
		return float64(n)
	case int64:
		return float64(n)
	case float64:
		return n
	}
	return 0
}

func (r *VersionRepository) storageStats(ctx context.Context) (domain.StorageStats, error) {
	var s domain.StorageStats

	cursor, err := r.coll.Aggregate(ctx, bson.A{
		bson.D{{Key: "$collStats", Value: bson.D{{Key: "storageStats", Value: bson.D{}}}}},
	})
	if err != nil {
		return s, fmt.Errorf("collection stats: %w", err)
	}
	defer cursor.Close(ctx)

	if cursor.Next(ctx) {
		var row struct {
			StorageStats struct {
				Count          any `bson:"count"`
				Size           any `bson:"size"`
				StorageSize    any `bson:"storageSize"`
				TotalIndexSize any `bson:"totalIndexSize"`
			} `bson:"storageStats"`
		}
		if err := cursor.Decode(&row); err != nil {
			return s, fmt.Errorf("decode collection stats: %w", err)
		}
		st := row.StorageStats
		s.Versions = int64(number(st.Count))
		s.DataBytes = int64(number(st.Size))
		s.StorageBytes = int64(number(st.StorageSize))
		s.IndexBytes = int64(number(st.TotalIndexSize))
	}
	return s, cursor.Err()
}
