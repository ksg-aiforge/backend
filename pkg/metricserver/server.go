package metricserver

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"git.limits.run/ksg/ai_forge/backend/pkg/runtime"
)

type HTTPConfig struct {
	Address      string        `yaml:"address"`
	ReadTimeout  time.Duration `yaml:"readTimeout"`
	WriteTimeout time.Duration `yaml:"writeTimeout"`
	IdleTimeout  time.Duration `yaml:"idleTimeout"`
}

type Server struct {
	server *http.Server
	log    *slog.Logger
}

func NewServer(config *HTTPConfig, log *slog.Logger, registry *prometheus.Registry) *Server {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{EnableOpenMetrics: true}))

	return &Server{
		server: &http.Server{
			Addr:              config.Address,
			Handler:           mux,
			ReadTimeout:       config.ReadTimeout,
			ReadHeaderTimeout: config.ReadTimeout,
			WriteTimeout:      config.WriteTimeout,
			IdleTimeout:       config.IdleTimeout,
		},
		log: log,
	}
}

func (s *Server) Run(ctx context.Context) error {
	s.log.InfoContext(ctx, "starting metrics server", slog.String("address", s.server.Addr))

	if err := runtime.ServeHTTP(ctx, s.server); err != nil {
		return fmt.Errorf("running metrics server: %w", err)
	}

	return nil
}
