//go:build integration

package integrations_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kadebhug/seatd_v2/internal/domain/identity"
	"github.com/kadebhug/seatd_v2/internal/domain/integrations"
	"github.com/kadebhug/seatd_v2/internal/domain/operations"
	"github.com/kadebhug/seatd_v2/internal/store"
	"github.com/kadebhug/seatd_v2/internal/store/db"
)

const (
	webhookSecret   = "integration-test-secret"
	externalTableID = "ref-t1"
)

func TestReceiveWebhookHoldsConflictWithOpenAssist(t *testing.T) {
	ctx := context.Background()
	pool := setupDatabase(t, ctx)

	tests := []struct {
		name         string
		occupied     bool
		acknowledged bool
		eventStatus  string
		wantStatus   string
	}{
		{
			name:        "clear with pending assist",
			occupied:    true,
			eventStatus: operations.TableStatusAvailable,
			wantStatus:  operations.TableStatusOccupied,
		},
		{
			name:         "clear with acknowledged assist",
			occupied:     true,
			acknowledged: true,
			eventStatus:  operations.TableStatusAvailable,
			wantStatus:   operations.TableStatusOccupied,
		},
		{
			name:        "occupy with pending assist",
			eventStatus: operations.TableStatusOccupied,
			wantStatus:  operations.TableStatusAvailable,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := createFixture(t, ctx, pool)
			if tt.occupied {
				f.occupy(t, ctx)
			}
			assist := f.requestAssist(t, ctx)
			if tt.acknowledged {
				if _, err := f.ops.AcknowledgeAssist(ctx, f.changeAssist(assist)); err != nil {
					t.Fatalf("acknowledge assist: %v", err)
				}
			}

			result := f.sendWebhook(t, ctx, tt.eventStatus)

			if got := f.tableStatus(t, ctx); got != tt.wantStatus {
				t.Errorf("table status = %q, want held at %q", got, tt.wantStatus)
			}
			if result.Applied {
				t.Error("held webhook reported as applied")
			}
			if result.Webhook.ProcessingState != integrations.WebhookSkipped || result.Webhook.LastError == nil {
				t.Errorf("webhook state = %q, last error = %v, want skipped with a reason",
					result.Webhook.ProcessingState, result.Webhook.LastError)
			}

			got := f.discrepancies(t, ctx)
			if len(got) != 1 {
				t.Fatalf("discrepancies visible to manager = %d, want 1", len(got))
			}
			d := got[0]
			if d.Type != "ambiguous_conflict" || d.ResolutionState != integrations.ResolutionReview {
				t.Errorf("discrepancy = %s/%s, want ambiguous_conflict/review_required", d.Type, d.ResolutionState)
			}
			if d.TableID == nil || *d.TableID != f.table.ID {
				t.Errorf("discrepancy table = %v, want %s", d.TableID, f.table.ID)
			}
			if d.SeatdState == nil || *d.SeatdState != tt.wantStatus ||
				d.ExternalState == nil || *d.ExternalState != tt.eventStatus {
				t.Errorf("discrepancy states = %v -> %v, want %s -> %s",
					d.SeatdState, d.ExternalState, tt.wantStatus, tt.eventStatus)
			}
			var details map[string]string
			if err := json.Unmarshal(d.Details, &details); err != nil {
				t.Fatalf("decode details: %v", err)
			}
			if details["source"] != "webhook" || details["externalEventId"] != result.Webhook.ExternalEventID {
				t.Errorf("discrepancy details = %v, want the originating webhook", details)
			}
		})
	}
}

func TestReplayWebhookHoldsUntilAssistResolved(t *testing.T) {
	ctx := context.Background()
	f := createFixture(t, ctx, setupDatabase(t, ctx))
	f.occupy(t, ctx)
	assist := f.requestAssist(t, ctx)
	held := f.sendWebhook(t, ctx, operations.TableStatusAvailable)

	replayed, err := f.service.ReplayWebhook(ctx, f.manager, held.Webhook.ID)
	if err != nil {
		t.Fatalf("replay held webhook: %v", err)
	}
	if replayed.Applied || replayed.Webhook.ProcessingState != integrations.WebhookSkipped {
		t.Errorf("replay with open assist: applied = %v, state = %q", replayed.Applied, replayed.Webhook.ProcessingState)
	}
	if got := f.tableStatus(t, ctx); got != operations.TableStatusOccupied {
		t.Fatalf("table status after replay = %q, want occupied", got)
	}

	if _, err := f.ops.ResolveAssist(ctx, f.changeAssist(assist)); err != nil {
		t.Fatalf("resolve assist: %v", err)
	}
	replayed, err = f.service.ReplayWebhook(ctx, f.manager, held.Webhook.ID)
	if err != nil {
		t.Fatalf("replay after resolving: %v", err)
	}
	if !replayed.Applied || replayed.Webhook.ProcessingState != integrations.WebhookProcessed {
		t.Errorf("replay after resolving: applied = %v, state = %q", replayed.Applied, replayed.Webhook.ProcessingState)
	}
	if got := f.tableStatus(t, ctx); got != operations.TableStatusAvailable {
		t.Errorf("table status = %q, want available", got)
	}
}

