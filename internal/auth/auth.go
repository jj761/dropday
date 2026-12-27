// Package auth issues and checks the demo tokens. There are no real accounts: a token only proves
// that whoever minted it knew the shared key.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"strings"
)

// Dots are not allowed in a user id because a dot separates it from the signature.
var userPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidUserID reports whether id may be put in a token.
func ValidUserID(id string) bool { return userPattern.MatchString(id) }

// Mint returns the token for a user.
func Mint(key []byte, userID string) string {
	return userID + "." + base64.RawURLEncoding.EncodeToString(sign(key, userID))
}

// Verify returns the user a token belongs to, or false if the token is not genuine.
func Verify(key []byte, token string) (string, bool) {
	userID, sig, ok := strings.Cut(token, ".")
	if !ok || !ValidUserID(userID) {
		return "", false
	}
	got, err := base64.RawURLEncoding.DecodeString(sig)
	// hmac.Equal takes the same time whatever differs, so timing does not leak the signature.
	if err != nil || !hmac.Equal(got, sign(key, userID)) {
		return "", false
	}
	return userID, true
}

func sign(key []byte, userID string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(userID))
	return mac.Sum(nil)
}
