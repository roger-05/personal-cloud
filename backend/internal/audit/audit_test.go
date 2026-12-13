package audit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/personal-cloud/personal-cloud/backend/internal/database"
)

var seq atomic.Int64

func newStore(t *testing.T) (*Store, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("pc_audit_%d_%d", os.Getpid(), seq.Add(1))
	admin.Exec(ctx, "CREATE SCHEMA "+schema)
	cfg, _ := pgxpool.ParseConfig(dsn)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := database.Migrate(ctx, pool, log); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close(); admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); admin.Close() })
	return NewStore(pool, log), pool
}

func TestRecordListFilterAndPaginate(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	for i := 0; i < 7; i++ {
		s.Record(ctx, Event{Name: AuthLogin, Success: i%2 == 0, ActorLabel: fmt.Sprintf("u%d@example.com", i), IP: "203.0.113.5"})
	}
	s.Record(ctx, Event{Name: AdminUserDisabled, Success: true, IP: "10.0.0.1", Detail: map[string]any{"reason": "test"}})

	all, next, err := s.List(ctx, Filter{Limit: 5})
	if err != nil || len(all) != 5 || next == 0 {
		t.Fatalf("page 1: n=%d next=%d err=%v", len(all), next, err)
	}
	if all[0].Event != AdminUserDisabled || all[0].Detail["reason"] != "test" {
		t.Fatalf("newest first: %+v", all[0])
	}
	rest, next2, _ := s.List(ctx, Filter{Limit: 5, BeforeID: next})
	if len(rest) != 3 || next2 != 0 {
		t.Fatalf("page 2: n=%d next=%d", len(rest), next2)
	}
	f := false
	failed, _, _ := s.List(ctx, Filter{EventPrefix: "auth.", Success: &f})
	if len(failed) != 3 {
		t.Fatalf("failed logins: %d", len(failed))
	}
	adm, _, _ := s.List(ctx, Filter{EventPrefix: "admin."})
	if len(adm) != 1 {
		t.Fatalf("prefix filter: %d", len(adm))
	}
	// A hostile prefix cannot act as a wildcard.
	if wild, _, _ := s.List(ctx, Filter{EventPrefix: "%"}); len(wild) != 8 {
		t.Fatalf("percent sign must be neutralised, got %d", len(wild))
	}
	sm, err := s.Summarise(ctx)
	if err != nil || sm.FailedLogins24h != 3 || sm.Logins24h != 4 || sm.AdminActions24h != 1 {
		t.Fatalf("summary: %+v %v", sm, err)
	}
}

func TestHostileValuesAreNeutralisedAndNeverBlockRecording(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()
	s.Record(ctx, Event{Name: AuthLogin, ActorLabel: "evil\nuser\r\n@x" + strings.Repeat("a", 600), IP: "1.2.3.4\n5.6.7.8",
		Detail: map[string]any{"note": "line1\nline2" + strings.Repeat("z", 500), strings.Repeat("k", 100): 1}})
	var label, ip string
	var raw string
	pool.QueryRow(ctx, `SELECT actor_label, ip, detail::text FROM audit_log`).Scan(&label, &ip, &raw)
	if strings.ContainsAny(label+ip+raw, "\r") || strings.Contains(label, "\n") || strings.Contains(ip, "\n") || len(label) > 254 {
		t.Fatalf("not neutralised: %q %q", label, ip)
	}
	if len(raw) > 400 {
		t.Fatalf("detail not clipped: %d bytes", len(raw))
	}
	// Invalid event names are refused (and do not panic or write).
	s.Record(ctx, Event{Name: "DROP TABLE;"})
	var n int
	pool.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&n)
	if n != 1 {
		t.Fatalf("invalid name written: %d rows", n)
	}
	// A cancelled request context must not lose the record.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	s.Record(cctx, Event{Name: AuthLogout, Success: true})
	pool.QueryRow(ctx, `SELECT count(*) FROM audit_log`).Scan(&n)
	if n != 2 {
		t.Fatalf("record lost when the request was cancelled: %d rows", n)
	}
}

func TestPrune(t *testing.T) {
	s, pool := newStore(t)
	ctx := context.Background()
	s.Record(ctx, Event{Name: AuthLogin})
	s.Record(ctx, Event{Name: AuthLogin})
	pool.Exec(ctx, `UPDATE audit_log SET at = now() - interval '400 days' WHERE id = (SELECT min(id) FROM audit_log)`)
	if n, err := s.Prune(ctx, 365*24*time.Hour); err != nil || n != 1 {
		t.Fatalf("prune: %d %v", n, err)
	}
	if n, _ := s.Prune(ctx, 0); n != 0 {
		t.Fatal("zero retention keeps everything")
	}
}
