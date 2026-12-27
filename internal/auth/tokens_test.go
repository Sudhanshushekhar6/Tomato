package auth

import (
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func TestAUTH1Tokens(t *testing.T) {
	key := rand.Text() + rand.Text()
	for _, args := range [][3]string{{"short", "iss", "aud"}, {key, "", "aud"}, {key, "iss", " "}} {
		if _, err := NewTokens(args[0], args[1], args[2]); err == nil {
			t.Fatal("accepted invalid token config")
		}
	}
	issuer, err := NewTokens(key, "iss", "aud")
	if err != nil {
		t.Fatal(err)
	}
	roles := []Role{Customer, Restaurant, Rider, Admin}
	for _, role := range roles {
		p := Principal{ID: uuid.New(), Role: role, Version: 1}
		raw, err := issuer.Issue(p)
		if err != nil {
			t.Fatal(err)
		}
		got, err := issuer.parse(raw)
		if err != nil || got.ID != p.ID || got.Role != role || got.Version != 1 || time.Until(got.ExpiresAt) < 59*time.Minute {
			t.Fatal("round trip")
		}
		for _, want := range roles {
			if (got.Require(want) == nil) != (want == role) {
				t.Fatal("role mismatch")
			}
		}
	}
	if _, err := issuer.Issue(Principal{ID: uuid.New(), Role: "other", Version: 1}); err == nil {
		t.Fatal("invalid role")
	}
	now := time.Now()
	for _, name := range strings.Fields("expired forged algorithm type missingTyp role sub version iss aud noexp noiat future nbf malformed") {
		t.Run(name, func(t *testing.T) {
			c := jwt.MapClaims{"iss": "iss", "aud": "aud", "role": "customer", "sub": uuid.NewString(), "token_version": 1, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
			signing := []byte(key)
			method := jwt.SigningMethodHS256
			switch name {
			case "expired":
				c["iat"] = now.Add(-2 * time.Hour).Unix()
				c["exp"] = now.Add(-time.Hour).Unix()
			case "forged":
				signing = []byte(rand.Text() + rand.Text())
			case "algorithm":
				method = jwt.SigningMethodHS384
			case "noexp":
				delete(c, "exp")
			case "noiat":
				delete(c, "iat")
			case "future":
				c["iat"] = now.Add(time.Minute).Unix()
			case "nbf":
				c["nbf"] = now.Add(time.Minute).Unix()
			case "version":
				delete(c, "token_version")
			case "role", "iss", "aud", "sub":
				c[name] = "invalid"
			}
			tok := jwt.NewWithClaims(method, c)
			if name == "type" {
				tok.Header["typ"] = "other"
			}
			if name == "missingTyp" {
				delete(tok.Header, "typ")
			}
			raw, err := tok.SignedString(signing)
			if err != nil {
				t.Fatal("failed to create test JWT")
			}
			if name == "malformed" {
				raw = "invalid"
			}
			if _, err := issuer.parse(raw); !errors.Is(err, ErrUnauthorized) {
				t.Fatal("invalid JWT accepted")
			}
		})
	}
}
