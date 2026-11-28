package api

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"git.limits.run/ksg/ai_forge/backend/cmd/ai-forge/app/agent"
	"git.limits.run/ksg/ai_forge/backend/pkg/s3"
	transport "git.limits.run/ksg/ai_forge/backend/server"
	s3Storage "git.limits.run/ksg/ai_forge/backend/storage/s3"
)

var tenderStorageProbeKey = regexp.MustCompile("^sha256/[0-9a-f]{64}$")

func loadSharedS3Config(path string) (*s3.Config, error) {
	root, err := agent.ReadConfigNode(path)
	if err != nil {
		return nil, fmt.Errorf("reading shared S3 configuration: %w", err)
	}
	var config struct {
		S3 *s3.Config `yaml:"s3"`
	}
	if err = root.Decode(&config); err != nil {
		// YAML type errors can include values from the credential fields.
		return nil, errors.New("decoding shared S3 configuration")
	}
	return config.S3, nil
}

func tenderFileStorage(config *s3.Config) (transport.TenderObjectReader, []func(context.Context) error, error) {
	if config == nil {
		return nil, nil, nil
	}
	if (config.AccessKeyID == "" && config.AccessKeyIDFile == "") ||
		(config.SecretAccessKey == "" && config.SecretAccessKeyFile == "") {

		return nil, nil, errors.New("tender file storage requires S3 credentials")
	}
	if !tenderStorageProbeKey.MatchString(config.ReadinessProbeKey) {
		return nil, nil, errors.New("s3.readinessProbeKey must be a sha256 object key")
	}
	client, err := s3.New(config)
	if err != nil {
		return nil, nil, fmt.Errorf("configuring tender file storage: %w", err)
	}
	probeKey := config.ReadinessProbeKey
	probe := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()

		prefix, readErr := client.ReadPrefix(ctx, probeKey, 1)
		if readErr != nil {
			return fmt.Errorf("reading tender file storage probe: %w", readErr)
		}
		if len(prefix) != 1 {
			return errors.New("empty tender file storage probe object")
		}
		return nil
	}
	return s3Storage.NewProcurementReader(client), []func(context.Context) error{probe}, nil
}
