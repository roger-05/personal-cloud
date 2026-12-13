package auth

import (
	"context"
	"strings"
	"testing"
)

func TestUpdateDisplayName(t *testing.T) {
	svc, _, _ := newTestService(t, true)
	u := mustRegister(t, svc, "owner@example.com")

	got, err := svc.UpdateDisplayName(context.Background(), u.ID, "  New Name ")
	if err != nil {
		t.Fatal(err)
	}
	if got.DisplayName != "New Name" || got.Email != "owner@example.com" {
		t.Errorf("got %+v", got)
	}
	for _, bad := range []string{"", "   ", "bad\x00name", strings.Repeat("x", maxNameRunes+1)} {
		_, err := svc.UpdateDisplayName(context.Background(), u.ID, bad)
		requireCode(t, err, 422, "validation_failed")
	}
	_, err = svc.UpdateDisplayName(context.Background(), "missing", "Name")
	requireCode(t, err, 401, "unauthenticated")
}

func TestUpdateMeHTTP(t *testing.T) {
	ts := newTestServer(t, true)
	c := sessionCookie(t, ts.do("POST", "/api/v1/auth/register", registerBody("owner@example.com")))

	if rr := ts.do("PATCH", "/api/v1/auth/me", `{"display_name":"X"}`); rr.Code != 401 {
		t.Errorf("anonymous: %d", rr.Code)
	}
	if rr := ts.do("PATCH", "/api/v1/auth/me", `{"display_name":""}`, c); rr.Code != 422 {
		t.Errorf("empty: %d", rr.Code)
	}
	if rr := ts.do("PATCH", "/api/v1/auth/me", `{"display_name":"Renamed"}`, c); rr.Code != 200 || !strings.Contains(rr.Body.String(), "Renamed") {
		t.Errorf("rename: %d %s", rr.Code, rr.Body.String())
	}
	if rr := ts.do("GET", "/api/v1/auth/me", "", c); !strings.Contains(rr.Body.String(), "Renamed") {
		t.Errorf("not persisted: %s", rr.Body.String())
	}
}
