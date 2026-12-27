package payments

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestPAY1Signature(t *testing.T) {
	key := []byte(rand.Text())
	raw := []byte("{ }\n")
	now := time.Unix(1800000000, 999)
	sign := func(offset int64) string {
		stamp := now.Unix() + offset
		mac := hmac.New(sha256.New, key)
		fmt.Fprintf(mac, "%d.%s", stamp, raw)
		return fmt.Sprintf("t=%d,v1=%x", stamp, mac.Sum(nil))
	}
	for _, offset := range []int64{-300, 0, 300} {
		stamp, err := verify(key, []string{sign(offset)}, raw, now)
		if err != nil || stamp.Unix() != now.Unix()+offset {
			t.Error(offset)
		}
	}
	good := sign(0)
	for _, h := range [][]string{nil, {""}, {good, good}, {"t=1," + good}, {good + ",v1=abc"}, {good + "0"}, {good[:len(good)-1] + "z"}, {strings.Replace(good, "t=", "t=+", 1)}, {sign(-301)}, {sign(301)}} {
		if _, err := verify(key, h, raw, now); err != ErrSignature {
			t.Error("accepted malformed or stale header")
		}
	}
	if _, err := verify(key, []string{good}, raw[:3], now); err == nil {
		t.Error("body changed")
	}
	if _, err := verify([]byte(rand.Text()), []string{good}, raw, now); err == nil {
		t.Error("wrong key")
	}
}
