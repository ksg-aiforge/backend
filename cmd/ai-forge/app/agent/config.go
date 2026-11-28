package agent

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"gopkg.in/yaml.v3"

	"git.limits.run/ksg/ai_forge/backend/storage/meilisearch"

	"git.limits.run/ksg/ai_forge/backend/pkg/cockroach"
	"git.limits.run/ksg/ai_forge/backend/pkg/health"
	"git.limits.run/ksg/ai_forge/backend/pkg/metricserver"
	"git.limits.run/ksg/ai_forge/backend/pkg/s3"
)

type Flags struct {
	Config string
	debug  bool
}

func NewFlags() Flags {
	return Flags{Config: "/etc/ai-forge/agent.yaml"}
}

func (f *Flags) Register(flags *pflag.FlagSet) {
	flags.StringVarP(&f.Config, "config", "c", f.Config, "path to the application YAML configuration")
	flags.BoolVar(&f.debug, "debug", f.debug, "enable verbose logging")
}

func (f *Flags) Logger() *slog.Logger {
	level := slog.LevelInfo
	if f.debug {
		level = slog.LevelDebug
	}

	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
}

type Config struct {
	Search      *meilisearch.Config       `yaml:"meilisearch"`
	Cockroach   *cockroach.Config         `yaml:"cockroach"`
	S3          *s3.Config                `yaml:"s3"`
	Health      *health.HTTPConfig        `yaml:"health"`
	Metrics     *metricserver.HTTPConfig  `yaml:"metrics"`
	Procurement ProcurementConfig         `yaml:"procurement"`
	NeuralProxy *NeuralProxyConfig        `yaml:"neuralProxy"`
	LLMStages   map[string]LLMStageConfig `yaml:"llmStages"`
	API         *APIConfig                `yaml:"api"`
	ReadAPI     TenderReadConfig          `yaml:"readAPI"`
}

type APIConfig struct {
	Address                string        `yaml:"address"`
	AllowedOrigins         []string      `yaml:"allowedOrigins"`
	DefaultUserName        string        `yaml:"defaultUserName"`
	ReadTimeout            time.Duration `yaml:"readTimeout"`
	WriteTimeout           time.Duration `yaml:"writeTimeout"`
	IdleTimeout            time.Duration `yaml:"idleTimeout"`
	MaxReceiveBytes        int           `yaml:"maxReceiveBytes"`
	MaxSendBytes           int           `yaml:"maxSendBytes"`
	RequireVersionSettings bool          `yaml:"requireVersionSettings"`
}

type TenderReadConfig struct {
	QualificationVersion string `yaml:"qualificationVersion"`
	Index                string `yaml:"index"`
	MatchingPipeline     string `yaml:"matchingPipeline"`
}

type Schedule struct {
	DiscoveryInterval time.Duration `yaml:"discoveryInterval"`
	RefreshInterval   time.Duration `yaml:"refreshInterval"`
	ReconcileInterval time.Duration `yaml:"reconcileInterval"`
	Overlap           time.Duration `yaml:"overlap"`
}

type ProcurementConfig struct {
	Schedule `yaml:",inline"`

	MatchingWorkers int `yaml:"matchingWorkers"`

	Sources              []SourceConfig       `yaml:"sources"`
	AllowPartialSources  bool                 `yaml:"allowPartialSources"`
	CardWorkers          int                  `yaml:"cardWorkers"`
	AttachmentWorkers    int                  `yaml:"attachmentWorkers"`
	AttachmentPDFWorkers int                  `yaml:"attachmentPDFWorkers"`
	QualificationWorkers int                  `yaml:"qualificationWorkers"`
	Qualification        *QualificationConfig `yaml:"qualification"`
}

type SourceConfig struct {
	Schedule `yaml:",inline"`

	ID             string        `yaml:"id"`
	Endpoint       string        `yaml:"endpoint"`
	RequestSpacing time.Duration `yaml:"requestSpacing"`
}

func LoadConfig(path string) (*Config, error) {
	root, err := ReadConfigNode(path)
	if err != nil {
		return nil, err
	}

	return DecodeConfigNode(root)
}

// ReadConfigNode extracts a shared YAML mapping for both application commands.
func ReadConfigNode(path string) (*yaml.Node, error) {
	file, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("opening config file: %w", err)
	}
	defer func() { _ = file.Close() }()

	var document yaml.Node
	if err = yaml.NewDecoder(file).Decode(&document); err != nil {
		return nil, fmt.Errorf("reading application YAML: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("application YAML must contain a mapping")
	}

	return document.Content[0], nil
}