func TestReceiveWebhookAppliesWithoutOpenAssist(t *testing.T) {
	ctx := context.Background()
	f := createFixture(t, ctx, setupDatabase(t, ctx))

	for _, status := range []string{operations.TableStatusOccupied, operations.TableStatusAvailable} {
		result := f.sendWebhook(t, ctx, status)
		if !result.Applied || result.Webhook.ProcessingState != integrations.WebhookProcessed {
			t.Errorf("%s webhook: applied = %v, state = %q", status, result.Applied, result.Webhook.ProcessingState)
		}
		if got := f.tableStatus(t, ctx); got != status {
			t.Errorf("table status = %q, want %q", got, status)
		}
	}
	if got := f.discrepancies(t, ctx); len(got) != 0 {
		t.Errorf("discrepancies = %d, want 0", len(got))
	}
}

type fixture struct {
	pool         *pgxpool.Pool
	ops          *operations.Service
	service      *integrations.Service
	manager      integrations.TenantActor
	table        db.Table
	connectionID uuid.UUID
}

func (f fixture) occupy(t *testing.T, ctx context.Context) {
	t.Helper()
	if _, err := f.ops.OccupyTable(ctx, operations.OccupyTableParams{
		OrganisationID:  f.manager.OrganisationID,
		LocationID:      f.manager.LocationID,
		TableID:         f.table.ID,
		ExpectedVersion: 1,
		ActorRef:        f.manager.ActorRef,
		Source:          "waiter",
	}); err != nil {
		t.Fatalf("occupy table: %v", err)
	}
}

func (f fixture) requestAssist(t *testing.T, ctx context.Context) db.AssistRequest {
	t.Helper()
	assist, err := f.ops.RequestAssist(ctx, operations.RequestAssistParams{
		OrganisationID: f.manager.OrganisationID,
		LocationID:     f.manager.LocationID,
		TableID:        f.table.ID,
		RequestedBy:    f.manager.ActorRef,
		Source:         "waiter",
	})
	if err != nil {
		t.Fatalf("request assist: %v", err)
	}
	return assist
}

func (f fixture) changeAssist(assist db.AssistRequest) operations.ChangeAssistParams {
	return operations.ChangeAssistParams{
		OrganisationID:  f.manager.OrganisationID,
		LocationID:      f.manager.LocationID,
		AssistID:        assist.ID,
		ExpectedVersion: assist.Version,
		ActorRef:        f.manager.ActorRef,
	}
}

func (f fixture) sendWebhook(t *testing.T, ctx context.Context, status string) integrations.WebhookResult {
	t.Helper()
	t.Setenv("SEATD_REFERENCE_POS_WEBHOOK_SECRET", webhookSecret)
	payload := []byte(fmt.Sprintf(`{"eventId":%q,"externalTableId":%q,"status":%q}`, "evt-"+uuid.NewString(), externalTableID, status))
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	_, _ = mac.Write(payload)
	result, err := f.service.ReceiveWebhook(ctx, integrations.VendorReferencePOS, f.connectionID, hex.EncodeToString(mac.Sum(nil)), payload)
	if err != nil {
		t.Fatalf("receive webhook: %v", err)
	}
	return result
}

func (f fixture) tableStatus(t *testing.T, ctx context.Context) string {
	t.Helper()
	var status string
	inAdminTx(t, ctx, f.pool, func(tx pgx.Tx) {
		if err := tx.QueryRow(ctx, "SELECT status FROM table_occupancy WHERE table_id = $1", f.table.ID).Scan(&status); err != nil {
			t.Fatalf("read table status: %v", err)
		}
	})
	return status
}

