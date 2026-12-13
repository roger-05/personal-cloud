// Package health exposes liveness and readiness endpoints.
package health

import (
	"context"
	"net/http"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
	"github.com/personal-cloud/personal-cloud/backend/internal/httpx"
)

// Pinger is satisfied by *pgxpool.Pool.
type Pinger interface {
	Ping(ctx context.Context) error
}

type Handler struct {
	db      Pinger
	version string
}

func New(db Pinger, version string) *Handler { return &Handler{db: db, version: version} }

type response struct {
	Status   string `json:"status"`
	Version  string `json:"version"`
	Database string `json:"database,omitempty"`
}

// Live reports that the process is up.
func (h *Handler) Live(w http.ResponseWriter, r *http.Request) error {
	httpx.WriteJSON(w, http.StatusOK, response{Status: "ok", Version: h.version})
	return nil
}

func (h *Handler) Ready(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	if err := h.db.Ping(ctx); err != nil {
		return apperror.New(http.StatusServiceUnavailable, "database_unavailable", "Database is not reachable").WithCause(err)
	}
	httpx.WriteJSON(w, http.StatusOK, response{Status: "ok", Version: h.version, Database: "ok"})
	return nil
}
