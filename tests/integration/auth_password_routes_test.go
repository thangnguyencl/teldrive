package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram/auth/qrlogin"
	"github.com/gotd/td/tg"
	"github.com/tgdrive/teldrive/internal/api"
	"github.com/tgdrive/teldrive/pkg/services"
)

func TestAuthPasswordRoutes_DisabledByDefault(t *testing.T) {
	s := newSuite(t)
	ctx := context.Background()

	public := s.newClientWithToken("")
	if _, err := public.AuthPasswordStatus(ctx); statusCode(err) != http.StatusNotFound {
		t.Fatalf("expected 404 for password status when disabled, got %d err=%v", statusCode(err), err)
	}
	if _, err := public.AuthPasswordLogin(ctx, &api.AuthPasswordLogin{UserName: "admin", Password: "password123"}); statusCode(err) != http.StatusNotFound {
		t.Fatalf("expected 404 for password login when disabled, got %d err=%v", statusCode(err), err)
	}
	if _, err := public.AuthPasswordBootstrap(ctx, &api.AuthPasswordBootstrap{UserName: "admin", Password: "password123", AttemptId: "x"}); statusCode(err) != http.StatusNotFound {
		t.Fatalf("expected 404 for password bootstrap when disabled, got %d err=%v", statusCode(err), err)
	}

	// legacy flow still works when disabled
	loginRes, err := public.AuthLogin(ctx, &api.AuthAttemptSession{
		Session:   "1BvXNhK1zA5P-FAKE-SESSION-9101",
		UserId:    9101,
		UserName:  "user9101",
		Name:      "user9101",
		IsPremium: false,
	})
	if err != nil {
		t.Fatalf("AuthLogin failed when password auth disabled: %v", err)
	}
	if loginRes.SetCookie == "" {
		t.Fatalf("expected auth login cookie")
	}
}

func TestAuthPasswordRoutes_BootstrapThenPasswordLogin(t *testing.T) {
	s := newSuite(t)
	ctx := context.Background()
	s.cfg.JWT.PasswordAuth = true

	public := s.newClientWithToken("")
	status, err := public.AuthPasswordStatus(ctx)
	if err != nil {
		t.Fatalf("AuthPasswordStatus failed: %v", err)
	}
	if !status.Enabled || status.HasUsers || !status.BootstrapRequired {
		t.Fatalf("expected clean bootstrap status, got %+v", status)
	}

	// bootstrap attempt requires credentials
	if _, err := public.AuthCreateAttempt(ctx, &api.AuthAttemptCreate{AuthType: api.AuthAttemptCreateAuthTypeQr}); statusCode(err) != http.StatusBadRequest {
		t.Fatalf("expected 400 for bootstrap attempt without credentials, got %d err=%v", statusCode(err), err)
	}
}

func TestAuthPasswordRoutes_BootstrapValidation(t *testing.T) {
	s := newSuite(t)
	ctx := context.Background()
	s.cfg.JWT.PasswordAuth = true

	public := s.newClientWithToken("")
	if _, err := public.AuthPasswordLogin(ctx, &api.AuthPasswordLogin{UserName: "", Password: ""}); statusCode(err) != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty login, got %d err=%v", statusCode(err), err)
	}

	// existing user without password hash cannot log in
	s.ensureUserExists(9201)
	if _, err := public.AuthPasswordLogin(ctx, &api.AuthPasswordLogin{UserName: "user_9201", Password: "password123"}); statusCode(err) != http.StatusUnauthorized {
		t.Fatalf("expected 401 for user without password, got %d err=%v", statusCode(err), err)
	}

	// unknown user
	if _, err := public.AuthPasswordLogin(ctx, &api.AuthPasswordLogin{UserName: "nobody", Password: "password123"}); statusCode(err) != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unknown user, got %d err=%v", statusCode(err), err)
	}

	status, err := public.AuthPasswordStatus(ctx)
	if err != nil {
		t.Fatalf("AuthPasswordStatus failed: %v", err)
	}
	if !status.HasUsers || status.BootstrapRequired {
		t.Fatalf("expected hasUsers=true after seeding, got %+v", status)
	}

	// attempts are blocked once users exist
	if _, err := public.AuthCreateAttempt(ctx, &api.AuthAttemptCreate{
		AuthType: api.AuthAttemptCreateAuthTypeQr,
		UserName: api.NewOptString("admin"),
		Password: api.NewOptString("password123"),
	}); statusCode(err) != http.StatusConflict {
		t.Fatalf("expected 409 for attempt when users exist, got %d err=%v", statusCode(err), err)
	}

	// legacy login is rejected in password-auth mode
	_, err = public.AuthLogin(ctx, &api.AuthAttemptSession{
		Session:  "1BvXNhK1zA5P-FAKE-SESSION-9202",
		UserId:   9202,
		UserName: "user9202",
		Name:     "user9202",
	})
	if statusCode(err) != http.StatusConflict {
		t.Fatalf("expected 409 for legacy login in password-auth mode, got %d err=%v", statusCode(err), err)
	}
}

