package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"time"
)

// MossVideoFileCover holds the schema definition for the MossVideoFileCover entity.
type MossVideoFileCover struct {
	ent.Schema
}

// Fields of the MossVideoFileCover.
func (MossVideoFileCover) Fields() []ent.Field {
	// The time zone database is embedded (tz.go), so the lookup does not depend on the host; UTC is only a safeguard.
	location, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		location = time.UTC
	}
	return []ent.Field{
		field.Uint64("id").Comment("Unique file ID").Unique().Immutable(),
		field.String("upload_file_hash").MaxLen(512).Comment("Hash of the uploaded video file"),
		field.String("cover_file_hash").MaxLen(512).Comment("Hash of the first-frame image of the video"),
		field.String("video_cover_url").MaxLen(1024).Comment("URL where the file is stored"),
		field.Time("uploaded_at").Default(func() time.Time { return time.Now().In(location) }).Comment("File upload time"),
		field.Time("expired_at").Default(time.Time{}).Comment("File expiry time; the zero value means it never expires"),
	}
}

func (MossVideoFileCover) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("cover_file_hash").Unique(),
		index.Fields("id").Unique(),
	}
}

func (MossVideoFileCover) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "moss_video_file_cover"},
	}
}
