package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"time"
)

// MossUserFileInfo holds the schema definition for the MossUserFileInfo entity.
type MossUserFileInfo struct {
	ent.Schema
}

// Fields of the MossUserFileInfo.
func (MossUserFileInfo) Fields() []ent.Field {
	// The time zone database is embedded (tz.go), so the lookup does not depend on the host; UTC is only a safeguard.
	location, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		location = time.UTC
	}
	return []ent.Field{
		field.String("uploader_pubkey_hex").MaxLen(512).Comment("Hex public key of the file uploader"),
		field.String("upload_file_name").MaxLen(512).Comment("Uploaded file name"),
		field.String("file_hash").MaxLen(512).Comment("File hash"),
		field.String("file_purpose").MaxLen(512).Comment("Purpose of the uploaded file"),
		field.String("file_path").MaxLen(512).Comment("Relative path of the file"),
		field.String("mosavi_url").MaxLen(1024).Comment("URL where the file is stored"),
		field.Time("uploaded_at").Default(func() time.Time { return time.Now().In(location) }).Comment("File upload time"),
		field.Time("expired_at").Default(time.Time{}).Comment("File expiry time; the zero value means it never expires"),
	}
}

func (MossUserFileInfo) Indexes() []ent.Index {
	return []ent.Index{
		// Create a composite unique index
		index.Fields("uploader_pubkey_hex", "file_hash", "file_purpose").Unique(),
	}
}

func (MossUserFileInfo) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "moss_user_file_info"},
	}
}
