package domain

import "time"

// Stats answers "does capture slow down writes in 1C" and "how big is the
// store" without exporting anything from 1C.
type Stats struct {
	// Since is the start (UTC midnight) of the window; Days its length.
	Since   time.Time    `json:"since"`
	Days    int          `json:"days"`
	Daily   []DailyCount `json:"daily"`
	ByType  []TypeStats  `json:"by_type"`
	Storage StorageStats `json:"storage"`
}

// DailyCount is the number of versions of one object type written on a UTC day.
type DailyCount struct {
	Date       string `json:"date"`
	ObjectType string `json:"object_type"`
	Versions   int64  `json:"versions"`
}

// TypeStats summarises one object type over the window. Distributions skip
// tombstones: they carry no snapshot.
type TypeStats struct {
	ObjectType string       `json:"object_type"`
	Versions   int64        `json:"versions"`
	Deleted    int64        `json:"deleted"`
	Obfuscated int64        `json:"obfuscated"`
	CaptureMs  Distribution `json:"capture_ms"`
	SizeBytes  Distribution `json:"size_bytes"`
	JSONBytes  Distribution `json:"json_bytes"`
}

// Distribution holds approximate percentiles and the exact maximum.
type Distribution struct {
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	Max float64 `json:"max"`
}

// StorageStats is the size of the versions collection and the subject registry.
type StorageStats struct {
	Versions     int64 `json:"versions"`
	DataBytes    int64 `json:"data_bytes"`
	StorageBytes int64 `json:"storage_bytes"`
	IndexBytes   int64 `json:"index_bytes"`
	Subjects     int64 `json:"subjects"`
}

// ObfuscationResult is the outcome of obfuscating one subject.
type ObfuscationResult struct {
	SubjectUUID string `json:"subject_uuid"`
	// RegisteredAt is when the subject entered the registry; Registered is
	// true when this call put it there.
	RegisteredAt time.Time `json:"registered_at"`
	Registered   bool      `json:"registered"`
	MaskResult
}
