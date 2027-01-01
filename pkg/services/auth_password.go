package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/tgdrive/teldrive/internal/api"
	"github.com/tgdrive/teldrive/internal/auth"
	jetmodel "github.com/tgdrive/teldrive/internal/database/jet/gen/model"
	"github.com/tgdrive/teldrive/internal/utils"
	"github.com/tgdrive/teldrive/pkg/constants"
	"github.com/tgdrive/teldrive/pkg/repositories"
	"github.com/tgdrive/teldrive/pkg/types"
	"golang.org/x/crypto/bcrypt"
)

const (
	passwordHashCost  = 12
	passwordMinLength = 8
	passwordMaxLength = 128
	userNameMinLength = 3
	userNameMaxLength = 64
)

var (
	userNamePattern = regexp.MustCompile(`^[a-zA-Z0-9_.@-]{3,64}$`)

	// precomputed bcrypt hash used to keep verification timing stable for unknown usernames
	dummyPasswordHash = func() []byte {
		h, err := bcrypt.GenerateFromPassword([]byte("teldrive-dummy-password"), bcrypt.DefaultCost)
		if err != nil {
			return nil
		}
		return h
	}()
)

func validateBootstrapCredentials(userName, password string) error {
	if !userNamePattern.MatchString(userName) {
		return errors.New("userName must be 3-64 chars of letters, digits, dots, dashes, underscores or @")
	}
	if len(password) < passwordMinLength || len(password) > passwordMaxLength {
		return fmt.Errorf("password must be %d-%d characters long", passwordMinLength, passwordMaxLength)
	}
	return nil
}

func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), passwordHashCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(hash), nil
}

func verifyPassword(hash, password string) bool {
	if hash == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func (a *apiService) passwordAuthEnabled() bool {
	return a.cnf != nil && a.cnf.JWT.PasswordAuth
}

func (a *apiService) userCount(ctx context.Context) (int64, error) {
	return a.repo.Users.Count(ctx)
}

func (a *apiService) newJWTClaims(userID int64, name, userName string, isPremium bool, sessionID uuid.UUID) *types.JWTClaims {
	now := time.Now().UTC()
	return &types.JWTClaims{
		Name:      name,
		UserName:  userName,
		IsPremium: isPremium,
		SessionID: sessionID,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   strconv.FormatInt(userID, 10),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(a.cnf.JWT.SessionTime)),
		},
	}
}

// createUserSession persists a new session row and returns the signed access token and refresh token.
func (a *apiService) createUserSession(ctx context.Context, userID int64, name, userName string, isPremium bool, tgSession string, sessionDate *int32) (string, string, error) {
	refreshToken, err := generateToken(32)
	if err != nil {
		return "", "", err
	}
	refreshTokenHash := hashToken(refreshToken)
	sessionID := uuid.New()

	claims := a.newJWTClaims(userID, name, userName, isPremium, sessionID)
	jwtToken, err := auth.Encode(a.cnf.JWT.Secret, claims)
	if err != nil {
		return "", "", err
	}

	now := time.Now().UTC()
	sessionRow := &jetmodel.Sessions{
		ID:               sessionID,
		UserID:           userID,
		TgSession:        tgSession,
		RefreshTokenHash: &refreshTokenHash,
		SessionDate:      sessionDate,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := a.repo.Sessions.Create(ctx, sessionRow); err != nil {
		return "", "", err
	}

	return jwtToken, refreshToken, nil
}

// ensureRootFolder creates the user's root folder if it does not exist yet.
func (a *apiService) ensureRootFolder(ctx context.Context, userID int64) error {
	if _, err := a.repo.Files.GetActiveByNameAndParent(ctx, userID, "root", nil); err != nil {
		if !errors.Is(err, repositories.ErrNotFound) {
			return err
		}
		now := time.Now().UTC()
		root := &jetmodel.Files{
			ID:        uuid.New(),
			Name:      "root",
			Type:      "folder",
			MimeType:  "drive/folder",
			UserID:    userID,
			Status:    utils.Ptr(constants.FileStatusActive.String()),
			Encrypted: false,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := a.repo.Files.Create(ctx, root); err != nil {
			return err
		}
	}
	return nil
}

// displayName resolves the display name for a user, preferring the explicit name over the username.
func displayName(name *string, userName string) string {
	if name != nil && *name != "" {
		return *name
	}
	return userName
}

func (a *apiService) AuthPasswordStatus(ctx context.Context) (*api.AuthPasswordStatus, error) {
	if !a.passwordAuthEnabled() {
		return nil, &apiError{code: http.StatusNotFound, err: errors.New("password auth disabled")}
	}
	count, err := a.userCount(ctx)
	if err != nil {
		return nil, &apiError{err: err}
	}
	return &api.AuthPasswordStatus{
		Enabled:           true,
		HasUsers:          count > 0,
		BootstrapRequired: count == 0,
	}, nil
}

func (a *apiService) AuthPasswordLogin(ctx context.Context, req *api.AuthPasswordLogin) (*api.AuthPasswordLoginNoContent, error) {
	if !a.passwordAuthEnabled() {
		return nil, &apiError{code: http.StatusNotFound, err: errors.New("password auth disabled")}
	}
	if req == nil || req.UserName == "" || req.Password == "" {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("userName and password are required")}
	}

	invalid := &apiError{code: http.StatusUnauthorized, err: errors.New("invalid credentials")}

	user, err := a.repo.Users.GetByUserName(ctx, req.UserName)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			// keep timing close to the real verification path
			_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(req.Password))
			return nil, invalid
		}
		return nil, &apiError{err: err}
	}

	hash := ""
	if user.PasswordHash != nil {
		hash = *user.PasswordHash
	}
	if hash == "" || !verifyPassword(hash, req.Password) {
		return nil, invalid
	}

	sessions, err := a.repo.Sessions.GetByUserID(ctx, user.UserID)
	if err != nil {
		return nil, &apiError{err: err}
	}
	var tgSession string
	for _, s := range sessions {
		if s.TgSession != "" {
			tgSession = s.TgSession
			break
		}
	}
	if tgSession == "" {
		return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("no telegram session available")}
	}

	jwtToken, refreshToken, err := a.createUserSession(
		ctx,
		user.UserID,
		displayName(user.Name, user.UserName),
		user.UserName,
		user.IsPremium,
		tgSession,
		nil,
	)
	if err != nil {
		return nil, &apiError{err: err}
	}

	if err := a.ensureRootFolder(ctx, user.UserID); err != nil {
		return nil, &apiError{err: err}
	}
	if err := a.ensureDefaultPeriodicJobs(ctx, user.UserID); err != nil {
		return nil, err
	}

	setRefreshCookie(ctx, refreshToken)
	return &api.AuthPasswordLoginNoContent{
		SetCookie: setCookie(ctx, authCookieName, jwtToken, int(a.cnf.JWT.SessionTime.Seconds())),
	}, nil
}

