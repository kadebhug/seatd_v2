//go:build integration

package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kadebhug/seatd_v2/internal/app"
	"github.com/kadebhug/seatd_v2/internal/domain/identity"
	"github.com/kadebhug/seatd_v2/internal/domain/operations"
	"github.com/kadebhug/seatd_v2/internal/store/db"
)

// The request headers mirror SeatdHttpWaiterGateway in
// apps/waiter/lib/data/waiter_gateway.dart. Keep them in step.
func TestWaiterDeviceRunsFloorInProduction(t *testing.T) {
	ctx := context.Background()
	pool := setupHTTPAPIDatabase(t, ctx)
	fixture := createGuestQRFixture(t, ctx, pool)
	assist := prepareWaiterService(t, ctx, pool, fixture)
	handler := NewHandler(app.Config{Environment: app.EnvProduction}, nil, pool)
	paired := pairWaiterDevice(t, ctx, pool, handler, fixture)

	send := func(method, path, body string, status int, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+paired.Credential)
		req.Header.Set(headerOrganisationID, fixture.Organisation.ID.String())
		req.Header.Set(headerLocationID, fixture.Location.ID.String())
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s status = %d, want %d; body: %s", method, path, rec.Code, status, rec.Body.String())
		}
		return rec
	}
	command := func(path, version string) *httptest.ResponseRecorder {
		t.Helper()
		body := `{"commandId":"` + uuid.NewString() + `","expectedVersion":` + version + `}`
		return send(http.MethodPost, path, body, http.StatusOK, nil)
	}

	var floors struct {
		Floors []struct {
			ID string `json:"id"`
		} `json:"floors"`
	}
	decodeResponse(t, send(http.MethodGet, "/v1/floors", "", http.StatusOK, nil), &floors)
	if len(floors.Floors) != 1 || floors.Floors[0].ID != fixture.Floor.ID.String() {
		t.Fatalf("floors = %+v, want the paired location's floor", floors.Floors)
	}
	send(http.MethodGet, "/v1/floors/"+fixture.Floor.ID.String()+"/zones", "", http.StatusOK, nil)

	tablePath := "/v1/tables/" + fixture.Table.ID.String()
	var occupied, cleared tableCommandResponse
	decodeResponse(t, command(tablePath+"/occupy", "1"), &occupied)
	if occupied.Occupancy.Status != operations.TableStatusOccupied {
		t.Fatalf("occupancy after occupy = %q, want occupied", occupied.Occupancy.Status)
	}
	decodeResponse(t, command(tablePath+"/clear", "2"), &cleared)
	if cleared.Occupancy.Status != operations.TableStatusAvailable {
		t.Fatalf("occupancy after clear = %q, want available", cleared.Occupancy.Status)
	}
	command("/v1/assists/"+assist.ID.String()+"/acknowledge", "1")
	command("/v1/assists/"+assist.ID.String()+"/resolve", "2")

	// Work is still attributed to the device, which the credential identifies.
	var attributed int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM operational_events WHERE actor_ref = $1 AND device_id = $2`,
		"device:"+paired.Device.ID, paired.Device.ID,
	).Scan(&attributed); err != nil {
		t.Fatalf("count attributed events: %v", err)
	}
	if attributed != 4 {
		t.Fatalf("events attributed to the device = %d, want 4", attributed)
	}

	for name, value := range map[string]string{
		headerActorRef: "device:" + paired.Device.ID,
		headerDeviceID: paired.Device.ID,
	} {
		rec := send(http.MethodGet, "/v1/floors", "", http.StatusBadRequest, map[string]string{name: value})
		assertAPIErrorMessage(t, rec, "client-supplied identity headers are not accepted")
	}
}

func prepareWaiterService(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fixture guestQRFixture) db.AssistRequest {
	t.Helper()

	q := db.New(pool)
	if _, err := q.CreateLocationMembership(ctx, db.CreateLocationMembershipParams{
		OrganisationID: fixture.Organisation.ID,
		LocationID:     fixture.Location.ID,
		MemberRef:      fixture.ActorRef,
		Role:           identity.RoleLocationManager,
	}); err != nil {
		t.Fatalf("create manager membership: %v", err)
	}
	assist, err := q.CreateAssistRequest(ctx, db.CreateAssistRequestParams{
		OrganisationID: fixture.Organisation.ID,
		LocationID:     fixture.Location.ID,
		TableID:        fixture.Table.ID,
		Source:         "staff",
	})
	if err != nil {
		t.Fatalf("create assist: %v", err)
	}
	return assist
}

func pairWaiterDevice(t *testing.T, ctx context.Context, pool *pgxpool.Pool, handler http.Handler, fixture guestQRFixture) pairDeviceResponse {
	t.Helper()

	code, err := identity.NewService(pool).CreatePairingCode(ctx, identity.CreatePairingCodeParams{
		TenantActor: identity.TenantActor{
			OrganisationID: fixture.Organisation.ID,
			LocationID:     fixture.Location.ID,
			ActorRef:       fixture.ActorRef,
		},
		DeviceType: identity.DeviceTypeWaiterMobile,
	})
	if err != nil {
		t.Fatalf("create pairing code: %v", err)
	}
	body := `{"code":"` + code.Code + `","platform":"flutter","appVersion":"0.1.0","name":"Waiter mobile"}`
	rec := assertPublicRequest(t, handler, http.MethodPost, "/v1/devices/pair", body, http.StatusCreated)
	var paired pairDeviceResponse
	decodeResponse(t, rec, &paired)
	return paired
}