func DecodeConfigNode(node *yaml.Node) (*Config, error) {
	if node == nil || node.Kind != yaml.MappingNode || len(node.Content) == 0 {
		return nil, errors.New("application YAML must contain a non-empty mapping")
	}

	var config Config
	if err := node.Decode(&config); err != nil {
		return nil, fmt.Errorf("decoding agent config: %w", err)
	}
	if err := config.Procurement.applyDefaults(); err != nil {
		return nil, fmt.Errorf("validating procurement config: %w", err)
	}
	if config.Health == nil {
		config.Health = &health.HTTPConfig{Address: ":8081"}
	}
	if config.Metrics == nil {
		config.Metrics = &metricserver.HTTPConfig{Address: ":9090"}
	}
	if config.API == nil {
		config.API = &APIConfig{}
	}
	if config.API.Address == "" {
		config.API.Address = ":8080"
	}
	if len(config.API.AllowedOrigins) == 0 {
		config.API.AllowedOrigins = []string{"https://softline.ksg.rocks"}
	}
	if config.API.DefaultUserName == "" {
		config.API.DefaultUserName = "Менеджер"
	}
	if config.API.ReadTimeout == 0 {
		config.API.ReadTimeout = 10 * time.Second
	}
	if config.API.IdleTimeout == 0 {
		config.API.IdleTimeout = 60 * time.Second
	}
	if config.API.MaxReceiveBytes == 0 {
		config.API.MaxReceiveBytes = 4 << 20
	}
	if config.API.MaxSendBytes == 0 {
		config.API.MaxSendBytes = 64 << 20
	}
	if config.Health.Address == "" {
		config.Health.Address = ":8081"
	}
	if config.Metrics.Address == "" {
		config.Metrics.Address = ":9090"
	}
	if config.Health.ReadTimeout == 0 {
		config.Health.ReadTimeout = 5 * time.Second
	}
	if config.Metrics.ReadTimeout == 0 {
		config.Metrics.ReadTimeout = 5 * time.Second
	}

	return &config, nil
}

func (c *ProcurementConfig) applyDefaults() error {
	if c.Schedule.hasNegativeDuration() {
		return errors.New("procurement intervals cannot be negative")
	}

	c.Schedule.setDefaults(Schedule{
		DiscoveryInterval: 15 * time.Minute,
		RefreshInterval:   time.Hour,
		ReconcileInterval: 24 * time.Hour,
		Overlap:           time.Hour,
	})

	if c.CardWorkers < 0 || c.AttachmentWorkers < 0 || c.AttachmentPDFWorkers < 0 || c.MatchingWorkers < 0 {
		return errors.New("worker counts cannot be negative")
	}
	if c.CardWorkers == 0 {
		c.CardWorkers = 4
	}
	if c.AttachmentWorkers == 0 {
		c.AttachmentWorkers = 3
	}

	if c.Qualification != nil {
		if err := c.Qualification.SubjectFirst.applyDefaults(); err != nil {
			return err
		}
	}

	ids := make(map[string]struct{}, len(c.Sources))
	for i := range c.Sources {
		source := &c.Sources[i]
		if source.ID == "" || strings.TrimSpace(source.ID) != source.ID {
			return fmt.Errorf("invalid procurement source ID at index %d", i)
		}
		if _, exists := ids[source.ID]; exists {
			return fmt.Errorf("duplicate procurement source %q", source.ID)
		}
		if source.Schedule.hasNegativeDuration() || source.RequestSpacing < 0 {
			return fmt.Errorf("procurement source %q has a negative interval", source.ID)
		}
		ids[source.ID] = struct{}{}
		source.Schedule.setDefaults(c.Schedule)
		if source.RequestSpacing == 0 {
			source.RequestSpacing = 500 * time.Millisecond
		}
	}

	return nil
}

func (s *Schedule) hasNegativeDuration() bool {
	return s.DiscoveryInterval < 0 || s.RefreshInterval < 0 || s.ReconcileInterval < 0 || s.Overlap < 0
}

func (s *Schedule) setDefaults(defaults Schedule) {
	if s.DiscoveryInterval == 0 {
		s.DiscoveryInterval = defaults.DiscoveryInterval
	}
	if s.RefreshInterval == 0 {
		s.RefreshInterval = defaults.RefreshInterval
	}
	if s.ReconcileInterval == 0 {
		s.ReconcileInterval = defaults.ReconcileInterval
	}
	if s.Overlap == 0 {
		s.Overlap = defaults.Overlap
	}
}
