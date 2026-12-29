//go:build integration

package operations_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kadebhug/seatd_v2/internal/domain/operations"
	"github.com/kadebhug/seatd_v2/internal/store/db"
)

func TestGuestQRFlowWithTenantIsolationEnforced(t *testing.T) {
	ctx := context.Background()
	fixtures := setupDatabase(t, ctx)
	venue := createFixture(t, ctx, fixtures)
	otherVenue := createFixture(t, ctx, fixtures)
	service := operations.NewService(openRestrictedPool(t, ctx))

	venueQR := seatTableWithQR(t, ctx, service, venue)
	otherQR := seatTableWithQR(t, ctx, service, otherVenue)

	for _, tc := range []struct {
		name  string
		token string
		want  fixture
	}{
		{name: "venue", token: venueQR.Token, want: venue},
		{name: "other venue", token: otherQR.Token, want: otherVenue},
	} {
		guest, err := service.GuestContext(ctx, tc.token)
		if err != nil {
			t.Fatalf("%s guest context: %v", tc.name, err)
		}
		if guest.OrganisationID != tc.want.Organisation.ID || guest.LocationID != tc.want.Location.ID || guest.TableID != tc.want.Table.ID {
			t.Fatalf("%s guest context = %+v, want its own table", tc.name, guest)
		}
	}

	assist, _, err := service.CreateGuestRequest(ctx, operations.GuestRequestParams{
		Token:          venueQR.Token,
		ActionKey:      "call_waiter",
		IdempotencyKey: uuid.New(),
		PayloadHash:    payloadHash("create"),
	}, encodeAssist)
	if err != nil {
		t.Fatalf("create guest request: %v", err)
	}
	if assist.TableID != venue.Table.ID || assist.Status != operations.AssistStatusPending {
		t.Fatalf("assist = %+v, want pending on the scanned table", assist)
	}

	found, err := service.GetGuestRequest(ctx, venueQR.Token, assist.ID)
	if err != nil {
		t.Fatalf("get guest request: %v", err)
	}
	if found.ID != assist.ID {
		t.Fatalf("assist id = %s, want %s", found.ID, assist.ID)
	}

	if _, err := service.GetGuestRequest(ctx, otherQR.Token, assist.ID); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("read through another venue's code: error = %v, want not found", err)
	}
	cancel := operations.GuestCancelParams{
		Token:          otherQR.Token,
		AssistID:       assist.ID,
		IdempotencyKey: uuid.New(),
		PayloadHash:    payloadHash("cancel"),
	}
	if _, _, err := service.CancelGuestRequest(ctx, cancel, encodeAssist); !errors.Is(err, operations.ErrNotFound) {
		t.Fatalf("cancel through another venue's code: error = %v, want not found", err)
	}

	cancel.Token = venueQR.Token
	cancelled, _, err := service.CancelGuestRequest(ctx, cancel, encodeAssist)
	if err != nil {
		t.Fatalf("cancel guest request: %v", err)
	}
	if cancelled.Status != operations.AssistStatusCancelled {
		t.Fatalf("cancelled status = %q, want cancelled", cancelled.Status)
	}
}

func TestGuestQRLookupFailsClosedWithTenantIsolationEnforced(t *testing.T) {
	ctx := context.Background()
	fixtures := setupDatabase(t, ctx)
	venue := createFixture(t, ctx, fixtures)
	pool := openRestrictedPool(t, ctx)
	service := operations.NewService(pool)

	revoked := seatTableWithQR(t, ctx, service, venue)
	if _, err := service.RevokeTableQRCapability(ctx, venue.Organisation.ID, venue.Location.ID, venue.Table.ID, revoked.ID); err != nil {
		t.Fatalf("revoke qr capability: %v", err)
	}
	active := exportQR(t, ctx, service, venue)

	for _, tc := range []struct {
		name  string
		token string
	}{
		{name: "revoked", token: revoked.Token},
		{name: "matching prefix only", token: active.LookupPrefix + "-not-the-real-secret"},
		{name: "prefix alone", token: active.LookupPrefix},
		{name: "unknown", token: "unknown-token-that-is-long-enough"},
	} {
		if _, err := service.GuestContext(ctx, tc.token); !errors.Is(err, operations.ErrNotFound) {
			t.Fatalf("%s token: error = %v, want not found", tc.name, err)
		}
		assertNoTenantAccess(t, ctx, pool)
	}

	if _, err := service.GuestContext(ctx, active.Token); err != nil {
		t.Fatalf("active token: %v", err)
	}
	assertNoTenantAccess(t, ctx, pool)
}

// openRestrictedPool connects as seatd_app, which cannot bypass row-level
// security. The test database user is a superuser, so tests on its pool pass
// even when a query has no tenant context. A single connection means that any
// context left behind by one transaction is visible to the next.
func openRestrictedPool(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()

	cfg, err := pgxpool.ParseConfig(os.Getenv("SEATD_INTEGRATION_DATABASE_URL"))
	if err != nil {
		t.Fatalf("parse database url: %v", err)
	}
	cfg.MaxConns = 1
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE seatd_app")
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("open restricted pool: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func seatTableWithQR(t *testing.T, ctx context.Context, service *operations.Service, venue fixture) operations.QRExport {
	t.Helper()

	if _, err := service.OccupyTable(ctx, operations.OccupyTableParams{
		OrganisationID:  venue.Organisation.ID,
		LocationID:      venue.Location.ID,
		TableID:         venue.Table.ID,
		ExpectedVersion: 1,
		ActorRef:        "user:waiter-1",
		Source:          "waiter",
	}); err != nil {
		t.Fatalf("occupy table: %v", err)
	}
	return exportQR(t, ctx, service, venue)
}

func exportQR(t *testing.T, ctx context.Context, service *operations.Service, venue fixture) operations.QRExport {
	t.Helper()

	export, err := service.ExportTableQRCapability(ctx, venue.Organisation.ID, venue.Location.ID, venue.Table.ID, "table", pgtype.Timestamptz{})
	if err != nil {
		t.Fatalf("export qr capability: %v", err)
	}
	return export
}

func assertNoTenantAccess(t *testing.T, ctx context.Context, pool *pgxpool.Pool) {
	t.Helper()

	var visible int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM table_qr_capabilities").Scan(&visible); err != nil {
		t.Fatalf("count visible qr capabilities: %v", err)
	}
	if visible != 0 {
		t.Fatalf("connection can see %d qr capabilities without a tenant context, want 0", visible)
	}
}

func encodeAssist(db.AssistRequest) (int32, []byte, error) {
	return 200, []byte(`{}`), nil
}

func payloadHash(payload string) []byte {
	sum := sha256.Sum256([]byte(payload))
	return sum[:]
}
