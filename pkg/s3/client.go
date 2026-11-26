package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

type Config struct {
	Endpoint            string `yaml:"endpoint"`
	AccessKeyID         string `yaml:"accessKeyId"`
	SecretAccessKey     string `yaml:"secretAccessKey"`
	AccessKeyIDFile     string `yaml:"accessKeyIdFile"`
	SecretAccessKeyFile string `yaml:"secretAccessKeyFile"`
	Bucket              string `yaml:"bucket"`
	UseSSL              bool   `yaml:"useSsl"`
}

type Client struct {
	client *minio.Client
	bucket string
}

func New(cfg *Config) (*Client, error) {
	if cfg == nil || cfg.Endpoint == "" || cfg.Bucket == "" {
		return nil, errors.New("s3.endpoint and s3.bucket are required")
	}

	accessKey, err := keyFromFile(cfg.AccessKeyID, cfg.AccessKeyIDFile)
	if err != nil {
		return nil, fmt.Errorf("reading S3 access key ID: %w", err)
	}
	secretKey, err := keyFromFile(cfg.SecretAccessKey, cfg.SecretAccessKeyFile)
	if err != nil {
		return nil, fmt.Errorf("reading S3 secret access key: %w", err)
	}
	transport, err := minio.DefaultTransport(cfg.UseSSL)
	if err != nil {
		return nil, fmt.Errorf("creating S3 transport: %w", err)
	}

	endpoint := strings.TrimPrefix(strings.TrimPrefix(cfg.Endpoint, "https://"), "http://")
	client, err := minio.New(endpoint, &minio.Options{
		Creds:     credentials.NewStaticV4(accessKey, secretKey, ""),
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

func (c *Client) PresignGet(ctx context.Context, key string, validFor time.Duration) (*url.URL, error) {
	signed, err := c.client.PresignedGetObject(ctx, c.bucket, key, validFor, nil)
	if err != nil {
		return nil, fmt.Errorf("signing S3 object download: %w", err)
	}
	return signed, nil
}

func keyFromFile(fallback, path string) (string, error) {
	if path == "" {
		return fallback, nil
	}

	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("reading credential file: %w", err)
	}
	if len(data) == 0 {
		return "", errors.New("credential file is empty")
	}

	return string(data), nil
}
