package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/go-jet/jet/v2/postgres"
	"github.com/go-jet/jet/v2/qrm"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgdrive/teldrive/internal/database/jet/gen/model"
	"github.com/tgdrive/teldrive/internal/database/jet/gen/table"
)

type JetSessionRepository struct {
	db jetDB
}

func NewJetSessionRepository(pool *pgxpool.Pool) *JetSessionRepository {
	return &JetSessionRepository{db: newJetDB(pool)}
}

func (r *JetSessionRepository) Create(ctx context.Context, session *model.Sessions) error {
	if session.CreatedAt.IsZero() {
		session.CreatedAt = time.Now().UTC()
	}
	if session.UpdatedAt.IsZero() {
		session.UpdatedAt = time.Now().UTC()
	}
	if session.ID == uuid.Nil {
		session.ID = uuid.New()
	}

	stmt := table.Sessions.INSERT(table.Sessions.AllColumns).MODEL(*session)
	err := r.db.exec(ctx, stmt)

	return err
}

func (r *JetSessionRepository) GetByID(ctx context.Context, id uuid.UUID) (*model.Sessions, error) {
	stmt := table.Sessions.SELECT(table.Sessions.AllColumns).FROM(table.Sessions).WHERE(
		table.Sessions.ID.EQ(postgres.UUID(id)).AND(table.Sessions.RevokedAt.IS_NULL()),
	)

	var out model.Sessions
	if err := r.db.query(ctx, stmt, &out); err != nil {
		if errors.Is(err, qrm.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, err
	}

	return &out, nil
}

func (r *JetSessionRepository) GetByRefreshTokenHash(ctx context.Context, refreshTokenHash string) (*model.Sessions, error) {
	stmt := table.Sessions.SELECT(table.Sessions.AllColumns).FROM(table.Sessions).WHERE(
		table.Sessions.RefreshTokenHash.EQ(postgres.String(refreshTokenHash)).AND(table.Sessions.RevokedAt.IS_NULL()),
	)

	var out model.Sessions
	if err := r.db.query(ctx, stmt, &out); err != nil {
		if errors.Is(err, qrm.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, err
	}

	return &out, nil
}

func (r *JetSessionRepository) GetByUserID(ctx context.Context, userID int64) ([]model.Sessions, error) {
	stmt := table.Sessions.
		SELECT(table.Sessions.AllColumns).
		FROM(table.Sessions).
		WHERE(table.Sessions.UserID.EQ(postgres.Int64(userID)).AND(table.Sessions.RevokedAt.IS_NULL())).
		ORDER_BY(table.Sessions.CreatedAt.DESC())

	var out []model.Sessions
	if err := r.db.query(ctx, stmt, &out); err != nil {
		return nil, err
	}

	return out, nil
}

func (r *JetSessionRepository) UpdateRefreshTokenHash(ctx context.Context, id uuid.UUID, refreshTokenHash string) error {
	now := time.Now().UTC()
	stmt := table.Sessions.UPDATE(table.Sessions.RefreshTokenHash, table.Sessions.UpdatedAt).
		SET(postgres.String(refreshTokenHash), postgres.TimestampT(now)).
		WHERE(table.Sessions.ID.EQ(postgres.UUID(id)).AND(table.Sessions.RevokedAt.IS_NULL()))
	err := r.db.exec(ctx, stmt)

	return err
}

func (r *JetSessionRepository) Revoke(ctx context.Context, id uuid.UUID) error {
	now := time.Now().UTC()
	stmt := table.Sessions.UPDATE(table.Sessions.RevokedAt, table.Sessions.UpdatedAt, table.Sessions.RefreshTokenHash).
		SET(postgres.TimestampT(now), postgres.TimestampT(now), postgres.NULL).
		WHERE(table.Sessions.ID.EQ(postgres.UUID(id)).AND(table.Sessions.RevokedAt.IS_NULL()))
	err := r.db.exec(ctx, stmt)

	return err
}

func (r *JetSessionRepository) DeleteByUserID(ctx context.Context, userID int64) error {
	now := time.Now().UTC()
	stmt := table.Sessions.UPDATE(table.Sessions.RevokedAt, table.Sessions.UpdatedAt, table.Sessions.RefreshTokenHash).
		SET(postgres.TimestampT(now), postgres.TimestampT(now), postgres.NULL).
		WHERE(table.Sessions.UserID.EQ(postgres.Int64(userID)).AND(table.Sessions.RevokedAt.IS_NULL()))
	err := r.db.exec(ctx, stmt)

	return err
}

// UpdateTgSessionForUser replaces the Telegram session string on every active
// session row of the user. Used by the in-app Telegram re-auth flow so that
// password login and file streaming continue to work with the fresh session.
func (r *JetSessionRepository) UpdateTgSessionForUser(ctx context.Context, userID int64, tgSession string, sessionDate *int32) error {
	now := time.Now().UTC()
	stmt := table.Sessions.UPDATE(table.Sessions.TgSession, table.Sessions.SessionDate, table.Sessions.UpdatedAt)
	if sessionDate != nil {
		stmt = stmt.SET(postgres.String(tgSession), postgres.Int32(*sessionDate), postgres.TimestampT(now))
	} else {
		stmt = stmt.SET(postgres.String(tgSession), postgres.NULL, postgres.TimestampT(now))
	}
	stmt = stmt.WHERE(table.Sessions.UserID.EQ(postgres.Int64(userID)).AND(table.Sessions.RevokedAt.IS_NULL()))
	return r.db.exec(ctx, stmt)
}

// UpdateTgSessionForUserTx is the transactional variant of UpdateTgSessionForUser.
func (r *JetSessionRepository) UpdateTgSessionForUserTx(ctx context.Context, userID int64, tgSession string, sessionDate *int32) error {
	return r.UpdateTgSessionForUser(ctx, userID, tgSession, sessionDate)
}
