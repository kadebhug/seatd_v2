//go:build integration

package realtime

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kadebhug/seatd_v2/internal/app"
	"github.com/kadebhug/seatd_v2/internal/domain/identity"
)

func TestRevokingADeviceClosesItsOpenConnection(t *testing.T) {
	ctx := context.Background()
	pool := setupRealtimeDatabase(t, ctx)
	fixture := createAuthFixture(t, ctx, pool)
	other := pairWaiter(t, ctx, pool, fixture)
	hub := NewHub(nil)
	server := httptest.NewServer(NewHandler(app.Config{Environment: app.EnvProduction}, nil, pool, hub, WebSocketConfig{}))
	t.Cleanup(server.Close)

	checksCtx, stopChecks := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunRevocationChecks(checksCtx, pool, hub, nil, 20*time.Millisecond)
	}()
	t.Cleanup(func() {
		stopChecks()
		<-stopped
	})

	connect := func(device identity.RegisterDeviceResult) *bufio.Reader {
		return dialWebSocket(t, server, hub, http.Header{"Authorization": {"Bearer " + device.Secret}})
	}
	revokedReader := connect(fixture.device)
	otherReader := connect(other)

	// Both devices are trusted, so several checks must leave both connected.
	time.Sleep(100 * time.Millisecond)
	if active := hub.MetricsSnapshot().ActiveConnections; active != 2 {
		t.Fatalf("active connections before revocation = %d, want 2", active)
	}

	actor := identity.TenantActor{OrganisationID: fixture.organisationID, ActorRef: memberRef}
	if _, err := identity.NewService(pool).RevokeDevice(ctx, actor, fixture.device.Device.ID); err != nil {
		t.Fatalf("revoke device: %v", err)
	}
	waitFor(t, "the revoked device to be disconnected", func() bool {
		return hub.MetricsSnapshot().ActiveConnections == 1
	})

	eventID := publishTestEvent(ctx, hub, fixture)
	if got := readMessage(t, otherReader).EventID; got != eventID {
		t.Fatalf("other device received %s, want %s", got, eventID)
	}
	// The revoked device may get a close frame, but never the event.
	buffer := make([]byte, 256)
	for {
		n, err := revokedReader.Read(buffer)
		if n > 0 && buffer[0] != 0x80|opClose {
			t.Fatalf("revoked device received frame % x", buffer[:n])
		}
		if err != nil {
			break
		}
	}
}

func TestRevocationCheckKeepsConnectionsWhenDatabaseIsUnavailable(t *testing.T) {
	ctx := context.Background()
	pool := setupRealtimeDatabase(t, ctx)
	fixture := createAuthFixture(t, ctx, pool)
	hub := NewHub(nil)
	hub.Subscribe(Scope{OrganisationID: fixture.organisationID, LocationID: fixture.locationID}, "device", fixture.device.Device.ID, 1)
	pool.Close()

	if err := disconnectRevokedDevices(ctx, pool, hub); err == nil {
		t.Fatal("disconnectRevokedDevices() error = nil, want database error")
	}
	if active := hub.MetricsSnapshot().ActiveConnections; active != 1 {
		t.Fatalf("active connections = %d, want 1", active)
	}
}
