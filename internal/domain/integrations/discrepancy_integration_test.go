//go:build integration

package integrations_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/kadebhug/seatd_v2/internal/app"
	"github.com/kadebhug/seatd_v2/internal/domain/identity"
	"github.com/kadebhug/seatd_v2/internal/domain/integrations"
	"github.com/kadebhug/seatd_v2/internal/domain/operations"
	"github.com/kadebhug/seatd_v2/internal/observability"
	"github.com/kadebhug/seatd_v2/internal/store/db"
)

func TestOngoingConflictKeepsOneEntry(t *testing.T) {
	ctx := context.Background()
	f := createFixture(t, ctx, setupDatabase(t, ctx))
	f.holdConflict(t, ctx)
	first := f.onlyDiscrepancy(t, ctx)

	f.reconcile(t, ctx)
	f.reconcile(t, ctx)
	f.sendWebhook(t, ctx, operations.TableStatusAvailable)

	got := f.onlyDiscrepancy(t, ctx)
	if got.ID != first.ID || !got.CreatedAt.Equal(first.CreatedAt) {
		t.Errorf("entry = %s created %v, want the original %s created %v", got.ID, got.CreatedAt, first.ID, first.CreatedAt)
	}
	if !got.LastSeenAt.After(first.LastSeenAt) {
		t.Errorf("last seen = %v, want later than %v", got.LastSeenAt, first.LastSeenAt)
	}
}

func TestResolveDiscrepancyStaysResolvedWhileConflictIsUnchanged(t *testing.T) {
	ctx := context.Background()
	f := createFixture(t, ctx, setupDatabase(t, ctx))
	f.holdConflict(t, ctx)
	open := f.onlyDiscrepancy(t, ctx)

	resolved, err := f.service.ResolveDiscrepancy(ctx, f.manager, f.connectionID, open.ID)
	if err != nil {
		t.Fatalf("resolve discrepancy: %v", err)
	}
	if resolved.ResolutionState != integrations.ResolutionResolved || resolved.ResolvedAt == nil ||
		resolved.ResolvedBy == nil || *resolved.ResolvedBy != f.manager.ActorRef {
		t.Fatalf("resolved entry = %+v, want resolved by %s", resolved, f.manager.ActorRef)
	}
	if got := f.tableStatus(t, ctx); got != operations.TableStatusOccupied {
		t.Errorf("resolving changed the table to %q", got)
	}

	f.reconcile(t, ctx)
	if got := f.onlyDiscrepancy(t, ctx); got.ResolutionState != integrations.ResolutionResolved {
		t.Errorf("state after reconciling the same conflict = %q, want resolved", got.ResolutionState)
	}

	again, err := f.service.ResolveDiscrepancy(ctx, f.manager, f.connectionID, open.ID)
	if err != nil || !again.ResolvedAt.Equal(*resolved.ResolvedAt) {
		t.Errorf("resolving twice = %v at %v, want the first resolution", err, again.ResolvedAt)
	}
}

func TestUnmappedTableKeepsOneEntryUntilMapped(t *testing.T) {
	ctx := context.Background()
	f := createFixture(t, ctx, setupDatabase(t, ctx))
	f.setPOSStatus(t, ctx, operations.TableStatusAvailable)
	mappings, err := f.service.ListMappings(ctx, f.manager, f.connectionID)
	if err != nil || len(mappings) != 1 {
		t.Fatalf("list mappings: %d found, error = %v", len(mappings), err)
	}
	setMapping := func(tableID uuid.UUID, status string) {
		t.Helper()
		if _, err := f.service.UpdateMapping(ctx, f.manager, mappings[0].ID, tableID, status); err != nil {
			t.Fatalf("update mapping: %v", err)
		}
	}
	setMapping(uuid.Nil, integrations.MappingUnmapped)

	f.reconcile(t, ctx)
	if _, err := f.service.ResolveDiscrepancy(ctx, f.manager, f.connectionID, f.onlyDiscrepancy(t, ctx).ID); err != nil {
		t.Fatalf("resolve discrepancy: %v", err)
	}
	f.reconcile(t, ctx)
	if got := f.onlyDiscrepancy(t, ctx); got.Type != "unmapped_table" || got.ResolutionState != integrations.ResolutionResolved {
		t.Errorf("entry = %s/%s, want unmapped_table/resolved", got.Type, got.ResolutionState)
	}

	setMapping(f.table.ID, integrations.MappingMapped)
	f.reconcile(t, ctx)
	setMapping(uuid.Nil, integrations.MappingUnmapped)
	f.reconcile(t, ctx)
	if got := f.discrepancies(t, ctx); len(got) != 2 || got[0].ResolutionState != integrations.ResolutionReview {
		t.Errorf("entries after unmapping again = %d, want a second, open one", len(got))
	}
}

