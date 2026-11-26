package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type Config struct {
	Endpoint        string `yaml:"endpoint"`
	AccessKeyID     string `yaml:"accessKeyId"`
	SecretAccessKey string `yaml:"secretAccessKey"`
	Bucket          string `yaml:"bucket"`
	UseSSL          bool   `yaml:"useSsl"`
}

type Client struct {
	client *minio.Client
	bucket string
}

func New(cfg *Config) (*Client, error) {
	if cfg == nil || cfg.Endpoint == "" || cfg.Bucket == "" {
		return nil, errors.New("s3.endpoint and s3.bucket are required")
	}

	transport, err := minio.DefaultTransport(cfg.UseSSL)
	if err != nil {
		return nil, fmt.Errorf("creating S3 transport: %w", err)
	}

	endpoint := strings.TrimPrefix(strings.TrimPrefix(cfg.Endpoint, "https://"), "http://")
	client, err := minio.New(endpoint, &minio.Options{
		Creds:     credentials.NewStaticV4(cfg.AccessKeyID, cfg.SecretAccessKey, ""),
		Secure:    cfg.UseSSL,
		Transport: transport,
	})
	if err != nil {
		return nil, fmt.Errorf("creating S3 client: %w", err)
	}

	return &Client{client: client, bucket: cfg.Bucket}, nil
}

func (c *Client) PutObject(
	ctx context.Context, key string, data io.Reader, size int64, options minio.PutObjectOptions,
) (minio.UploadInfo, error) {

	result, err := c.client.PutObject(ctx, c.bucket, key, data, size, options)
	if err != nil {
		return minio.UploadInfo{}, fmt.Errorf("putting S3 object: %w", err)
	}

	return result, nil
}
