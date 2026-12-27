package auth

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type Role string

const (
	Customer   Role = "customer"
	Restaurant Role = "restaurant"
	Rider      Role = "rider"
	Admin      Role = "admin"
)

var (
	ErrUnauthorized = errors.New("invalid credentials")
	ErrForbidden    = errors.New("forbidden")
	ErrNotFound     = errors.New("resource not found")
)

type Principal struct {
	ID        uuid.UUID
	Role      Role
	Version   int
	ExpiresAt time.Time
}

func (p Principal) valid() bool {
	return p.ID != uuid.Nil && p.Version > 0 && p.Version <= math.MaxInt32 &&
		(p.Role == Customer || p.Role == Restaurant || p.Role == Rider || p.Role == Admin)
}

type claims struct {
	jwt.RegisteredClaims
	Role    Role `json:"role"`
	Version int  `json:"token_version"`
}

type Tokens struct {
	key              []byte
	issuer, audience string
}

func NewTokens(secret, issuer, audience string) (*Tokens, error) {
	if len(strings.TrimSpace(secret)) < 32 {
		return nil, errors.New("JWT_SECRET requires at least 32 bytes")
	}
	if strings.TrimSpace(issuer) == "" || strings.TrimSpace(audience) == "" {
		return nil, errors.New("JWT_ISSUER and JWT_AUDIENCE are required")
	}
	return &Tokens{[]byte(secret), issuer, audience}, nil
}

// Issue is for trusted provisioning only. Never accept a role from an HTTP caller.
func (t *Tokens) Issue(p Principal) (string, error) {
	if !p.valid() {
		return "", ErrUnauthorized
	}
	now := time.Now().UTC()
	c := claims{RegisteredClaims: jwt.RegisteredClaims{
		Issuer: t.issuer, Audience: jwt.ClaimStrings{t.audience}, Subject: p.ID.String(),
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)), ID: uuid.NewString(),
	}, Role: p.Role, Version: p.Version}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(t.key)
}

func (t *Tokens) parse(raw string) (Principal, error) {
	var c claims
	token, err := jwt.ParseWithClaims(raw, &c, func(token *jwt.Token) (any, error) {
		if token.Method != jwt.SigningMethodHS256 || token.Header["typ"] != "JWT" {
			return nil, ErrUnauthorized
		}
		return t.key, nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithStrictDecoding(), jwt.WithIssuer(t.issuer),
		jwt.WithAudience(t.audience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || !token.Valid || c.IssuedAt == nil || len(c.Audience) != 1 || !c.ExpiresAt.After(c.IssuedAt.Time) {
		return Principal{}, ErrUnauthorized
	}
	id, err := uuid.Parse(c.Subject)
	p := Principal{ID: id, Role: c.Role, Version: c.Version, ExpiresAt: c.ExpiresAt.Time}
	if err != nil || id.String() != c.Subject || !p.valid() {
		return Principal{}, ErrUnauthorized
	}
	return p, nil
}

type Querier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (t *Tokens) Authenticate(ctx context.Context, db Querier, raw string) (Principal, error) {
	p, err := t.parse(raw)
	if err != nil {
		return Principal{}, err
	}
	var ok bool
	err = db.QueryRow(ctx, `SELECT EXISTS(SELECT FROM actors WHERE id=$1 AND role=$2 AND enabled AND token_version=$3)`, p.ID, p.Role, p.Version).Scan(&ok)
	if err != nil {
		return Principal{}, err
	}
	if !ok || !time.Now().Before(p.ExpiresAt) {
		return Principal{}, ErrUnauthorized
	}
	return p, nil
}

// AdminToken creates a dedicated operator identity or reissues only for an
// existing enabled admin. A missing or disabled identity is never upgraded.
func (t *Tokens) AdminToken(ctx context.Context, tx pgx.Tx, id uuid.UUID) (string, error) {
	p := Principal{Role: Admin}
	var row pgx.Row
	if id == uuid.Nil {
		row = tx.QueryRow(ctx, "INSERT INTO actors(role) VALUES ('admin') RETURNING id,token_version")
	} else {
		row = tx.QueryRow(ctx, "SELECT id,token_version FROM actors WHERE id=$1 AND role='admin' AND enabled FOR SHARE", id)
	}
	if err := row.Scan(&p.ID, &p.Version); err != nil {
		return "", err
	}
	return t.Issue(p)
}