func TestAuthPasswordRoutes_BrowserPayloadShape(t *testing.T) {
	s := newSuite(t)
	ctx := context.Background()
	s.cfg.JWT.PasswordAuth = true
	s.ensureUserExists(9301)

	// raw HTTP shape check for the status endpoint
	resp, err := s.httpCli.Get(s.server.URL + "/auth/password/status")
	if err != nil {
		t.Fatalf("status request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if body["enabled"] != true || body["hasUsers"] != true || body["bootstrapRequired"] != false {
		t.Fatalf("unexpected status payload: %+v", body)
	}
	_ = ctx
}

// fullBootstrap mocks the Telegram QR flow and bootstraps the admin account.
func fullBootstrap(t *testing.T, s *suite) string {
	t.Helper()
	ctx := context.Background()

	s.tgMock.noAuthClientFn = func(ctx context.Context, _ tg.UpdateDispatcher, storage session.Storage) (services.TelegramClient, error) {
		mem := storage.(*session.StorageMemory)
		return &authFlowMockClient{
			qrLoginFn: func(ctx context.Context, _ qrlogin.LoggedIn, onToken func(context.Context, string) error) (*services.TelegramUser, error) {
				if err := onToken(ctx, "tg://login?token=bootstrap-qr-token"); err != nil {
					return nil, err
				}
				if err := storeMockSession(ctx, mem); err != nil {
					return nil, err
				}
				return &services.TelegramUser{ID: 9401, Username: "admin", FirstName: "Admin", LastName: "User"}, nil
			},
		}, nil
	}

	public := s.newClientWithToken("")
	attempt, err := public.AuthCreateAttempt(ctx, &api.AuthAttemptCreate{
		AuthType: api.AuthAttemptCreateAuthTypeQr,
		UserName: api.NewOptString("admin"),
		Password: api.NewOptString("password123"),
		Name:     api.NewOptString("Admin User"),
	})
	if err != nil {
		t.Fatalf("AuthCreateAttempt bootstrap failed: %v", err)
	}

	snapshot, err := waitForAttemptState(ctx, public, attempt.ID, api.AuthAttemptStateAuthenticated)
	if err != nil {
		t.Fatalf("waitForAttemptState authenticated: %v", err)
	}
	if required, ok := snapshot.BootstrapRequired.Get(); !ok || !required {
		t.Fatalf("expected bootstrapRequired=true in authenticated snapshot, got %+v", snapshot.BootstrapRequired)
	}

	res, err := public.AuthPasswordBootstrap(ctx, &api.AuthPasswordBootstrap{
		UserName:  "admin",
		Password:  "password123",
		Name:      api.NewOptString("Admin User"),
		AttemptId: attempt.ID,
	})
	if err != nil {
		t.Fatalf("AuthPasswordBootstrap failed: %v", err)
	}
	if res.SetCookie == "" {
		t.Fatalf("expected bootstrap set-cookie")
	}
	return attempt.ID
}

func TestAuthPasswordRoutes_FullBootstrapFlow(t *testing.T) {
	s := newSuite(t)
	ctx := context.Background()
	s.cfg.JWT.PasswordAuth = true

	attemptID := fullBootstrap(t, s)

	user, err := s.repos.Users.GetByUserName(ctx, "admin")
	if err != nil {
		t.Fatalf("admin user not created: %v", err)
	}
	if user.UserID != 9401 || user.PasswordHash == nil || *user.PasswordHash == "" {
		t.Fatalf("expected admin user with password hash, got %+v", user)
	}

	public := s.newClientWithToken("")
	status, err := public.AuthPasswordStatus(ctx)
	if err != nil {
		t.Fatalf("AuthPasswordStatus failed: %v", err)
	}
	if !status.HasUsers || status.BootstrapRequired {
		t.Fatalf("expected hasUsers=true after bootstrap, got %+v", status)
	}

	// second bootstrap is rejected
	if _, err := public.AuthPasswordBootstrap(ctx, &api.AuthPasswordBootstrap{
		UserName:  "admin2",
		Password:  "password123",
		AttemptId: attemptID,
	}); statusCode(err) != http.StatusConflict {
		t.Fatalf("expected 409 for second bootstrap, got %d err=%v", statusCode(err), err)
	}

	// login with username/password (case-insensitive username)
	loginRes, err := public.AuthPasswordLogin(ctx, &api.AuthPasswordLogin{UserName: "Admin", Password: "password123"})
	if err != nil {
		t.Fatalf("AuthPasswordLogin failed: %v", err)
	}
	token, err := tokenFromSetCookie(loginRes.SetCookie)
	if err != nil {
		t.Fatalf("tokenFromSetCookie failed: %v", err)
	}
	authed := s.newClientWithToken(token)

	sessionRes, err := authed.AuthSession(ctx)
	if err != nil {
		t.Fatalf("AuthSession after password login failed: %v", err)
	}
	headers, ok := sessionRes.(*api.SessionHeaders)
	if !ok {
		t.Fatalf("expected SessionHeaders, got %T", sessionRes)
	}
	if headers.Response.UserName != "admin" || headers.Response.UserId != 9401 {
		t.Fatalf("unexpected session response: %+v", headers.Response)
	}

	// wrong password is rejected
	if _, err := public.AuthPasswordLogin(ctx, &api.AuthPasswordLogin{UserName: "admin", Password: "wrong-password"}); statusCode(err) != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong password, got %d err=%v", statusCode(err), err)
	}

	// logout still works
	if _, err := authed.AuthLogout(ctx); err != nil {
		t.Fatalf("AuthLogout failed: %v", err)
	}
}

func TestAuthPasswordRoutes_AttemptFlow_QRSuccessBootstrapMode(t *testing.T) {
	s := newSuite(t)
	ctx := context.Background()
	s.cfg.JWT.PasswordAuth = true
	fullBootstrap(t, s)

	// after bootstrap, new attempts are refused
	public := s.newClientWithToken("")
	if _, err := public.AuthCreateAttempt(ctx, &api.AuthAttemptCreate{
		AuthType: api.AuthAttemptCreateAuthTypeQr,
		UserName: api.NewOptString("another"),
		Password: api.NewOptString("password123"),
	}); statusCode(err) != http.StatusConflict {
		t.Fatalf("expected 409 for attempt after bootstrap, got %d err=%v", statusCode(err), err)
	}
}
