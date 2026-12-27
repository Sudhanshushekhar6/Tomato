package payments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Sudhanshushekhar6/Tomato/internal/orders"
	"github.com/Sudhanshushekhar6/Tomato/internal/platform"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrSignature = errors.New("invalid signature")
	ErrInvalid   = errors.New("invalid payment")
	ErrAmount    = errors.New("amount mismatch")
	ErrReplay    = errors.New("duplicate payment")
)

func verify(secret []byte, headers []string, raw []byte, now time.Time) (time.Time, error) {
	if len(headers) != 1 || len(secret) == 0 {
		return time.Time{}, ErrSignature
	}
	prefix, digest, ok := strings.Cut(headers[0], ",v1=")
	stamp, hasStamp := strings.CutPrefix(prefix, "t=")
	if !ok || !hasStamp || len(digest) != 64 || len(stamp) == 0 || len(stamp) > 19 || strings.Trim(stamp, "0123456789") != "" {
		return time.Time{}, ErrSignature
	}
	sec, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || sec < now.Unix()-300 || sec > now.Unix()+300 {
		return time.Time{}, ErrSignature
	}
	provided, err := hex.DecodeString(digest)
	if err != nil {
		return time.Time{}, ErrSignature
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(stamp + "."))
	mac.Write(raw)
	if !hmac.Equal(provided, mac.Sum(nil)) {
		return time.Time{}, ErrSignature
	}
	return time.Unix(sec, 0).UTC(), nil
}

type Service struct {
	DB     *pgxpool.Pool
	Secret []byte
}

func (s Service) Receive(ctx context.Context, headers []string, raw []byte) error {
	signed, err := verify(s.Secret, headers, raw, time.Now())
	if err != nil {
		return err
	}
	var event struct {
		ID   string `json:"id"`
		Type string `json:"type"`
		Data struct {
			Order  string `json:"order_id"`
			Amount int64  `json:"amount"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &event, json.RejectUnknownMembers(true)) != nil || event.Type != "payment.succeeded" ||
		strings.TrimSpace(event.ID) == "" || strings.ContainsRune(event.ID, 0) || utf8.RuneCountInString(event.ID) > 256 || event.Data.Amount <= 0 {
		return ErrInvalid
	}
	id, err := uuid.Parse(event.Data.Order)
	if err != nil || len(event.Data.Order) != 36 || id == uuid.Nil {
		return ErrInvalid
	}
	digest := sha256.Sum256(raw)
	return platform.InTx(ctx, s.DB, func(tx pgx.Tx) error {
		o, err := orders.Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if event.Data.Amount != o.Total {
			return ErrAmount
		}
		tag, err := tx.Exec(ctx, `INSERT INTO payments(event_id,order_id,amount,signed_at,raw_digest,review_required,received_at)
  VALUES($1,$2,$3,$4,$5,$6,clock_timestamp()) ON CONFLICT DO NOTHING`, event.ID, id, o.Total, signed, digest[:], o.Status == "CANCELLED")
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrReplay
		}
		var version int64
		if err := tx.QueryRow(ctx, "UPDATE orders SET version=version+1 WHERE id=$1 RETURNING version", id).Scan(&version); err != nil {
			return err
		}
		return orders.AppendEvent(ctx, tx, o, version, "PAID", nil)
	})
}
