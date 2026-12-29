// Package signature signs webhook deliveries and checks the signatures, so that nobody but the
// payment provider can tell the shop that an order was paid.
package signature

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Header is the HTTP header that carries the signature.
const Header = "Payfake-Signature"

// maxAge limits how long a captured delivery could be sent again by somebody else.
const maxAge = 300 * time.Second

// ErrInvalid means the delivery must not be trusted.
var ErrInvalid = errors.New("invalid signature")

// Sign returns the header value for a body sent at the given time.
func Sign(key, body []byte, at time.Time) string {
	t := strconv.FormatInt(at.Unix(), 10)
	return fmt.Sprintf("t=%s,v1=%s", t, hex.EncodeToString(sum(key, t, body)))
}

// Verify checks that the header was made for this body, with this key, not long ago.
func Verify(key, body []byte, header string, now time.Time) error {
	t, rest, ok := strings.Cut(header, ",")
	t, hasTime := strings.CutPrefix(t, "t=")
	v1, hasSum := strings.CutPrefix(rest, "v1=")
	seconds, err := strconv.ParseInt(t, 10, 64)
	if !ok || !hasTime || !hasSum || err != nil {
		return ErrInvalid
	}
	got, err := hex.DecodeString(v1)
	if err != nil || !hmac.Equal(got, sum(key, t, body)) {
		return ErrInvalid
	}
	if age := now.Sub(time.Unix(seconds, 0)); age.Abs() > maxAge {
		return ErrInvalid
	}
	return nil
}

func sum(key []byte, t string, body []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(t + "."))
	mac.Write(body)
	return mac.Sum(nil)
}
