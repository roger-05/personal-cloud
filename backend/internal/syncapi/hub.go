package syncapi

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const notifyChannel = "pc_sync"

// Hub turns PostgreSQL notifications into wake-ups for the WebSockets of the affected owner.
type Hub struct {
	pool *pgxpool.Pool
	log  *slog.Logger

	mu   sync.Mutex
	subs map[string]map[*Subscription]struct{}
}

func NewHub(pool *pgxpool.Pool, log *slog.Logger) *Hub {
	return &Hub{pool: pool, log: log, subs: map[string]map[*Subscription]struct{}{}}
}

// Subscription receives a value on C whenever the owner's tree changed.
type Subscription struct {
	C      chan struct{}
	owner  string
	device string // the device holding this socket; "" when not tied to one
	hub    *Hub
}

func (h *Hub) Subscribe(owner string) *Subscription { return h.SubscribeDevice(owner, "") }

func (h *Hub) SubscribeDevice(owner, device string) *Subscription {
	s := &Subscription{C: make(chan struct{}, 1), owner: owner, device: device, hub: h}
	h.mu.Lock()
	if h.subs[owner] == nil {
		h.subs[owner] = map[*Subscription]struct{}{}
	}
	h.subs[owner][s] = struct{}{}
	h.mu.Unlock()
	return s
}

func (s *Subscription) Close() {
	s.hub.mu.Lock()
	delete(s.hub.subs[s.owner], s)
	if len(s.hub.subs[s.owner]) == 0 {
		delete(s.hub.subs, s.owner)
	}
	s.hub.mu.Unlock()
}

func (h *Hub) LiveDevices(owner string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	seen := map[string]bool{}
	var out []string
	for s := range h.subs[owner] {
		if s.device != "" && !seen[s.device] {
			seen[s.device] = true
			out = append(out, s.device)
		}
	}
	return out
}

func poke(s *Subscription) {
	select {
	case s.C <- struct{}{}:
	default:
	}
}

func (h *Hub) notify(owner string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[owner] {
		poke(s)
	}
}

func (h *Hub) notifyAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, set := range h.subs {
		for s := range set {
			poke(s)
		}
	}
}

// Run listens until ctx ends, reconnecting with backoff.
func (h *Hub) Run(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := h.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		h.log.Warn("sync listener lost its database connection; retrying", "error", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (h *Hub) listen(ctx context.Context) error {
	// A dedicated connection: LISTEN state belongs to one connection and must not be recycled through the pool.
	conn, err := pgx.ConnectConfig(ctx, h.pool.Config().ConnConfig.Copy())
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "LISTEN "+notifyChannel); err != nil {
		return err
	}
	h.notifyAll()
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		h.notify(n.Payload)
	}
}