func (f fixture) discrepancies(t *testing.T, ctx context.Context) []integrations.Discrepancy {
	t.Helper()
	discrepancies, err := f.service.ListDiscrepancies(ctx, f.manager, f.connectionID)
	if err != nil {
		t.Fatalf("list discrepancies: %v", err)
	}
	return discrepancies
}

func setupDatabase(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()
	databaseURL := os.Getenv("SEATD_INTEGRATION_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("set SEATD_INTEGRATION_DATABASE_URL to run integration tests")
	}
	pool, err := store.OpenPool(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open database pool: %v", err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "DROP SCHEMA public CASCADE; CREATE SCHEMA public;"); err != nil {
		t.Fatalf("reset schema: %v", err)
	}
	paths, err := filepath.Glob("../../../infra/database/migrations/*.up.sql")
	if err != nil || len(paths) == 0 {
		t.Fatalf("find migrations: %d found, error = %v", len(paths), err)
	}
	for _, path := range paths {
		sql, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read migration %s: %v", path, err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply migration %s: %v", path, err)
		}
	}
	return pool
}

func createFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool) fixture {
	t.Helper()
	suffix := strings.ReplaceAll(uuid.NewString(), "-", "")
	ops := operations.NewService(pool)
	f := fixture{pool: pool, ops: ops, service: integrations.NewService(pool, ops)}
	must := func(step string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	inAdminTx(t, ctx, pool, func(tx pgx.Tx) {
		q := db.New(tx)
		org, err := q.CreateOrganisation(ctx, db.CreateOrganisationParams{
			Slug: "org-" + suffix, Name: "Integrations",
			LegacyRestaurantID: pgtype.Text{String: "legacy-org-" + suffix, Valid: true},
		})
		must("create organisation", err)
		location, err := q.CreateLocation(ctx, db.CreateLocationParams{
			OrganisationID: org.ID, Slug: "location-" + suffix, Name: "Main", Timezone: "Africa/Johannesburg",
			LegacyRestaurantID: pgtype.Text{String: "legacy-location-" + suffix, Valid: true},
		})
		must("create location", err)
		floor, err := q.CreateFloor(ctx, db.CreateFloorParams{
			OrganisationID: org.ID, LocationID: location.ID, Slug: "floor-" + suffix, Name: "Ground",
			Canvas: []byte(`{"width":1200,"height":800,"unit":"px"}`),
		})
		must("create floor", err)
		zone, err := q.CreateZone(ctx, db.CreateZoneParams{
			OrganisationID: org.ID, LocationID: location.ID, FloorID: floor.ID, Name: "Patio",
		})
		must("create zone", err)
		f.table, err = q.CreateTable(ctx, db.CreateTableParams{
			OrganisationID: org.ID, LocationID: location.ID, FloorID: floor.ID, ZoneID: zone.ID,
			Label: "T1", CapacityLabel: "4", Shape: "rectangle",
			Geometry: []byte(`{"x":120,"y":160,"width":120,"height":80,"rotation":0}`),
		})
		must("create table", err)
		_, err = q.CreateTableOccupancy(ctx, db.CreateTableOccupancyParams{
			TableID: f.table.ID, OrganisationID: org.ID, LocationID: location.ID,
		})
		must("create table occupancy", err)

		f.manager = integrations.TenantActor{OrganisationID: org.ID, LocationID: location.ID, ActorRef: "user:manager-" + suffix}
		_, err = q.CreateLocationMembership(ctx, db.CreateLocationMembershipParams{
			OrganisationID: org.ID, LocationID: location.ID, MemberRef: f.manager.ActorRef, Role: identity.RoleLocationManager,
		})
		must("create manager membership", err)

		must("create connection", tx.QueryRow(ctx, `
INSERT INTO integration_connections (organisation_id, location_id, vendor, display_name, credential_ref)
VALUES ($1, $2, $3, 'Reference POS', 'env:test')
RETURNING id
`, org.ID, location.ID, integrations.VendorReferencePOS).Scan(&f.connectionID))
		_, err = tx.Exec(ctx, `
INSERT INTO integration_table_mappings (organisation_id, location_id, connection_id, external_table_id, table_id, status)
VALUES ($1, $2, $3, $4, $5, 'mapped')
`, org.ID, location.ID, f.connectionID, externalTableID, f.table.ID)
		must("create mapping", err)
	})
	return f
}

func inAdminTx(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx)) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT set_config('seatd.platform_admin', 'true', true)"); err != nil {
		t.Fatalf("set admin context: %v", err)
	}
	fn(tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit transaction: %v", err)
	}
}
