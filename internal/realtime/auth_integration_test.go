//go:build integration

package realtime

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kadebhug/seatd_v2/internal/app"
	"github.com/kadebhug/seatd_v2/internal/domain/events"
	"github.com/kadebhug/seatd_v2/internal/domain/identity"
	"github.com/kadebhug/seatd_v2/internal/store"
	"github.com/kadebhug/seatd_v2/internal/store/db"
)

const memberRef = "user:owner"

type authFixture struct {
	organisationID  uuid.UUID
	locationID      uuid.UUID
	otherLocationID uuid.UUID
	device          identity.RegisterDeviceResult
}

func TestRealtimeAuthorization(t *testing.T) {
	ctx := context.Background()
	pool := setupRealtimeDatabase(t, ctx)
	fixture := createAuthFixture(t, ctx, pool)
	hub := NewHub(nil)
	newServer := func(env string) *httptest.Server {
		server := httptest.NewServer(NewHandler(app.Config{Environment: env}, nil, pool, hub, WebSocketConfig{}))
		t.Cleanup(server.Close)
		return server
	}
	production := newServer(app.EnvProduction)
	local := newServer(app.EnvLocal)

	// These identifiers are all real, so only the missing credential can
	// cause the refusal.
	validIDs := func() http.Header {
		header := http.Header{}
		header.Set(headerOrganisationID, fixture.organisationID.String())
		header.Set(headerLocationID, fixture.locationID.String())
		header.Set(headerActorRef, memberRef)
		header.Set(headerDeviceID, fixture.device.Device.ID.String())
		return header
	}
	withCredential := func(secret string) http.Header {
		header := validIDs()
		header.Set("Authorization", "Bearer "+secret)
		return header
	}

	t.Run("production refuses valid IDs without a credential", func(t *testing.T) {
		for _, path := range protectedRoutes {
			assertStatus(t, production, path, validIDs(), http.StatusUnauthorized)
		}
	})

	t.Run("production refuses an unknown credential", func(t *testing.T) {
		secret, err := identity.GenerateOpaqueSecret()
		if err != nil {
			t.Fatalf("generate secret: %v", err)
		}
		for _, path := range protectedRoutes {
			assertStatus(t, production, path, withCredential(secret), http.StatusUnauthorized)
		}
	})

	t.Run("production serves a paired device", func(t *testing.T) {
		header := withCredential(fixture.device.Secret)
		assertStatus(t, production, "/v1/sync/events", header, http.StatusOK)
		assertSnapshotLocation(t, production, header, fixture.locationID)
	})

	t.Run("snapshot says what the guest asked for", func(t *testing.T) {
		createGuestAssist(t, ctx, pool, fixture, "request_bill")
		status, body := get(t, production, "/v1/sync/location-snapshot", withCredential(fixture.device.Secret))
		if status != http.StatusOK {
			t.Fatalf("snapshot status = %d, want 200; body: %s", status, body)
		}
		var snapshot struct {
			Assists []struct {
				ActionKey string `json:"actionKey"`
			} `json:"assists"`
		}
		if err := json.Unmarshal(body, &snapshot); err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
		if len(snapshot.Assists) != 1 || snapshot.Assists[0].ActionKey != "request_bill" {
			t.Fatalf("snapshot assists = %+v, want one request_bill", snapshot.Assists)
		}
	})

	t.Run("credential decides the location, not the headers", func(t *testing.T) {
		header := withCredential(fixture.device.Secret)
		header.Set(headerLocationID, fixture.otherLocationID.String())
		assertSnapshotLocation(t, production, header, fixture.locationID)
	})

	t.Run("production delivers events to a paired device", func(t *testing.T) {
		assertWebSocketDelivery(t, ctx, production, hub, withCredential(fixture.device.Secret), fixture)
	})

	t.Run("local development still accepts identity headers", func(t *testing.T) {
		assertSnapshotLocation(t, local, validIDs(), fixture.locationID)
	})

	// Runs last because it revokes the shared device.
	t.Run("production refuses a revoked device", func(t *testing.T) {
		actor := identity.TenantActor{OrganisationID: fixture.organisationID, ActorRef: memberRef}
		if _, err := identity.NewService(pool).RevokeDevice(ctx, actor, fixture.device.Device.ID); err != nil {
			t.Fatalf("revoke device: %v", err)
		}
		for _, path := range protectedRoutes {
			assertStatus(t, production, path, withCredential(fixture.device.Secret), http.StatusUnauthorized)
		}
	})
}

func get(t *testing.T, server *httptest.Server, path string, header http.Header) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header = header
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return res.StatusCode, body
}

func assertStatus(t *testing.T, server *httptest.Server, path string, header http.Header, want int) {
	t.Helper()
	if got, body := get(t, server, path, header); got != want {
		t.Errorf("GET %s status = %d, want %d; body: %s", path, got, want, body)
	}
}

func assertSnapshotLocation(t *testing.T, server *httptest.Server, header http.Header, want uuid.UUID) {
	t.Helper()
	status, body := get(t, server, "/v1/sync/location-snapshot", header)
	if status != http.StatusOK {
		t.Fatalf("snapshot status = %d, want 200; body: %s", status, body)
	}
	var snapshot locationSnapshot
	if err := json.Unmarshal(body, &snapshot); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if snapshot.LocationID != want.String() {
		t.Fatalf("snapshot location = %s, want %s", snapshot.LocationID, want)
	}
}

