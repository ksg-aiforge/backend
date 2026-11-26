package s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"

	minio "github.com/minio/minio-go/v7"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type objectClient interface {
	PutObject(context.Context, string, io.Reader, int64, minio.PutObjectOptions) (minio.UploadInfo, error)
}

type Storage struct {
	client objectClient
}

func New(client objectClient) *Storage {
	return &Storage{client: client}
}

func (s *Storage) Store(
	ctx context.Context, contents []byte, mediaType string,
) (entities.ProcurementObject, error) {

	hash := sha256.Sum256(contents)
	digest := hex.EncodeToString(hash[:])
	object := entities.ProcurementObject{
		Key: "sha256/" + digest, SHA256: digest, Size: int64(len(contents)), MediaType: mediaType,
	}
	if object.MediaType == "" {
		object.MediaType = http.DetectContentType(contents)
	}

	options := minio.PutObjectOptions{ContentType: object.MediaType, DisableMultipart: true}
	options.SetMatchETagExcept("*")
	if _, err := s.client.PutObject(ctx, object.Key, bytes.NewReader(contents), object.Size, options); err != nil {
		var response minio.ErrorResponse
		if !errors.As(err, &response) || response.Code != "PreconditionFailed" {
			return entities.ProcurementObject{}, fmt.Errorf("storing procurement object: %w", err)
		}
	}

	return object, nil
}
