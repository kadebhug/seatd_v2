//go:build integration

package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/kadebhug/seatd_v2/internal/app"
)

func TestResolveIntegrationDiscrepancyRoute(t *testing.T) {
	ctx := context.Background()
	pool := setupHTTPAPIDatabase(t, ctx)
	fixture := createDeviceAuthzFixture(t, ctx, pool)
	handler := NewHandler(app.Config{Environment: app.EnvTest}, nil, pool)

	var connectionID, discrepancyID uuid.UUID
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('seatd.platform_admin', 'true', true)"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
WITH connection AS (
    INSERT INTO integration_connections (organisation_id, location_id, vendor, display_name, credential_ref)
    VALUES ($1, $2, 'reference_pos', 'Reference POS', 'env:test') RETURNING id
), run AS (
    INSERT INTO integration_reconciliation_runs (organisation_id, location_id, connection_id)
    SELECT $1, $2, id FROM connection RETURNING id, connection_id
)
INSERT INTO integration_discrepancies (
    organisation_id, location_id, connection_id, reconciliation_run_id, external_table_id, discrepancy_type
)
SELECT $1, $2, connection_id, id, 'ref-t1', 'unmapped_table' FROM run
RETURNING connection_id, id
`, fixture.Organisation.ID, fixture.Location.ID).Scan(&connectionID, &discrepancyID)
	}); err != nil {
		t.Fatalf("create discrepancy: %v", err)
	}

	base := "/v1/integrations/" + connectionID.String() + "/discrepancies/"
	path := base + discrepancyID.String() + "/resolve"
	assertDeviceRequestForbidden(t, handler, http.MethodPost, path, fixture, fixture.Location.ID, fixture.WaiterRef, "")
	assertDeviceRequestStatus(t, handler, http.MethodPost, base+uuid.NewString()+"/resolve", fixture, fixture.Location.ID, fixture.ManagerRef, "", http.StatusNotFound)
	assertDeviceRequestOK(t, handler, http.MethodPost, path, fixture, fixture.Location.ID, fixture.ManagerRef, "")
}
