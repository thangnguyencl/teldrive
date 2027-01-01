package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/gotd/td/session"
	"github.com/tgdrive/teldrive/internal/api"
	"github.com/tgdrive/teldrive/internal/auth"
	"github.com/tgdrive/teldrive/pkg/repositories"
	"github.com/tgdrive/teldrive/pkg/types"
)

// Telegram re-auth lets an already signed-in user (password auth) link a fresh
// Telegram session after restoring data on a new server or when the previous
// Telegram session is dead. These endpoints reuse the auth attempt machinery
// but are bound to the current user's web session and only update the
// tg_session column for that user (password_hash and all other tables stay
// untouched).

func (a *apiService) currentReauthUserID(ctx context.Context) (int64, error) {
	claims := auth.JWTUser(ctx)
	if claims == nil {
		return 0, &apiError{code: http.StatusUnauthorized, err: errors.New("not authenticated")}
	}
	userID, err := strconv.ParseInt(claims.Subject, 10, 64)
	if err != nil || userID == 0 {
		return 0, &apiError{code: http.StatusUnauthorized, err: errors.New("invalid user")}
	}
	return userID, nil
}

// getOwnedAttempt returns an auth attempt only if it belongs to the signed-in
// user's re-auth flow.
func (a *apiService) getOwnedAttempt(ctx context.Context, id string) (*authAttempt, error) {
	userID, err := a.currentReauthUserID(ctx)
	if err != nil {
		return nil, err
	}
	attempt, ok := a.authAttempts.get(id)
	if !ok {
		return nil, &apiError{err: errors.New("auth attempt not found"), code: http.StatusNotFound}
	}
	attempt.mu.RLock()
	owner := attempt.ownerUserID
	reauth := attempt.reauth
	attempt.mu.RUnlock()
	if !reauth || owner != userID {
		return nil, &apiError{err: errors.New("auth attempt not found"), code: http.StatusNotFound}
	}
	return attempt, nil
}

func (a *apiService) AuthTelegramCreateAttempt(ctx context.Context, req *api.AuthAttemptCreate) (*api.AuthAttempt, error) {
	userID, err := a.currentReauthUserID(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := a.repo.Users.GetByID(ctx, userID); err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			return nil, &apiError{code: http.StatusUnauthorized, err: errors.New("user not found")}
		}
		return nil, &apiError{err: err}
	}
	if req == nil {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("invalid request")}
	}
	authType := req.AuthType
	if authType != api.AuthAttemptCreateAuthTypePhone && authType != api.AuthAttemptCreateAuthTypeQr {
		return nil, &apiError{code: http.StatusBadRequest, err: errors.New("unsupported auth type")}
	}

	attemptID := uuid.NewString()
	attemptCtx, cancel := context.WithTimeout(context.Background(), authAttemptTTL)
	dispatcher, loggedIn := a.telegram.NewQRLogin()
	storage := &session.StorageMemory{}
	tgClient, err := a.telegram.NoAuthClient(attemptCtx, dispatcher, storage)
	if err != nil {
		cancel()
		return nil, &apiError{err: err}
	}
	attempt := newAuthAttempt(attemptID, api.AuthAttemptAuthType(authType), cancel, tgClient, loggedIn, storage)
	attempt.ownerUserID = userID
	attempt.reauth = true
	a.authAttempts.set(attempt)
	go a.runAuthAttempt(attemptCtx, attempt)

	if authType == api.AuthAttemptCreateAuthTypeQr {
		if err := attempt.enqueue(authAttemptCommand{run: func(runCtx context.Context) error {
			return a.executeQRLogin(runCtx, attempt)
		}}); err != nil {
			a.authAttempts.delete(attemptID)
			return nil, &apiError{err: err, code: http.StatusConflict}
		}
	} else if phoneNo, ok := req.PhoneNo.Get(); ok && phoneNo != "" {
		if err := attempt.enqueue(authAttemptCommand{run: func(runCtx context.Context) error {
			hash, err := attempt.tgClient.SendCode(runCtx, phoneNo)
			if errors.Is(err, context.Canceled) {
				return nil
			}
			if err != nil {
				attempt.publish(authAttemptEvent{Type: "error", Message: err.Error()})
				return nil
			}
			attempt.publish(authAttemptEvent{Type: "phone_code", PhoneCodeHash: hash})
			return nil
		}}); err != nil {
			a.authAttempts.delete(attemptID)
			return nil, &apiError{err: err, code: http.StatusConflict}
		}
	}
	return attempt.snapshot(), nil
}

func (a *apiService) AuthTelegramGetAttempt(ctx context.Context, params api.AuthTelegramGetAttemptParams) (*api.AuthAttempt, error) {
	attempt, err := a.getOwnedAttempt(ctx, params.ID)
	if err != nil {
		return nil, err
	}
	return attempt.snapshot(), nil
}

func (a *apiService) AuthTelegramDeleteAttempt(ctx context.Context, params api.AuthTelegramDeleteAttemptParams) error {
	if _, err := a.getOwnedAttempt(ctx, params.ID); err != nil {
		return err
	}
	a.authAttempts.delete(params.ID)
	return nil
}