func TestNewPOSEventReopensResolvedConflict(t *testing.T) {
	ctx := context.Background()
	f := createFixture(t, ctx, setupDatabase(t, ctx))
	f.holdConflict(t, ctx)
	open := f.onlyDiscrepancy(t, ctx)
	if _, err := f.service.ResolveDiscrepancy(ctx, f.manager, f.connectionID, open.ID); err != nil {
		t.Fatalf("resolve discrepancy: %v", err)
	}

	f.sendWebhook(t, ctx, operations.TableStatusAvailable)

	got := f.onlyDiscrepancy(t, ctx)
	if got.ResolutionState != integrations.ResolutionReview || got.ResolvedAt != nil || got.ResolvedBy != nil {
		t.Errorf("entry after a new POS event = %+v, want open again", got)
	}
}

func TestConflictClosesWhenItEnds(t *testing.T) {
	ctx := context.Background()
	pool := setupDatabase(t, ctx)

	tests := []struct {
		name string
		end  func(*testing.T, fixture, db.AssistRequest)
	}{
		{name: "reconciliation finds both sides agree", end: func(t *testing.T, f fixture, _ db.AssistRequest) {
			f.setPOSStatus(t, ctx, operations.TableStatusOccupied)
			f.reconcile(t, ctx)
		}},
		{name: "reconciliation corrects the table", end: func(t *testing.T, f fixture, assist db.AssistRequest) {
			f.resolveAssist(t, ctx, assist)
			f.reconcile(t, ctx)
		}},
		{name: "webhook agrees with the table", end: func(t *testing.T, f fixture, _ db.AssistRequest) {
			f.sendWebhook(t, ctx, operations.TableStatusOccupied)
		}},
		{name: "webhook changes the table", end: func(t *testing.T, f fixture, assist db.AssistRequest) {
			f.resolveAssist(t, ctx, assist)
			f.sendWebhook(t, ctx, operations.TableStatusAvailable)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := createFixture(t, ctx, pool)
			assist := f.holdConflict(t, ctx)
			held := f.onlyDiscrepancy(t, ctx)

			tt.end(t, f, assist)

			var found bool
			for _, d := range f.discrepancies(t, ctx) {
				if d.ResolutionState == integrations.ResolutionReview {
					t.Errorf("entry %s is still open", d.ID)
				}
				if d.ID == held.ID {
					found = true
					if d.ResolutionState != integrations.ResolutionResolved || d.ResolvedBy == nil ||
						*d.ResolvedBy != integrations.ResolvedBySystem {
						t.Errorf("held entry = %+v, want resolved by the system", d)
					}
				}
			}
			if !found {
				t.Error("the ended conflict is no longer listed")
			}
		})
	}
}

