package health

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"time"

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

func NewServer(config *HTTPConfig, log *slog.Logger, db *sql.DB) *Server {
	mux := http.NewServeMux()
	handler := func(w http.ResponseWriter, r *http.Request) {
		if err := db.PingContext(r.Context()); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}

		_, _ = w.Write([]byte("ok\n"))
	}

	mux.HandleFunc("GET /health", handler)
	mux.HandleFunc("GET /health/ready", handler)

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
	s.log.InfoContext(ctx, "starting health server", slog.String("address", s.server.Addr))

	if err := runtime.ServeHTTP(ctx, s.server); err != nil {
		return fmt.Errorf("running health server: %w", err)
	}

	return nil
}
