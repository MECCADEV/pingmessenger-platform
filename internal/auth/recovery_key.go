package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

const recoveryAlphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var recoveryKeyPattern = regexp.MustCompile(`^PINGCHAT-[0-9A-HJKMNP-TV-Z]{5}(-[0-9A-HJKMNP-TV-Z]{5}){3}-[0-9A-HJKMNP-TV-Z]{6}$`)
var ErrInvalidRecoveryKey = errors.New("invalid recovery key")

func NewAccountRecoveryKey() (string, error) {
	var bytes [26]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", err
	}
	var result strings.Builder
	result.WriteString("PINGCHAT")
	for i, b := range bytes {
		if i < 25 && i%5 == 0 {
			result.WriteByte('-')
		}
		result.WriteByte(recoveryAlphabet[b&31])
	}
	return result.String(), nil
}

func AccountRecoveryKeyHash(secret, value string) (string, error) {
	if secret == "" || !recoveryKeyPattern.MatchString(value) {
		return "", ErrInvalidRecoveryKey
	}
	return HashOTP(secret, "pingchat:account-recovery:v1:"+value), nil
}

// Recheck the session and password verifier under the same account lock used
// by reset, so a concurrent password change cannot issue a stale new key.
func (r *UserRepository) IssueAccountRecoveryKey(ctx context.Context, userID, sessionID, verifiedHash, keyHash string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var currentHash string
	err = tx.QueryRow(ctx, `SELECT u.password_hash FROM users u
        JOIN device_sessions s ON s.user_id=u.id
        WHERE u.id=$1 AND s.id=$2 AND s.revoked_at IS NULL AND s.expires_at>now()
        AND u.status='active' AND u.deleted_at IS NULL FOR UPDATE OF u,s`, userID, sessionID).Scan(&currentHash)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && currentHash != verifiedHash {
		return ErrInvalidRecoveryKey
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO account_recovery_keys(user_id,key_hash)
        VALUES($1,$2) ON CONFLICT(user_id) DO UPDATE SET key_hash=EXCLUDED.key_hash,issued_at=now()`, userID, keyHash)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// A recovery key is consumed only if password rotation and session revocation
// commit. Return the MyPing only for the account authenticated by that key.
func (r *UserRepository) ResetWithAccountRecoveryKey(ctx context.Context, keyHash, passwordHash string) (string, string, []string, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", "", nil, err
	}
	defer tx.Rollback(ctx)
	var userID, pingID string
	err = tx.QueryRow(ctx, `SELECT u.id::text,u.ping_id FROM users u
        JOIN account_recovery_keys k ON k.user_id=u.id
        WHERE k.key_hash=$1 AND u.status='active' AND u.deleted_at IS NULL
        FOR UPDATE OF u`, keyHash).Scan(&userID, &pingID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil, ErrInvalidRecoveryKey
	}
	if err != nil {
		return "", "", nil, err
	}
	result, err := tx.Exec(ctx, `DELETE FROM account_recovery_keys WHERE user_id=$1 AND key_hash=$2`, userID, keyHash)
	if err != nil {
		return "", "", nil, err
	}
	if result.RowsAffected() != 1 {
		return "", "", nil, ErrInvalidRecoveryKey
	}
	openID, platforms, err := resetAccountPassword(ctx, tx, userID, passwordHash)
	if err != nil {
		return "", "", nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return "", "", nil, err
	}
	return pingID, openID, platforms, nil
}