func assertWebSocketDelivery(t *testing.T, ctx context.Context, server *httptest.Server, hub *Hub, header http.Header, fixture authFixture) {
	t.Helper()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatalf("set deadline: %v", err)
	}
	req, err := http.NewRequest(http.MethodGet, server.URL+"/v1/realtime", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header = header
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	if err := req.Write(conn); err != nil {
		t.Fatalf("write upgrade request: %v", err)
	}
	reader := bufio.NewReader(conn)
	res, err := http.ReadResponse(reader, req)
	if err != nil {
		t.Fatalf("read upgrade response: %v", err)
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade status = %d, want 101", res.StatusCode)
	}

	// The handler subscribes to the hub just after it sends the 101 response.
	for deadline := time.Now().Add(5 * time.Second); hub.MetricsSnapshot().ActiveConnections == 0; {
		if time.Now().After(deadline) {
			t.Fatal("websocket client was not subscribed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	event := events.Envelope{
		ID:             uuid.New(),
		Type:           "table.occupied",
		OrganisationID: fixture.organisationID,
		LocationID:     fixture.locationID,
		EntityType:     "table",
		EntityID:       uuid.New(),
		OccurredAt:     time.Now(),
		Data:           json.RawMessage(`{}`),
	}
	hub.Publish(ctx, event)

	// Server frames are unmasked; this message fits the 16-bit length form.
	head := make([]byte, 4)
	if _, err := io.ReadFull(reader, head); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	if head[0] != 0x80|opText || head[1] != 126 {
		t.Fatalf("unexpected frame header % x", head)
	}
	payload := make([]byte, int(head[2])<<8|int(head[3]))
	if _, err := io.ReadFull(reader, payload); err != nil {
		t.Fatalf("read frame payload: %v", err)
	}
	var message Message
	if err := json.Unmarshal(payload, &message); err != nil {
		t.Fatalf("decode message: %v", err)
	}
	if message.EventID != event.ID.String() {
		t.Fatalf("event ID = %s, want %s", message.EventID, event.ID)
	}
}

// createGuestAssist opens a request the way the guest QR flow stores it: the
// chosen action is set and the note is empty.
func createGuestAssist(t *testing.T, ctx context.Context, pool *pgxpool.Pool, fixture authFixture, actionKey string) {
	t.Helper()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('seatd.platform_admin', 'true', true)"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
WITH floor AS (
  INSERT INTO floors (organisation_id, location_id, slug, name)
  VALUES ($1, $2, 'ground', 'Ground') RETURNING id
), zone AS (
  INSERT INTO zones (organisation_id, location_id, floor_id, name)
  SELECT $1, $2, id, 'Main' FROM floor RETURNING id, floor_id
), new_table AS (
  INSERT INTO tables (organisation_id, location_id, floor_id, zone_id, label, capacity_label, shape, geometry)
  SELECT $1, $2, floor_id, id, 'T1', '4', 'square', '{}' FROM zone RETURNING id
)
INSERT INTO assist_requests (organisation_id, location_id, table_id, source, action_key)
SELECT $1, $2, id, 'guest_qr', $3 FROM new_table
`, fixture.organisationID, fixture.locationID, actionKey)
		return err
	})
	if err != nil {
		t.Fatalf("create guest assist: %v", err)
	}
}

func createAuthFixture(t *testing.T, ctx context.Context, pool *pgxpool.Pool) authFixture {
	t.Helper()
	var fixture authFixture
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config('seatd.platform_admin', 'true', true)"); err != nil {
			return err
		}
		q := db.New(tx)
		org, err := q.CreateOrganisation(ctx, db.CreateOrganisationParams{Slug: "realtime-auth", Name: "Realtime Auth"})
		if err != nil {
			return err
		}
		fixture.organisationID = org.ID
		for slug, id := range map[string]*uuid.UUID{"main": &fixture.locationID, "annex": &fixture.otherLocationID} {
			location, err := q.CreateLocation(ctx, db.CreateLocationParams{
				OrganisationID: org.ID,
				Slug:           slug,
				Name:           slug,
				Timezone:       "Africa/Johannesburg",
			})
			if err != nil {
				return err
			}
			*id = location.ID
		}
		_, err = q.CreateOrganisationMembership(ctx, db.CreateOrganisationMembershipParams{
			OrganisationID: org.ID,
			MemberRef:      memberRef,
			Role:           identity.RoleOrganisationOwner,
		})
		return err
	})
	if err != nil {
		t.Fatalf("create fixture: %v", err)
	}
	// Pair through the real flow, because a device is only trusted once paired.
	ident := identity.NewService(pool)
	pairing, err := ident.CreatePairingCode(ctx, identity.CreatePairingCodeParams{
		TenantActor: identity.TenantActor{
			OrganisationID: fixture.organisationID,
			LocationID:     fixture.locationID,
			ActorRef:       memberRef,
		},
		DeviceType: identity.DeviceTypeWaiterMobile,
	})
	if err != nil {
		t.Fatalf("create pairing code: %v", err)
	}
	fixture.device, err = ident.PairDevice(ctx, identity.PairDeviceParams{
		Code:       pairing.Code,
		Platform:   "test",
		AppVersion: "0.1.0",
		Name:       "Waiter",
	})
	if err != nil {
		t.Fatalf("pair device: %v", err)
	}
	return fixture
}

func setupRealtimeDatabase(t *testing.T, ctx context.Context) *pgxpool.Pool {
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
	paths, err := filepath.Glob("../../infra/database/migrations/*.up.sql")
	if err != nil || len(paths) == 0 {
		t.Fatalf("find migrations: %v (found %d)", err, len(paths))
	}
	for _, path := range paths {
		sql, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read migration %s: %v", path, err)
		}
		if _, err := pool.Exec(ctx, strings.TrimSpace(string(sql))); err != nil {
			t.Fatalf("apply migration %s: %v", path, err)
		}
	}
	return pool
}