func TestConflictAfterAnEndedOneGetsNewEntry(t *testing.T) {
	ctx := context.Background()
	f := createFixture(t, ctx, setupDatabase(t, ctx))
	f.holdConflict(t, ctx)
	first := f.onlyDiscrepancy(t, ctx)
	if _, err := f.service.ResolveDiscrepancy(ctx, f.manager, f.connectionID, first.ID); err != nil {
		t.Fatalf("resolve discrepancy: %v", err)
	}
	f.setPOSStatus(t, ctx, operations.TableStatusOccupied)
	f.reconcile(t, ctx)
	f.setPOSStatus(t, ctx, operations.TableStatusAvailable)
	f.reconcile(t, ctx)

	got := f.discrepancies(t, ctx)
	if len(got) != 2 || got[0].ResolutionState != integrations.ResolutionReview || got[1].ID != first.ID {
		t.Fatalf("entries = %+v, want a new open entry listed before the resolved one", got)
	}
	if *got[1].ResolvedBy != f.manager.ActorRef {
		t.Errorf("first entry resolved by %s, want the manager kept", *got[1].ResolvedBy)
	}
}

func TestResolveDiscrepancyRejects(t *testing.T) {
	ctx := context.Background()
	pool := setupDatabase(t, ctx)
	f := createFixture(t, ctx, pool)
	other := createFixture(t, ctx, pool)
	f.holdConflict(t, ctx)
	open := f.onlyDiscrepancy(t, ctx)

	waiter := f.manager
	waiter.ActorRef = "user:waiter-" + uuid.NewString()
	inAdminTx(t, ctx, pool, func(tx pgx.Tx) {
		if _, err := db.New(tx).CreateLocationMembership(ctx, db.CreateLocationMembershipParams{
			OrganisationID: waiter.OrganisationID, LocationID: waiter.LocationID, MemberRef: waiter.ActorRef, Role: identity.RoleWaiter,
		}); err != nil {
			t.Fatalf("create waiter membership: %v", err)
		}
	})

	// A correction Seatd already applied has nothing left to resolve.
	corrected := other
	corrected.setPOSStatus(t, ctx, operations.TableStatusOccupied)
	corrected.reconcile(t, ctx)
	autoCorrected := corrected.onlyDiscrepancy(t, ctx)

	tests := []struct {
		name         string
		actor        integrations.TenantActor
		connectionID uuid.UUID
		id           uuid.UUID
		want         error
	}{
		{"actor without manage permission", waiter, f.connectionID, open.ID, integrations.ErrForbidden},
		{"another tenant", other.manager, other.connectionID, open.ID, integrations.ErrNotFound},
		{"another connection", f.manager, uuid.New(), open.ID, integrations.ErrNotFound},
		{"automatic correction", other.manager, other.connectionID, autoCorrected.ID, integrations.ErrValidation},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := f.service.ResolveDiscrepancy(ctx, tt.actor, tt.connectionID, tt.id); !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
	if got := f.onlyDiscrepancy(t, ctx); got.ResolutionState != integrations.ResolutionReview {
		t.Errorf("rejected calls left the entry %q, want review_required", got.ResolutionState)
	}
}

func TestOpenDiscrepancyMetricCountsOnlyEntriesNeedingReview(t *testing.T) {
	ctx := context.Background()
	pool := setupDatabase(t, ctx)
	f := createFixture(t, ctx, pool)
	corrected := createFixture(t, ctx, pool)
	corrected.setPOSStatus(t, ctx, operations.TableStatusOccupied)
	corrected.reconcile(t, ctx)

	metrics := observability.NewServiceMetrics(app.Config{Name: "api", Environment: app.EnvTest}, nil)
	metrics.RegisterOperationalDB(pool)
	assertOpen := func(want int) {
		t.Helper()
		response := httptest.NewRecorder()
		metrics.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for _, line := range strings.Split(response.Body.String(), "\n") {
			if strings.HasPrefix(line, "seatd_integration_discrepancies_open_total{") {
				if !strings.HasSuffix(line, fmt.Sprintf("} %d", want)) {
					t.Errorf("open metric = %q, want %d", line, want)
				}
				return
			}
		}
		t.Error("open discrepancy metric not exported")
	}

	assertOpen(0)
	f.holdConflict(t, ctx)
	assertOpen(1)
	if _, err := f.service.ResolveDiscrepancy(ctx, f.manager, f.connectionID, f.onlyDiscrepancy(t, ctx).ID); err != nil {
		t.Fatalf("resolve discrepancy: %v", err)
	}
	assertOpen(0)
}

func TestLifecycleMigrationCollapsesExistingDuplicates(t *testing.T) {
	ctx := context.Background()
	pool := setupDatabase(t, ctx)
	f := createFixture(t, ctx, pool)
	run := func(path string) {
		t.Helper()
		sql, err := os.ReadFile("../../../infra/database/migrations/" + path)
		if err != nil {
			t.Fatalf("read migration: %v", err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %s: %v", path, err)
		}
	}
	run("000017_integration_discrepancy_lifecycle.down.sql")
	inAdminTx(t, ctx, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(ctx, `
WITH run AS (
    INSERT INTO integration_reconciliation_runs (organisation_id, location_id, connection_id)
    VALUES ($1, $2, $3) RETURNING id
)
INSERT INTO integration_discrepancies (
    organisation_id, location_id, connection_id, reconciliation_run_id, external_table_id,
    discrepancy_type, resolution_state, created_at
)
SELECT $1, $2, $3, run.id, 'ref-t1', 'ambiguous_conflict', 'review_required', now() - make_interval(mins => n)
FROM run, generate_series(1, 3) AS n
`, f.manager.OrganisationID, f.manager.LocationID, f.connectionID); err != nil {
			t.Fatalf("insert duplicates: %v", err)
		}
	})

	// The Docker path in check-migrations re-applies every file, so run it twice.
	run("000017_integration_discrepancy_lifecycle.up.sql")
	run("000017_integration_discrepancy_lifecycle.up.sql")

	got := f.discrepancies(t, ctx)
	if len(got) != 3 {
		t.Fatalf("entries = %d, want all 3 kept", len(got))
	}
	for i, d := range got {
		want := integrations.ResolutionResolved
		if i == 0 {
			want = integrations.ResolutionReview
		}
		if d.ResolutionState != want || !d.LastSeenAt.Equal(d.CreatedAt) {
			t.Errorf("entry %d = %s, created %v, last seen %v; want %s", i, d.ResolutionState, d.CreatedAt, d.LastSeenAt, want)
		}
	}
	if !got[0].CreatedAt.After(got[1].CreatedAt) {
		t.Error("the newest entry should be the one left open")
	}
}

// holdConflict leaves an occupied table with an open assist while the POS,
// both live and when polled, says it is available.
func (f fixture) holdConflict(t *testing.T, ctx context.Context) db.AssistRequest {
	t.Helper()
	f.occupy(t, ctx)
	assist := f.requestAssist(t, ctx)
	f.setPOSStatus(t, ctx, operations.TableStatusAvailable)
	f.sendWebhook(t, ctx, operations.TableStatusAvailable)
	return assist
}

func (f fixture) setPOSStatus(t *testing.T, ctx context.Context, status string) {
	t.Helper()
	inAdminTx(t, ctx, f.pool, func(tx pgx.Tx) {
		config := fmt.Sprintf(`{"referenceTables":[{"externalTableId":%q,"status":%q}]}`, externalTableID, status)
		if _, err := tx.Exec(ctx, "UPDATE integration_connections SET config = $2 WHERE id = $1", f.connectionID, config); err != nil {
			t.Fatalf("set POS status: %v", err)
		}
	})
}

func (f fixture) reconcile(t *testing.T, ctx context.Context) {
	t.Helper()
	if _, err := f.service.Reconcile(ctx, f.manager, f.connectionID); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func (f fixture) resolveAssist(t *testing.T, ctx context.Context, assist db.AssistRequest) {
	t.Helper()
	if _, err := f.ops.ResolveAssist(ctx, f.changeAssist(assist)); err != nil {
		t.Fatalf("resolve assist: %v", err)
	}
}

func (f fixture) onlyDiscrepancy(t *testing.T, ctx context.Context) integrations.Discrepancy {
	t.Helper()
	got := f.discrepancies(t, ctx)
	if len(got) != 1 {
		t.Fatalf("entries = %d, want 1", len(got))
	}
	return got[0]
}
