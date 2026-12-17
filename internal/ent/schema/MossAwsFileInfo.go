package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"time"
)

// MossAwsFileInfo holds the schema definition for the MossAwsFileInfo entity.
type MossAwsFileInfo struct {
	ent.Schema
}

// Fields of the MossAwsFileInfo.
func (MossAwsFileInfo) Fields() []ent.Field {
	// The time zone database is embedded (tz.go), so the lookup does not depend on the host; UTC is only a safeguard.
	location, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		location = time.UTC
	}
	return []ent.Field{
		field.Uint64("id").Comment("Unique file ID").Unique().Immutable(),
		field.String("file_hash").MaxLen(512).Unique().Comment("AWS file key"),
		field.String("file_hash_before_convert").MaxLen(512).Unique().Comment("Original hash of the file before conversion"),
		field.String("file_key").MaxLen(512).Unique().Comment("Unique key of the file in AWS S3"),
		field.String("bucket_name").MaxLen(512).Comment("AWS S3 bucket name"),
		field.String("ext").MaxLen(32).Comment("File extension"),
		field.Int64("size").Comment("File size"),
		field.Time("created_at").Default(func() time.Time { return time.Now().In(location) }).Comment("Record update time"),
	}
}

func (MossAwsFileInfo) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("file_hash").Unique(),
		index.Fields("file_hash_before_convert").Unique(),
		index.Fields("id").Unique(),
	}
}

func (MossAwsFileInfo) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "moss_aws_file_info"},
	}
}
