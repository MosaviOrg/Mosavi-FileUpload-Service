package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"time"
)

// MossUploadFileErrorRecord holds the schema definition for the MossUploadFileErrorRecord entity.
type MossUploadFileErrorRecord struct {
	ent.Schema
}

// Fields of the MossUploadFileErrorRecord.
func (MossUploadFileErrorRecord) Fields() []ent.Field {
	// The time zone database is embedded (tz.go), so the lookup does not depend on the host; UTC is only a safeguard.
	location, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		location = time.UTC
	}
	return []ent.Field{
		field.Uint64("id").Comment("Unique file ID").Unique().Immutable(),
		field.String("file_hash").MaxLen(512).Unique().Comment("AWS file key"),
		field.Bool("aws_upload_failed").Default(false).Comment("Whether the AWS upload failed"),
		field.Time("created_at").Default(func() time.Time { return time.Now().In(location) }).Comment("Record update time"),
	}
}

func (MossUploadFileErrorRecord) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("file_hash").Unique(),
		index.Fields("id").Unique(),
	}
}

func (MossUploadFileErrorRecord) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "moss_upload_file_error_record"},
	}
}