func (a *apiService) AuthTelegramSendCode(ctx context.Context, req *api.AuthAttemptSendCode, params api.AuthTelegramSendCodeParams) error {
	attempt, err := a.getOwnedAttempt(ctx, params.ID)
	if err != nil {
		return err
	}
	if err := attempt.enqueue(authAttemptCommand{run: func(runCtx context.Context) error {
		hash, err := attempt.tgClient.SendCode(runCtx, req.PhoneNo)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		if err != nil {
			attempt.publish(authAttemptEvent{Type: "error", Message: err.Error()})
			return nil
		}
		attempt.publish(authAttemptEvent{Type: "phone_code", PhoneCodeHash: hash})
		return nil
	}}); err != nil {
		return &apiError{err: err, code: http.StatusConflict}
	}
	return nil
}

func (a *apiService) AuthTelegramSignIn(ctx context.Context, req *api.AuthAttemptSignIn, params api.AuthTelegramSignInParams) error {
	attempt, err := a.getOwnedAttempt(ctx, params.ID)
	if err != nil {
		return err
	}
	if err := attempt.enqueue(authAttemptCommand{run: func(runCtx context.Context) error {
		user, err := attempt.tgClient.SignIn(runCtx, req.PhoneNo, req.PhoneCode, req.PhoneCodeHash)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		if a.telegram.IsPasswordAuthNeeded(err) {
			attempt.publish(authAttemptEvent{Type: "password_required", Message: "2FA required"})
			return nil
		}
		if err != nil && strings.Contains(err.Error(), "PHONE_CODE_INVALID") {
			attempt.publish(authAttemptEvent{Type: "error", Message: "PHONE_CODE_INVALID"})
			return nil
		}
		if err != nil {
			attempt.publish(authAttemptEvent{Type: "error", Message: err.Error()})
			return nil
		}
		return a.completeReauthAttempt(runCtx, attempt, user)
	}}); err != nil {
		return &apiError{err: err, code: http.StatusConflict}
	}
	return nil
}

func (a *apiService) AuthTelegramPassword(ctx context.Context, req *api.AuthAttemptPassword, params api.AuthTelegramPasswordParams) error {
	attempt, err := a.getOwnedAttempt(ctx, params.ID)
	if err != nil {
		return err
	}
	if err := attempt.enqueue(authAttemptCommand{run: func(runCtx context.Context) error {
		user, err := attempt.tgClient.Password(runCtx, req.Password)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		if err != nil {
			attempt.publish(authAttemptEvent{Type: "error", Message: err.Error()})
			return nil
		}
		return a.completeReauthAttempt(runCtx, attempt, user)
	}}); err != nil {
		return &apiError{err: err, code: http.StatusConflict}
	}
	return nil
}

// completeReauthAttempt verifies the authenticated Telegram account belongs to
// the signed-in user and stores the new Telegram session for that user.
func (a *apiService) completeReauthAttempt(ctx context.Context, attempt *authAttempt, user *TelegramUser) error {
	if user == nil {
		attempt.publish(authAttemptEvent{Type: "error", Message: "telegram auth returned no user"})
		return nil
	}
	// The Telegram account must be the one bound to the signed-in Teldrive user
	// (or at least one present in the users table / allowed-users), so a
	// wrong Telegram account cannot silently replace the session of another
	// user.
	owner, err := a.repo.Users.GetByID(ctx, attempt.ownerUserID)
	if err != nil {
		if errors.Is(err, repositories.ErrNotFound) {
			attempt.publish(authAttemptEvent{Type: "error", Message: "user not found"})
			return nil
		}
		attempt.publish(authAttemptEvent{Type: "error", Message: err.Error()})
		return nil
	}
	if owner.UserID != user.ID {
		attempt.publish(authAttemptEvent{Type: "error", Message: "telegram account does not match the signed-in user"})
		_ = a.telegram.LogOut(ctx, attempt.tgClient)
		return nil
	}
	if !checkUserIsAllowed(a.cnf.JWT.AllowedUsers, user.Username) {
		attempt.publish(authAttemptEvent{Type: "error", Message: "user not allowed"})
		_ = a.telegram.LogOut(ctx, attempt.tgClient)
		return nil
	}
	res, err := attempt.sessionStorage.LoadSession(ctx)
	if err != nil {
		attempt.publish(authAttemptEvent{Type: "error", Message: err.Error()})
		return nil
	}
	sessionData := &types.SessionData{}
	if err := json.Unmarshal(res, sessionData); err != nil {
		attempt.publish(authAttemptEvent{Type: "error", Message: err.Error()})
		return nil
	}
	// resolve dateCreated for the new session using ListAuthorizations, best-effort.
	var dateCreated int32
	if client, err := a.telegram.AuthClient(ctx, prepareSession(user, sessionData).Session, 2); err == nil {
		if auths, err := a.telegram.ListAuthorizations(ctx, client); err == nil {
			for _, au := range auths {
				if au.Current {
					dateCreated = au.DateCreated
					break
				}
			}
		}
	}
	attempt.mu.Lock()
	attempt.sessionDate = dateCreated
	attempt.mu.Unlock()
	// completeAuthAttempt loads the session storage again, publishes "success"
	// and, because attempt.reauth is set, applies the new tg_session to the
	// owner's session rows via applyReauthSession.
	return a.completeAuthAttempt(ctx, attempt, user)
}
