package domain

import (
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

// SearchQuery selects versions across all objects for a period, newest first.
// Empty fields do not filter.
type SearchQuery struct {
	// From and To bound written_at: From inclusive, To exclusive.
	From, To   time.Time
	ObjectType string
	// Title is a case-insensitive substring of the title.
	Title     string
	UserUUID  string
	WriteMode string
	Source    string
	// Subject is a UUID from subjects.
	Subject string
	// DeletedOnly selects tombstones of deleted objects.
	DeletedOnly bool
	// After continues a previous page.
	After *SearchCursor
	Limit int
}

// SearchCursor is the position after the last row of a page in the
// (written_at desc, version_id desc) order.
type SearchCursor struct {
	WrittenAt time.Time
	VersionID string
}

// String encodes the cursor for the API; clients pass it back unchanged.
func (c SearchCursor) String() string {
	raw := strconv.FormatInt(c.WrittenAt.UnixMilli(), 10) + "_" + c.VersionID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

// ParseSearchCursor decodes a cursor made by SearchCursor.String.
func ParseSearchCursor(s string) (*SearchCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, errors.New("malformed cursor")
	}
	ms, id, ok := strings.Cut(string(raw), "_")
	if !ok || !IsUUID(id) {
		return nil, errors.New("malformed cursor")
	}
	n, err := strconv.ParseInt(ms, 10, 64)
	if err != nil {
		return nil, errors.New("malformed cursor")
	}
	return &SearchCursor{WrittenAt: time.UnixMilli(n).UTC(), VersionID: id}, nil
}

// SearchRow is one version in search results, without the body.
type SearchRow struct {
	VersionID  string    `json:"version_id"`
	ObjectType string    `json:"object_type"`
	ObjectUUID string    `json:"object_uuid"`
	Title      string    `json:"title"`
	WrittenAt  time.Time `json:"written_at"`
	User       User      `json:"user"`
	Source     string    `json:"source"`
	WriteMode  string    `json:"write_mode"`
	Created    *bool     `json:"created,omitempty"`
	Deleted    bool      `json:"deleted"`
}

// SearchPage is one page of search results. NextCursor is empty on the last
// page.
type SearchPage struct {
	Versions   []SearchRow `json:"versions"`
	NextCursor string      `json:"next_cursor,omitempty"`
}

// IsSource reports whether s is a known source of a write.
func IsSource(s string) bool {
	_, ok := sources[s]
	return ok
}

// IsWriteMode reports whether s is a write mode of any object class.
func IsWriteMode(s string) bool {
	_, ok := documentModes[s]
	return ok
}