func (a *apiService) AuthPasswordBootstrap(ctx context.Context, req *api.AuthPasswordBootstrap) (*api.AuthPasswordBootstrapNoContent, error) {
	if !a.passwordAuthEnabled() {
		return nil, &apiError{code: http.StatusNotFound, err: errors.New("password auth disabled")}
	}
	if req == nil {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("invalid bootstrap request")}
	}
	if err := validateBootstrapCredentials(req.UserName, req.Password); err != nil {
		return nil, &apiError{code: http.StatusBadRequest, err: err}
	}

	attempt, err := a.getAuthAttempt(req.AttemptId)
	if err != nil {
		return nil, err
	}
	attempt.mu.RLock()
	state := attempt.state
	session := attempt.session
	consumed := attempt.consumed
	hasBootstrap := attempt.bootstrap
	attempt.mu.RUnlock()
	if state != api.AuthAttemptStateAuthenticated || session == nil {
		return nil, &apiError{code: http.StatusConflict, err: errors.New("telegram auth attempt is not authenticated")}
	}
	if consumed {
		return nil, &apiError{code: http.StatusConflict, err: errors.New("auth attempt already consumed")}
	}
	if !hasBootstrap {
		return nil, &apiError{code: http.StatusConflict, err: errors.New("auth attempt was not created for bootstrap")}
	}

	if !checkUserIsAllowed(a.cnf.JWT.AllowedUsers, session.UserName) {
		return nil, &apiError{code: http.StatusForbidden, err: errors.New("user not allowed")}
	}

	passwordHash, err := hashPassword(req.Password)
	if err != nil {
		return nil, &apiError{err: err}
	}

	name := session.Name
	if n, ok := req.Name.Get(); ok && n != "" {
		name = n
	}

	now := time.Now().UTC()
	var jwtToken, refreshToken string
	var userID int64

	err = a.repo.WithTx(ctx, func(txCtx context.Context) error {
		count, err := a.userCount(txCtx)
		if err != nil {
			return err
		}
		if count > 0 {
			return &apiError{code: http.StatusConflict, err: errors.New("bootstrap already completed")}
		}

		userID = session.UserId
		user := &jetmodel.Users{
			UserID:            userID,
			Name:              utils.Ptr(name),
			UserName:          req.UserName,
			IsPremium:         session.IsPremium,
			PasswordHash:      utils.Ptr(passwordHash),
			PasswordChangedAt: &now,
			CreatedAt:         now,
			UpdatedAt:         now,
		}
		if err := a.repo.Users.Create(txCtx, user); err != nil {
			if errors.Is(err, repositories.ErrConflict) {
				return &apiError{code: http.StatusConflict, err: errors.New("username already taken")}
			}
			return err
		}

		if err := a.ensureRootFolder(txCtx, userID); err != nil {
			return err
		}

		jwtToken, refreshToken, err = a.createUserSession(txCtx, userID, name, req.UserName, session.IsPremium, session.Session, nil)
		return err
	})
	if err != nil {
		return nil, err
	}

	attempt.mu.Lock()
	attempt.consumed = true
	attempt.mu.Unlock()

	if err := a.ensureDefaultPeriodicJobs(ctx, userID); err != nil {
		return nil, err
	}

	setRefreshCookie(ctx, refreshToken)
	return &api.AuthPasswordBootstrapNoContent{
		SetCookie: setCookie(ctx, authCookieName, jwtToken, int(a.cnf.JWT.SessionTime.Seconds())),
	}, nil
}
