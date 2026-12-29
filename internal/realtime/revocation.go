package realtime

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RevocationCheckInterval bounds how long a revoked device can keep an open
// connection.
const RevocationCheckInterval = 5 * time.Second

const revocationCheckTimeout = 5 * time.Second

// RunRevocationChecks closes the connections of devices that are no longer
// trusted, until ctx is done. A connection is only authorized when it opens, so
// without this a revoked device would keep receiving events.
//
// It polls rather than reacting to an event because an outbox event reaches a
// single gateway instance, and would miss a device revoked while it connects.
func RunRevocationChecks(ctx context.Context, pool *pgxpool.Pool, hub *Hub, logger *slog.Logger, interval time.Duration) {
	if logger == nil {
		logger = slog.Default()
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := disconnectRevokedDevices(ctx, pool, hub); err != nil && ctx.Err() == nil {
				logger.ErrorContext(ctx, "realtime revocation check failed", "error", err)
			}
		}
	}
}

// disconnectRevokedDevices leaves every connection open when the check itself
// fails, so a brief database fault does not drop a whole venue. New events also
// come from the database.
func disconnectRevokedDevices(ctx context.Context, pool *pgxpool.Pool, hub *Hub) error {
	connected := hub.connectedDevices()
	if len(connected) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, revocationCheckTimeout)
	defer cancel()

	var revoked []uuid.UUID
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		// The check spans every connected tenant, like connection authorization.
		if _, err := tx.Exec(ctx, "SELECT set_config('seatd.platform_admin', 'true', true)"); err != nil {
			return fmt.Errorf("setting revocation check database context: %w", err)
		}
		rows, err := tx.Query(ctx, `
SELECT connected.id
FROM unnest($1::uuid[]) AS connected(id)
WHERE NOT EXISTS (
    SELECT 1
    FROM devices
    WHERE devices.id = connected.id
      AND devices.trust_state = 'trusted'
      AND devices.revoked_at IS NULL
)`, connected)
		if err != nil {
			return fmt.Errorf("finding revoked realtime devices: %w", err)
		}
		revoked, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return fmt.Errorf("reading revoked realtime devices: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	hub.disconnectDevices(ctx, revoked)
	return nil
}
