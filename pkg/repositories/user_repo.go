package repositories

import (
	"context"
	"errors"
	"time"

	"github.com/go-jet/jet/v2/postgres"
	"github.com/go-jet/jet/v2/qrm"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/tgdrive/teldrive/internal/database/jet/gen/model"
	"github.com/tgdrive/teldrive/internal/database/jet/gen/table"
)

type JetUserRepository struct {
	db jetDB
}

func NewJetUserRepository(pool *pgxpool.Pool) *JetUserRepository {
	return &JetUserRepository{db: newJetDB(pool)}
}

func (r *JetUserRepository) Create(ctx context.Context, user *model.Users) error {
	now := time.Now().UTC()
	if user.CreatedAt.IsZero() {
		user.CreatedAt = now
	}
	if user.UpdatedAt.IsZero() {
		user.UpdatedAt = now
	}

	stmt := table.Users.
		INSERT(table.Users.AllColumns).
		MODEL(*user).
		ON_CONFLICT(table.Users.UserID).
		DO_NOTHING()

	err := r.db.exec(ctx, stmt)

	return err
}

func (r *JetUserRepository) GetByID(ctx context.Context, userID int64) (*model.Users, error) {

	stmt := table.Users.SELECT(table.Users.AllColumns).FROM(table.Users).WHERE(table.Users.UserID.EQ(postgres.Int64(userID)))

	var out model.Users
	if err := r.db.query(ctx, stmt, &out); err != nil {
		if errors.Is(err, qrm.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, err
	}

	return &out, nil
}

func (r *JetUserRepository) Update(ctx context.Context, userID int64, update UserUpdate) error {
	updates := make([]postgres.ColumnAssigment, 0, 4)

	if update.Name != nil {
		updates = append(updates, table.Users.Name.SET(postgres.String(*update.Name)))
	}
	if update.UserName != nil {
		updates = append(updates, table.Users.UserName.SET(postgres.String(*update.UserName)))
	}
	if update.IsPremium != nil {
		updates = append(updates, table.Users.IsPremium.SET(postgres.Bool(*update.IsPremium)))
	}
	if update.PasswordHash != nil {
		updates = append(updates, table.Users.PasswordHash.SET(postgres.String(*update.PasswordHash)))
	}
	if update.PasswordChangedAt != nil {
		updates = append(updates, table.Users.PasswordChangedAt.SET(postgres.TimestampzT(*update.PasswordChangedAt)))
	}

	updates = append(updates, table.Users.UpdatedAt.SET(postgres.TimestampzT(time.Now().UTC())))

	stmt := table.Users.UPDATE().WHERE(table.Users.UserID.EQ(postgres.Int64(userID)))
	stmt = stmt.SET(updates[0], assignmentArgs(updates[1:])...)

	err := r.db.exec(ctx, stmt)

	return err
}

func (r *JetUserRepository) UpdatePassword(ctx context.Context, userID int64, passwordHash string) error {
	now := time.Now().UTC()
	stmt := table.Users.
		UPDATE(table.Users.PasswordHash, table.Users.PasswordChangedAt, table.Users.UpdatedAt).
		SET(postgres.String(passwordHash), postgres.TimestampzT(now), postgres.TimestampzT(now)).
		WHERE(table.Users.UserID.EQ(postgres.Int64(userID)))

	tag, err := r.db.execTag(ctx, stmt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}

	return nil
}

func (r *JetUserRepository) GetByUserName(ctx context.Context, userName string) (*model.Users, error) {
	stmt := table.Users.SELECT(table.Users.AllColumns).FROM(table.Users).
		WHERE(postgres.LOWER(table.Users.UserName).EQ(postgres.LOWER(postgres.String(userName)))).
		ORDER_BY(table.Users.UserID.ASC()).
		LIMIT(1)

	var out model.Users
	if err := r.db.query(ctx, stmt, &out); err != nil {
		if errors.Is(err, qrm.ErrNoRows) {
			return nil, ErrNotFound
		}

		return nil, err
	}

	return &out, nil
}

func (r *JetUserRepository) Count(ctx context.Context) (int64, error) {
	stmt := postgres.SELECT(postgres.COUNT(table.Users.UserID)).FROM(table.Users)

	var row struct {
		Count int64
	}
	if err := r.db.query(ctx, stmt, &row); err != nil {
		return 0, err
	}

	return row.Count, nil
}

func (r *JetUserRepository) Exists(ctx context.Context, userID int64) (bool, error) {
	stmt := postgres.SELECT(postgres.COUNT(table.Users.UserID)).FROM(table.Users).WHERE(table.Users.UserID.EQ(postgres.Int64(userID)))

	var row struct {
		Count int64
	}
	if err := r.db.query(ctx, stmt, &row); err != nil {
		return false, err
	}

	return row.Count > 0, nil
}

func (r *JetUserRepository) All(ctx context.Context) ([]model.Users, error) {
	stmt := table.Users.SELECT(table.Users.AllColumns).FROM(table.Users).ORDER_BY(table.Users.UserID.ASC())

	var out []model.Users
	if err := r.db.query(ctx, stmt, &out); err != nil {
		return nil, err
	}

	return out, nil
}
