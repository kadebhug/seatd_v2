package realtime

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kadebhug/seatd_v2/internal/app"
)

var protectedRoutes = []string{
	"/v1/realtime",
	"/v1/sync/location-snapshot",
	"/v1/sync/events",
}

func newIdentityHeaderRequest(path string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(headerOrganisationID, "11111111-1111-1111-1111-111111111111")
	req.Header.Set(headerLocationID, "22222222-2222-2222-2222-222222222222")
	req.Header.Set(headerActorRef, "user:owner-demo")
	req.Header.Set(headerDeviceID, "66666666-6666-6666-6666-666666666666")
	return req
}

func TestIdentityHeadersWithoutCredentialAreRejectedOutsideDevelopment(t *testing.T) {
	t.Parallel()

	environments := map[string]string{
		"production": app.EnvProduction,
		"staging":    app.EnvStaging,
		"unset":      "",
	}
	for name, env := range environments {
		for _, path := range protectedRoutes {
			t.Run(name+path, func(t *testing.T) {
				t.Parallel()

				handler := NewHandler(app.Config{Environment: env}, nil, nil, nil, WebSocketConfig{})
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, newIdentityHeaderRequest(path))

				if rec.Code != http.StatusUnauthorized {
					t.Fatalf("status = %d, want %d; body: %s", rec.Code, http.StatusUnauthorized, rec.Body.String())
				}
			})
		}
	}
}
