package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/config"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/infra"
	"github.com/MosaviOrg/Mosavi-FileUpload-Service/internal/model/entity"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

type FileMetadataRepo struct {
	db        *infra.DynamoDBClient
	tableName string
}

func NewFileMetadataRepo(db *infra.DynamoDBClient, cfg config.Env) *FileMetadataRepo {
	return &FileMetadataRepo{
		db:        db,
		tableName: cfg.PresignedUpload.DynamoDBTable,
	}
}

func (r *FileMetadataRepo) GetByFileID(ctx context.Context, fileID string) (*entity.FileMetadata, error) {
	result, err := r.db.Client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]dbtypes.AttributeValue{
			"file_id": &dbtypes.AttributeValueMemberS{Value: fileID},
		},
	})
	if err != nil {
		return nil, err
	}
	if result.Item == nil {
		return nil, nil
	}
	var meta entity.FileMetadata
	if err := attributevalue.UnmarshalMap(result.Item, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

func (r *FileMetadataRepo) Create(ctx context.Context, meta *entity.FileMetadata) error {
	now := time.Now().UTC().Format(time.RFC3339)
	meta.CreatedAt = now
	meta.UpdatedAt = now
	if meta.Status == entity.StatusUploading {
		meta.TTL = time.Now().Add(24 * time.Hour).Unix()
	}

	item, err := attributevalue.MarshalMap(meta)
	if err != nil {
		return err
	}
	_, err = r.db.Client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName:           aws.String(r.tableName),
		Item:                item,
		ConditionExpression: aws.String("attribute_not_exists(file_id)"),
	})
	// Returned, not logged: a ConditionalCheckFailed is an expected race the caller converges on, and the caller logs
	// any other failure once.
	return err
}

func (r *FileMetadataRepo) Upsert(ctx context.Context, meta *entity.FileMetadata) error {
	now := time.Now().UTC().Format(time.RFC3339)
	if meta.CreatedAt == "" {
		meta.CreatedAt = now
	}
	meta.UpdatedAt = now
	if meta.Status == entity.StatusUploading {
		meta.TTL = time.Now().Add(24 * time.Hour).Unix()
	}

	item, err := attributevalue.MarshalMap(meta)
	if err != nil {
		return err
	}
	_, err = r.db.Client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(r.tableName),
		Item:      item,
	})
	// Returned, not logged: the caller logs a failure once.
	return err
}

// MarkCompleted marks the record as completed. It only takes effect when the record is still the same upload (same upload_id; and the same uploader when there is one),
// so that a newer upload written to the record during complete is not wrongly marked complete. Returns ConditionalCheckFailedException when the condition is not met.
func (r *FileMetadataRepo) MarkCompleted(ctx context.Context, fileID, uploadID, uploader string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	cond := "upload_id = :uid"
	values := map[string]dbtypes.AttributeValue{
		":s":   &dbtypes.AttributeValueMemberS{Value: entity.StatusCompleted},
		":u":   &dbtypes.AttributeValueMemberS{Value: now},
		":uid": &dbtypes.AttributeValueMemberS{Value: uploadID},
	}
	if uploader != "" {
		cond += " AND uploader_pubkey = :up"
		values[":up"] = &dbtypes.AttributeValueMemberS{Value: uploader}
	}
	_, err := r.db.Client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]dbtypes.AttributeValue{
			"file_id": &dbtypes.AttributeValueMemberS{Value: fileID},
		},
		UpdateExpression:    aws.String("SET #status = :s, updated_at = :u REMOVE #ttl"),
		ConditionExpression: aws.String(cond),
		ExpressionAttributeNames: map[string]string{
			"#status": "status",
			"#ttl":    "ttl",
		},
		ExpressionAttributeValues: values,
	})
	if err != nil {
		return fmt.Errorf("failed to mark completed: %w", err)
	}
	return nil
}

// TouchUploading refreshes updated_at when the initiator resumes (Init fetches part URLs), as the activity time showing the upload is "still in progress".
// It only updates when the record is still the same upload and still uploading; when the condition is not met (already completed / restarted) it returns ConditionalCheckFailedException.
func (r *FileMetadataRepo) TouchUploading(ctx context.Context, fileID, uploadID string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := r.db.Client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]dbtypes.AttributeValue{
			"file_id": &dbtypes.AttributeValueMemberS{Value: fileID},
		},
		UpdateExpression:         aws.String("SET updated_at = :u"),
		ConditionExpression:      aws.String("#status = :uploading AND upload_id = :uid"),
		ExpressionAttributeNames: map[string]string{"#status": "status"},
		ExpressionAttributeValues: map[string]dbtypes.AttributeValue{
			":u":         &dbtypes.AttributeValueMemberS{Value: now},
			":uploading": &dbtypes.AttributeValueMemberS{Value: entity.StatusUploading},
			":uid":       &dbtypes.AttributeValueMemberS{Value: uploadID},
		},
	})
	if err != nil {
		return fmt.Errorf("failed to touch upload: %w", err)
	}
	return nil
}
